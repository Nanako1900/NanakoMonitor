import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { PublicMachineSummary } from '../api/types';
import { createLiveStore, upsertMachine } from './liveStore';

const machine = (id: string, sort_order: number, patch: Partial<PublicMachineSummary> = {}): PublicMachineSummary => ({
  id,
  name: id,
  sort_order,
  online: true,
  last_seen_at: null,
  system_info: null,
  latest_metrics: null,
  ...patch,
});

class FakeSocket {
  static all: FakeSocket[] = [];
  onopen?: () => void;
  onmessage?: (event: { data: string }) => void;
  onclose?: () => void;
  close = vi.fn();
  constructor(readonly url: URL) {
    FakeSocket.all.push(this);
  }
  push(type: string, data: unknown) {
    this.onmessage?.({ data: JSON.stringify({ type, ts: '', data }) });
  }
}

const sockets = FakeSocket.all;
const latest = () => sockets[sockets.length - 1];

beforeEach(() => {
  sockets.length = 0;
  vi.useFakeTimers();
  vi.stubGlobal('WebSocket', FakeSocket);
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

function connected() {
  const store = createLiveStore<PublicMachineSummary>('/api/v1/public/ws');
  store.start();
  latest().onopen?.();
  latest().push('snapshot', { machines: [machine('a', 1), machine('b', 2)] });
  const ids = () => store.getState().machines?.map((m) => m.id);
  return { store, ids };
}

describe('消息处理', () => {
  it('realtime 只更新对应机器的实时字段,未知机器忽略', () => {
    const { store } = connected();
    const [a, b] = store.getState().machines!;
    latest().push('realtime', { machine_id: 'a', online: false, last_seen_at: 'T', latest_metrics: null });
    latest().push('realtime', { machine_id: 'x', online: true, last_seen_at: 'T', latest_metrics: null });
    expect(store.getState().machines).toEqual([{ ...a, online: false, last_seen_at: 'T' }, b]);
    expect(store.getState().machines![1]).toBe(b);
  });

  it('upserted / removed / 无法解析的帧', () => {
    const { ids } = connected();
    latest().push('machine_upserted', { machine: machine('c', 0) });
    expect(ids()).toEqual(['c', 'a', 'b']);
    latest().push('machine_removed', { machine_id: 'a' });
    latest().onmessage?.({ data: 'not json' });
    expect(ids()).toEqual(['c', 'b']);
  });

  it('同值 sort_order 保持原有相对位置,新机器排在同值之后', () => {
    const list = [machine('a', 1), machine('b', 1), machine('c', 2)];
    expect(upsertMachine(list, machine('a', 1)).map((m) => m.id)).toEqual(['a', 'b', 'c']);
    expect(upsertMachine(list, machine('d', 1)).map((m) => m.id)).toEqual(['a', 'b', 'd', 'c']);
  });

  it('列表接口晚于 snapshot 返回时不覆盖', () => {
    const { store, ids } = connected();
    store.seed([machine('old', 1)]);
    expect(ids()).toEqual(['a', 'b']);
  });
});

describe('断线重连', () => {
  it('按 1s → 2s → 5s → 5s 退避,收到 snapshot 后重新计数', () => {
    const { ids } = connected();
    for (const delay of [1000, 2000, 5000, 5000]) {
      const count = sockets.length;
      latest().onclose?.();
      vi.advanceTimersByTime(delay - 1);
      expect(sockets).toHaveLength(count);
      vi.advanceTimersByTime(1);
      expect(sockets).toHaveLength(count + 1);
    }
    latest().onopen?.();
    latest().push('snapshot', { machines: [machine('z', 1)] });
    expect(ids()).toEqual(['z']);
    const count = sockets.length;
    latest().onclose?.();
    vi.advanceTimersByTime(1000);
    expect(sockets).toHaveLength(count + 1);
  });

  it('断开超过 3 秒才提示,重连成功后消失', () => {
    const { store } = connected();
    latest().onclose?.();
    vi.advanceTimersByTime(2999);
    expect(store.getState().disconnected).toBe(false);
    vi.advanceTimersByTime(1);
    expect(store.getState().disconnected).toBe(true);
    latest().onopen?.();
    expect(store.getState().disconnected).toBe(false);
  });

  it('stop 之后不再重连', () => {
    const { store } = connected();
    const socket = latest();
    store.stop();
    socket.onclose?.();
    vi.advanceTimersByTime(60_000);
    expect(socket.close).toHaveBeenCalled();
    expect(sockets).toHaveLength(1);
  });
});

import { useSyncExternalStore } from 'react';
import type { LiveMessage, PublicMachineSummary } from '../api/types';

const RETRY_DELAYS = [1000, 2000, 5000];
const DISCONNECT_NOTICE_MS = 3000;

export interface LiveState<M> {
  /** 还没有任何数据时为 null。 */
  machines: M[] | null;
  /** 收到过 snapshot 之后,机器表就是权威的:表里没有 = 不存在或未公开。 */
  synced: boolean;
  /** 连接断开超过 3 秒。 */
  disconnected: boolean;
  /** shouldRetry 判定不再自动重连,等用户点"重试"。 */
  rejected: boolean;
}

interface LiveOptions {
  /** 连接断开后是否继续重连,不传时总是重连。opened 表示这条连接曾成功打开。 */
  shouldRetry?: (close: { code: number; opened: boolean }) => Promise<boolean>;
}

export type LiveStore<M extends PublicMachineSummary> = ReturnType<typeof createLiveStore<M>>;

/** 一个 WebSocket 端点对应一个 store,整个应用只保持一条连接(ui-spec §3.7)。 */
export function createLiveStore<M extends PublicMachineSummary>(path: string, { shouldRetry }: LiveOptions = {}) {
  const initial: LiveState<M> = { machines: null, synced: false, disconnected: false, rejected: false };
  let state = initial;
  const listeners = new Set<() => void>();
  const upsertListeners = new Set<(machine: M) => void>();

  let socket: WebSocket | null = null;
  let fresh = false; // 当前这条连接已收到 snapshot
  let failures = 0;
  let run = 0; // 每次主动断开加 1,让还在等 shouldRetry 的旧连接失效
  let retryTimer: number | undefined;
  let noticeTimer: number | undefined;

  function setState(patch: Partial<LiveState<M>>) {
    state = { ...state, ...patch };
    listeners.forEach((listener) => listener());
  }

  function watchDisconnect() {
    noticeTimer ??= window.setTimeout(() => setState({ disconnected: true }), DISCONNECT_NOTICE_MS);
  }

  function clearNotice() {
    window.clearTimeout(noticeTimer);
    noticeTimer = undefined;
    if (state.disconnected) setState({ disconnected: false });
  }

  function connect() {
    const url = new URL(path, window.location.href);
    url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
    const current = new WebSocket(url);
    socket = current;
    let opened = false;
    current.onopen = () => {
      opened = true;
      if (socket === current) clearNotice();
    };
    current.onmessage = (event) => {
      if (socket === current) receive(event.data);
    };
    current.onclose = (event) => {
      if (socket !== current) return;
      socket = null;
      fresh = false;
      watchDisconnect();
      const delay = RETRY_DELAYS[Math.min(failures, RETRY_DELAYS.length - 1)];
      failures += 1;
      const reconnect = () => {
        retryTimer = window.setTimeout(connect, delay);
      };
      if (!shouldRetry) return reconnect();
      const closedRun = run;
      void shouldRetry({ code: event.code, opened }).then((retry) => {
        if (run !== closedRun) return;
        if (retry) reconnect();
        else setState({ rejected: true });
      });
    };
  }

  function disconnect() {
    const closing = socket;
    socket = null;
    run += 1;
    closing?.close(1000);
    window.clearTimeout(retryTimer);
    window.clearTimeout(noticeTimer);
    retryTimer = noticeTimer = undefined;
    fresh = false;
    failures = 0;
  }

  function receive(raw: unknown) {
    let message: LiveMessage<M>;
    try {
      message = JSON.parse(String(raw)) as LiveMessage<M>;
    } catch {
      return;
    }
    const machines = state.machines ?? [];
    switch (message.type) {
      case 'snapshot':
        fresh = true;
        failures = 0;
        setState({ machines: message.data.machines, synced: true });
        break;
      case 'realtime': {
        const { machine_id, online, last_seen_at, latest_metrics } = message.data;
        if (!machines.some((m) => m.id === machine_id)) return;
        setState({
          machines: machines.map((m) => (m.id === machine_id ? { ...m, online, last_seen_at, latest_metrics } : m)),
        });
        break;
      }
      case 'machine_upserted':
        setState({ machines: upsertMachine(machines, message.data.machine) });
        upsertListeners.forEach((listener) => listener(message.data.machine));
        break;
      case 'machine_removed': {
        const { machine_id } = message.data;
        setState({ machines: machines.filter((m) => m.id !== machine_id) });
        break;
      }
    }
  }

  return {
    getState: () => state,
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    start() {
      if (socket || retryTimer !== undefined) return;
      watchDisconnect();
      connect();
    },
    stop() {
      disconnect();
      setState(initial);
    },
    /** 主动断开但保留已有数据,start 后继续。 */
    pause() {
      disconnect();
      setState({ disconnected: false, rejected: false });
    },
    /** rejected 之后由用户触发的重新连接。 */
    retry() {
      if (!state.rejected) return;
      failures = 0;
      setState({ rejected: false });
      connect();
    },
    /** 把写操作的结果并入机器表,不用等服务端推送。还没有机器表时忽略,免得残缺的表被当成全部。 */
    update(change: (machines: M[]) => M[]) {
      if (state.machines) setState({ machines: change(state.machines) });
    },
    /** 只在服务端推来 machine_upserted 时触发。 */
    onUpserted(listener: (machine: M) => void) {
      upsertListeners.add(listener);
      return () => {
        upsertListeners.delete(listener);
      };
    },
    /** 用列表接口的结果填充;当前连接的 snapshot 更新,已收到时忽略。 */
    seed(machines: M[]) {
      if (!fresh) setState({ machines });
    },
  };
}

/** browser-ws-protocol.md §2.3:已有的原地替换,新的追加到末尾,再按 sort_order 稳定排序。 */
export function upsertMachine<M extends PublicMachineSummary>(machines: M[], machine: M): M[] {
  const next = machines.some((m) => m.id === machine.id)
    ? machines.map((m) => (m.id === machine.id ? machine : m))
    : [...machines, machine];
  return next.sort((a, b) => a.sort_order - b.sort_order);
}

/** select 的返回值必须引用稳定(直接取 state 里的对象或原始值)。 */
export function useLive<M extends PublicMachineSummary, T>(store: LiveStore<M>, select: (state: LiveState<M>) => T): T {
  return useSyncExternalStore(store.subscribe, () => select(store.getState()));
}

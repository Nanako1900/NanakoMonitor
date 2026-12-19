import { cleanup, render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it } from 'vitest';
import { connectedMachine, newMachine } from '../mocks/machines';
import type { PublicMachineSummary } from '../api/types';
import { MachineCard } from './Overview';

afterEach(cleanup);

const online = connectedMachine(newMachine('m1', '东京-01', true, 1));
const metrics = online.latest_metrics!;
const hourAgo = new Date(Date.now() - 3600_000).toISOString();

function show(patch: Partial<PublicMachineSummary>) {
  render(<MachineCard machine={{ ...online, ...patch }} />);
  return screen.getByRole('link');
}

describe('总览卡片', () => {
  it('占用 ≥ 80% 加警示图标,≥ 90% 数字变红,与占用条同一档', () => {
    const card = show({
      latest_metrics: { ...metrics, cpu_pct: 79.9, mem_used_bytes: 80, mem_total_bytes: 100, disk_used_bytes: 90, disk_total_bytes: 100 },
    });
    const levels = ['cpu', 'mem', 'disk'].map((metric) => {
      const cell = card.querySelector(`[data-metric=${metric}]`)!;
      const bar = cell.querySelector('.usage-fill')!.className.split('--')[1];
      const value = cell.querySelector('.level')!;
      expect(value.className).toContain(`level--${bar}`);
      return [bar, !!value.querySelector('.icon')];
    });
    expect(levels).toEqual([['normal', false], ['warning', true], ['danger', true]]);
  });

  it('总量为 0 时显示"—",不画占用', () => {
    const card = show({ latest_metrics: { ...metrics, disk_used_bytes: 0, disk_total_bytes: 0 } });
    expect(card.querySelector('[data-metric=disk]')!.textContent).toBe('磁盘——');
    expect(screen.getAllByRole('meter')).toHaveLength(2);
  });

  it.each([
    ['离线', { online: false, last_seen_at: hourAgo }, '已离线 · 最后在线 1 小时前'],
    ['等待连接', { online: false, last_seen_at: null }, '等待 agent 首次连接'],
    ['在线', { online: true }, '已连接,等待第一份数据'],
  ])('%s且没有数据时换成一句说明,不铺占位', (label, patch, text) => {
    const card = show({ ...patch, latest_metrics: null });
    expect(card.getAttribute('aria-label')).toBe(`东京-01,${label}`);
    expect(card.textContent).toContain(text);
    expect(card.textContent).not.toContain('—');
  });

  it('离线但仍有数据时照常显示,并写出最后在线时间(AC-25)', () => {
    const card = show({ online: false, last_seen_at: hourAgo });
    expect(card.textContent).toContain('最后在线 1 小时前');
    expect(card.textContent).toContain('37.4%');
  });
});

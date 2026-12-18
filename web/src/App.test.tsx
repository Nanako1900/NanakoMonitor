import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { installMocks } from './mocks';

let restore = () => {};

beforeEach(() => {
  vi.useFakeTimers();
});
afterEach(() => {
  cleanup();
  restore();
  sessionStorage.clear();
  vi.useRealTimers();
});

const tick = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));

async function open(path: string, scenario = 'default') {
  window.history.replaceState(null, '', path);
  sessionStorage.setItem('nanako-mock-scenario', scenario);
  restore = installMocks();
  render(<App />);
  await tick(200);
}

const firstId = '0198c4a1-1111-7000-8000-000000000001';
const offlineId = '0198c4a1-1111-7000-8000-000000000004';
const body = () => document.body.textContent;

describe('总览', () => {
  it('按顺序列出机器,并区分在线、离线、等待连接', async () => {
    await open('/');
    expect(screen.getByText('共 5 台 · 在线 3 台')).toBeTruthy();
    const names = screen.getAllByRole('link').map((link) => link.getAttribute('aria-label'));
    expect(names[0]).toBe('东京-01,在线');
    expect(names[3]).toBe('洛杉矶-03,离线');
    expect(names[4]).toBe('新加坡-04,等待连接');
    expect(body()).toContain('最后在线 3 小时前');
    expect(body()).toContain('50.0% · 2.0 GiB / 4.0 GiB');
  });

  it('实时数据到达后自动更新(AC-23)', async () => {
    await open('/');
    const card = screen.getByRole('link', { name: '东京-01,在线' });
    const before = card.textContent;
    await tick(5000);
    expect(card.textContent).not.toBe(before);
  });

  it('没有机器时显示"暂无机器"(AC-43)', async () => {
    await open('/', 'empty');
    expect(screen.getByText('暂无机器')).toBeTruthy();
  });

  it('接口出错时显示原因,可以重试', async () => {
    await open('/', 'error');
    expect(body()).toContain('加载失败:读取数据失败');
    sessionStorage.setItem('nanako-mock-scenario', 'default');
    fireEvent.click(screen.getByRole('button', { name: '重试' }));
    await tick(200);
    expect(screen.getByRole('link', { name: '东京-01,在线' })).toBeTruthy();
  });

  it('断开 30 秒后的离线推送与恢复(AC-25)', async () => {
    await open('/', 'flap');
    await tick(6000);
    expect(screen.getByRole('link', { name: '东京-01,离线' })).toBeTruthy();
    await tick(10_000);
    expect(screen.getByRole('link', { name: '东京-01,在线' })).toBeTruthy();
  });
});

describe('机器详情', () => {
  it('range 缺省时改写为 24h,切换后更新地址栏和图表', async () => {
    await open(`/machines/${firstId}`);
    expect(window.location.search).toBe('?range=24h');
    expect(screen.getByRole('img', { name: /^CPU 使用率,最近 24 小时,平均/ })).toBeTruthy();
    expect(body()).toContain('精度 30 秒(ping 1 分钟)');

    fireEvent.click(screen.getByRole('radio', { name: '7 天' }));
    await tick(200);
    expect(window.location.search).toBe('?range=7d');
    expect(screen.getByRole('img', { name: /^北京电信 延迟,最近 7 天,平均/ })).toBeTruthy();
    expect(body()).toContain('精度 5 分钟');
  });

  it('离线机器显示最后在线时间,历史图照常(AC-25)', async () => {
    await open(`/machines/${offlineId}`);
    expect(body()).toMatch(/这台机器已离线,最后在线 \d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}\(3 小时前\)/);
    expect(body()).toContain('暂无实时数据');
    expect(screen.getByRole('img', { name: /^CPU 使用率,最近 24 小时,平均/ })).toBeTruthy();
  });

  it('机器不存在或浏览中被移除时整页提示', async () => {
    await open('/machines/unknown');
    expect(body()).toContain('机器不存在或未公开');
    cleanup();
    restore();
    await open(`/machines/${firstId}`, 'removed');
    expect(screen.getByRole('heading', { name: '东京-01' })).toBeTruthy();
    await tick(6000);
    expect(body()).toContain('机器不存在或未公开');
  });
});

it('未知地址显示 404', async () => {
  await open('/nope');
  expect(screen.getByRole('heading', { name: '页面不存在' })).toBeTruthy();
  await act(async () => fireEvent.click(screen.getByRole('link', { name: '返回首页' })));
  expect(window.location.pathname).toBe('/');
});

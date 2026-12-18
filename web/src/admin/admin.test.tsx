import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from '../App';
import { leaveTo } from '../lib/leave';
import { installMocks } from '../mocks';

vi.mock('../lib/leave', () => ({ leaveTo: vi.fn() }));

let restore = () => {};
/** 经过模拟后端的写请求:`方法 路径 请求体` */
let writes: string[] = [];
const copied = vi.fn(async () => {});

beforeEach(() => {
  vi.useFakeTimers();
  vi.mocked(leaveTo).mockClear();
  copied.mockClear();
  vi.stubGlobal('navigator', Object.assign(Object.create(navigator), { clipboard: { writeText: copied } }));
});
afterEach(() => {
  cleanup();
  restore();
  sessionStorage.clear();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const tick = (ms = 200) => act(() => vi.advanceTimersByTimeAsync(ms));

async function open(path: string, scenario = 'default') {
  window.history.replaceState(null, '', path);
  sessionStorage.setItem('nanako-mock-scenario', scenario);
  restore = installMocks();
  writes = [];
  const mocked = globalThis.fetch;
  globalThis.fetch = (input, init) => {
    if (init?.method && init.method !== 'GET') {
      writes.push(`${init.method} ${String(input).replace('/api/v1/admin', '')} ${init.body ?? ''}`.trim());
    }
    return mocked(input, init);
  };
  render(<App />);
  await tick();
  await tick();
}

async function click(name: string | RegExp, role = 'button') {
  fireEvent.click(screen.getByRole(role, { name }));
  await tick();
}
async function menu(machine: string, item: string) {
  await click(`更多操作 ${machine}`);
  await click(item, 'menuitem');
}
const type = (label: string, value: string) => fireEvent.change(screen.getByLabelText(label), { target: { value } });
const body = () => document.body.textContent;
const names = () => screen.getAllByRole('row').slice(1).map((row) => within(row).getByRole('link').textContent);
const firstId = '0198c4a1-1111-7000-8000-000000000001';
const hiddenId = '0198c4a1-1111-7000-8000-000000000006';

describe('会话', () => {
  it('显示账号名和头像,没有头像时用首字(AC-2)', async () => {
    await open('/admin');
    expect(screen.getByText('nanako')).toBeTruthy();
    expect(document.querySelector('img.avatar')?.getAttribute('src')).toMatch(/^data:image/);
    cleanup();
    restore();
    await open('/admin', 'no-avatar');
    expect(document.querySelector('.avatar')?.textContent).toBe('n');
  });

  it('未登录时跳转登录并带上当前路径', async () => {
    await open('/admin/targets', 'unauthorized');
    expect(leaveTo).toHaveBeenCalledWith('/auth/login?return_to=%2Fadmin%2Ftargets');
    expect(body()).not.toContain('加载失败');
  });

  it('实时连接以 4401 关闭时跳转登录,不再重连', async () => {
    await open('/admin', 'expired');
    expect(leaveTo).not.toHaveBeenCalled();
    await tick(6000);
    expect(leaveTo).toHaveBeenCalledWith('/auth/login?return_to=%2Fadmin');
    await tick(10_000);
    expect(leaveTo).toHaveBeenCalledTimes(1);
  });

  it('移出白名单时整块显示无权限', async () => {
    await open('/admin', 'forbidden');
    expect(screen.getByRole('heading', { name: '无权限' })).toBeTruthy();
    expect(screen.queryByRole('navigation')).toBeNull();
  });

  it('来源不一致时握手失败 3 次后停止重连', async () => {
    await open('/admin', 'origin');
    await tick(4000);
    expect(body()).toContain('实时连接失败:请求来源与面板地址不一致');
    await click('重试');
    expect(body()).not.toContain('实时连接失败');
  });

  it('退出时忽略 4401,成功后回到首页', async () => {
    await open('/admin');
    fireEvent.click(screen.getByRole('button', { name: '退出' }));
    expect(screen.getByRole<HTMLButtonElement>('button', { name: '退出中…' }).disabled).toBe(true);
    await tick();
    expect(vi.mocked(leaveTo).mock.calls).toEqual([['/']]);
  });

  it('退出失败时恢复按钮和实时连接', async () => {
    await open('/admin', 'write-error');
    await click('退出');
    expect(body()).toContain('退出失败:写入数据失败');
    expect(screen.getByRole('button', { name: '退出' })).toBeTruthy();
    expect(leaveTo).not.toHaveBeenCalled();
    expect(names()).toHaveLength(6);
  });

  it('退出时被移出白名单:显示无权限,不再重连', async () => {
    await open('/admin');
    const mocked = globalThis.fetch;
    const forbidden = { error: { code: 'FORBIDDEN', message: '账号已不在白名单中' } };
    globalThis.fetch = (input, init) =>
      String(input).endsWith('/logout') ? Promise.resolve(Response.json(forbidden, { status: 403 })) : mocked(input, init);
    const connect = vi.spyOn(globalThis, 'WebSocket');
    await click('退出');
    await tick(10_000);
    expect(screen.getByRole('heading', { name: '无权限' })).toBeTruthy();
    expect(connect).not.toHaveBeenCalled();
    expect(leaveTo).not.toHaveBeenCalled();
  });
});

describe('机器管理', () => {
  it('列出全部机器,包括未公开的(AC-21、AC-25)', async () => {
    await open('/admin');
    expect(names()).toHaveLength(6);
    const row = screen.getByRole('row', { name: /洛杉矶-03/ }).textContent;
    for (const text of ['离线', '3 小时前', 'v0.1.0', '203.0.113.5', '2001:db8:']) expect(row).toContain(text);
    expect(screen.getByRole('switch', { name: '公开显示 内网备份-05' }).getAttribute('aria-checked')).toBe('false');
  });

  it('没有机器时引导添加(AC-43)', async () => {
    await open('/admin', 'empty');
    const guide = screen.getByRole('heading', { name: '还没有机器' }).parentElement!;
    fireEvent.click(within(guide).getByRole('button', { name: '添加机器' }));
    expect(screen.getByRole('dialog', { name: '添加机器' })).toBeTruthy();
  });

  it('名称为空或超长时不发请求(AC-10)', async () => {
    await open('/admin');
    await click('添加机器');
    await click('创建');
    expect(body()).toContain('请填写机器名称');
    type('名称', '名'.repeat(51));
    await click('创建');
    expect(body()).toContain('名称不能超过 50 个字符');
    expect(writes).toEqual([]);
  });

  it('key 只显示一次,关闭后在页面、存储、地址栏和日志里都找不到(AC-12)', async () => {
    const logs = (['log', 'info', 'warn', 'error', 'debug'] as const).map((m) => vi.spyOn(console, m));
    await open('/admin');
    const stored = vi.spyOn(Object.getPrototypeOf(sessionStorage) as Storage, 'setItem');
    await click('添加机器');
    type('名称', ' 首尔-07 ');
    await click('创建');
    expect(writes).toEqual(['POST /machines {"name":"首尔-07","is_public":true}']);

    const [command, key] = [...document.querySelectorAll('dialog pre')].map((pre) => pre.textContent!);
    expect(key).toMatch(/^nm_[\w-]{43}$/);
    expect(command).toContain(`--key ${key} --version v0.1.0`);
    const traces = () =>
      [
        document.documentElement.outerHTML,
        window.location.href,
        JSON.stringify(window.history.state),
        JSON.stringify(stored.mock.calls),
        document.cookie,
        JSON.stringify(logs.map((spy) => spy.mock.calls)),
      ].map((text) => text.includes(key));
    expect(traces()).toEqual([true, false, false, false, false, false]);

    // 没有复制过,关闭前要再确认一次
    await click('完成');
    await click('返回复制');
    expect(screen.getByRole('dialog', { name: '安装「首尔-07」' })).toBeTruthy();
    await click('复制安装命令');
    expect(copied).toHaveBeenCalledWith(command);
    await click('完成');
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(traces()).toEqual(Array(6).fill(false));
    expect(names()).toContain('首尔-07');
  });

  it('重新生成 key 后,只有新 agent 上线才显示已连接(AC-12)', async () => {
    await open('/admin');
    await menu('东京-01', '重新生成 key');
    expect(writes).toEqual([]);
    await click('重新生成');
    expect(writes).toEqual([`POST /machines/${firstId}/regenerate-key`]);
    expect(screen.getByRole('dialog', { name: '「东京-01」的新安装命令' })).toBeTruthy();
    await tick(5000);
    expect(body()).toContain('等待 agent 连接…');
    await tick(4000);
    expect(body()).toContain('已连接,机器在线');
  });

  it('删除需要二次确认(AC-14)', async () => {
    await open('/admin');
    await menu('东京-01', '删除');
    expect(screen.getByRole('alertdialog', { name: '删除机器「东京-01」?' })).toBeTruthy();
    expect(document.activeElement?.textContent).toBe('取消');
    await click('取消');
    expect(writes).toEqual([]);
    await menu('东京-01', '删除');
    await click('删除');
    expect(writes).toEqual([`DELETE /machines/${firstId}`]);
    expect(names()).not.toContain('东京-01');
    expect(document.activeElement?.textContent).toBe('机器(5)');
  });

  it('删除失败时对话框保留并显示原因', async () => {
    await open('/admin', 'write-error');
    await menu('东京-01', '删除');
    await click('删除');
    expect(within(screen.getByRole('alertdialog')).getByRole('alert').textContent).toBe('写入数据失败');
    expect(names()).toContain('东京-01');
  });

  it('改名、公开开关和调整顺序(AC-20)', async () => {
    await open('/admin');
    await click('改名 东京-01');
    expect(screen.getByRole<HTMLButtonElement>('button', { name: '保存' }).disabled).toBe(true);
    type('名称', '东京-主力');
    await click('保存');
    await click('公开显示 东京-主力', 'switch');
    await click('下移 东京-主力');
    expect(writes.slice(0, 2)).toEqual([
      `PATCH /machines/${firstId} {"name":"东京-主力"}`,
      `PATCH /machines/${firstId} {"is_public":false}`,
    ]);
    expect(JSON.parse(writes[2].replace('PUT /machine-order ', '')).machine_ids).toHaveLength(6);
    expect(names().slice(0, 2)).toEqual(['香港-02', '东京-主力']);
    expect(body()).toContain('东京-主力 已移到第 2 位');
    expect(screen.getByRole('switch', { name: '公开显示 东京-主力' }).getAttribute('aria-checked')).toBe('false');
  });

  it('调整顺序失败时恢复原顺序', async () => {
    await open('/admin', 'write-error');
    const before = names();
    fireEvent.click(screen.getByRole('button', { name: '下移 东京-01' }));
    expect(names()[0]).toBe('香港-02');
    await tick();
    expect(names()).toEqual(before);
    expect(body()).toContain('调整顺序失败:写入数据失败');
  });

  it('无法写入剪贴板时给出可手动复制的升级命令', async () => {
    copied.mockRejectedValueOnce(new Error('denied'));
    await open('/admin');
    await menu('东京-01', '复制升级命令');
    const dialog = screen.getByRole('dialog', { name: '「东京-01」的升级命令' });
    expect(dialog.querySelector('pre')?.textContent).not.toContain('--key');
  });
});

describe('ping 目标', () => {
  it('不合法的地址、端口和空的机器范围不能保存(AC-31、AC-32)', async () => {
    await open('/admin/targets');
    await click('新建目标');
    type('名称', '测试');
    type('地址', 'http://example.com');
    await click('TCP', 'radio');
    type('端口', '65536');
    await click('指定机器', 'radio');
    await click('保存');
    expect(body()).toContain('地址格式不合法,需为有效 IPv4、IPv6 或域名');
    expect(body()).toContain('TCP 目标端口必须在 1 到 65535 之间');
    expect(body()).toContain('请至少选择一台机器');
    expect(writes).toEqual([]);

    type('地址', 'example.com');
    type('端口', '443');
    await click(/^内网备份-05/, 'checkbox');
    await click('保存');
    expect(JSON.parse(writes[0].replace('POST /ping-targets ', ''))).toEqual({
      name: '测试',
      type: 'tcp',
      address: 'example.com',
      port: 443,
      scope: 'selected',
      machine_ids: [hiddenId],
      enabled: true,
    });
    expect(screen.getByRole('row', { name: /测试/ }).textContent).toContain('example.com:443指定 1 台');
  });

  it('编辑只提交有变化的字段,预置目标同样可改可停用(AC-30)', async () => {
    await open('/admin/targets');
    await click('编辑 自建目标 10');
    await click('ICMP', 'radio');
    await click(/^全部机器/, 'radio');
    await click('保存');
    await click('启用 北京电信', 'switch');
    expect(writes.map((write) => write.slice(write.indexOf('{')))).toEqual([
      '{"type":"icmp","port":null,"scope":"all","machine_ids":[]}',
      '{"enabled":false}',
    ]);
  });

  it('删除需要二次确认(AC-38)', async () => {
    await open('/admin/targets');
    await click('删除 北京电信');
    expect(body()).toContain('所有机器到这个目标的历史延迟和丢包数据会一起删除。');
    expect(writes).toEqual([]);
    await click('删除');
    expect(writes).toHaveLength(1);
    expect(body()).toContain('已删除「北京电信」');
  });

  it('机器列表加载失败时,其他字段仍可编辑', async () => {
    await open('/admin/targets', 'origin'); // 实时连接不可用,只能靠列表接口
    const working = globalThis.fetch;
    globalThis.fetch = async (input, init) =>
      String(input).endsWith('/machines') ? Promise.reject(new TypeError('Failed to fetch')) : working(input, init);
    await click('新建目标');
    await click('指定机器', 'radio');
    expect(body()).toContain('机器列表加载失败');
    type('名称', '仍可编辑');
    globalThis.fetch = working;
    await click('重试');
    expect(screen.getAllByRole('checkbox')).toHaveLength(7);
    expect(screen.getByLabelText<HTMLInputElement>('名称').value).toBe('仍可编辑');
  });

  it('没有目标时引导新建', async () => {
    await open('/admin/targets', 'no-targets');
    expect(screen.getByRole('heading', { name: '还没有 ping 目标' })).toBeTruthy();
  });
});

describe('后台机器详情', () => {
  it('未公开的机器能看到图表、IP 和目标地址,公开页看不到(AC-41)', async () => {
    await open(`/admin/machines/${hiddenId}`);
    expect(body()).toContain('IPv4 203.0.113.7 · IPv6 — · agent v0.1.0 · 不公开');
    expect(screen.getByRole('img', { name: /^CPU 使用率,最近 24 小时,平均/ })).toBeTruthy();
    expect(body()).toContain('[2001:db8:85a3:8d3:1319:8a2e:370:7348]:443');
    await click('1 年', 'radio');
    expect(window.location.search).toBe('?range=1y');
    cleanup();
    restore();
    await open(`/machines/${hiddenId}`);
    expect(body()).toContain('机器不存在或未公开');
  });

  it('机器不存在时可以返回机器管理', async () => {
    await open('/admin/machines/unknown');
    expect(body()).toContain('机器不存在');
    expect(screen.getByRole('link', { name: '返回机器管理' }).getAttribute('href')).toBe('/admin');
  });
});

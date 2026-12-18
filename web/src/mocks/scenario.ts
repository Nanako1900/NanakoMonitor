/**
 * 用地址参数 `?mock=<场景>` 选择,同一标签页内一直有效,`?mock=default` 恢复。
 * - default 各种状态的机器各一台,另有一台未公开的机器只在后台可见
 * - empty   没有机器,只有预置的 ping 目标
 * - no-targets 没有 ping 目标
 * - many    100 台机器、每台 30 个 ping 目标
 * - error   所有接口返回 500
 * - slow    接口延迟 3 秒
 * - ws-down 实时连接 3 秒后断开,15 秒后才能重新连上
 * - flap    第一台机器 5 秒后离线,再过 10 秒恢复
 * - removed 第一台机器 5 秒后被移除
 * 以下只影响后台:
 * - unauthorized  未登录,管理接口返回 401
 * - expired       实时连接 5 秒后以 4401 关闭,之后管理接口返回 401
 * - forbidden     账号已移出白名单,管理接口返回 403
 * - origin        来源与面板地址不一致:写操作返回 403,实时连接握手失败
 * - write-error   读取正常,写操作返回 500
 * - session-error 会话接口返回 500
 * - no-avatar     账号没有头像
 */
export const SCENARIOS = [
  'default',
  'empty',
  'no-targets',
  'many',
  'error',
  'slow',
  'ws-down',
  'flap',
  'removed',
  'unauthorized',
  'expired',
  'forbidden',
  'origin',
  'write-error',
  'session-error',
  'no-avatar',
] as const;
export type Scenario = (typeof SCENARIOS)[number];

const KEY = 'nanako-mock-scenario';
const isScenario = (value: string | null): value is Scenario => SCENARIOS.some((s) => s === value);

export function currentScenario(): Scenario {
  const requested = new URLSearchParams(window.location.search).get('mock');
  if (isScenario(requested)) sessionStorage.setItem(KEY, requested);
  const stored = sessionStorage.getItem(KEY);
  return isScenario(stored) ? stored : 'default';
}

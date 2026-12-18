/**
 * 用地址参数 `?mock=<场景>` 选择,同一标签页内一直有效,`?mock=default` 恢复。
 * - default 各种状态的机器各一台
 * - empty   没有机器
 * - many    100 台机器、每台 30 个 ping 目标
 * - error   所有接口返回 500
 * - slow    接口延迟 3 秒
 * - ws-down 实时连接 3 秒后断开,15 秒后才能重新连上
 * - flap    第一台机器 5 秒后离线,再过 10 秒恢复
 * - removed 第一台机器 5 秒后被移除
 */
export const SCENARIOS = ['default', 'empty', 'many', 'error', 'slow', 'ws-down', 'flap', 'removed'] as const;
export type Scenario = (typeof SCENARIOS)[number];

const KEY = 'nanako-mock-scenario';
const isScenario = (value: string | null): value is Scenario => SCENARIOS.some((s) => s === value);

export function currentScenario(): Scenario {
  const requested = new URLSearchParams(window.location.search).get('mock');
  if (isScenario(requested)) sessionStorage.setItem(KEY, requested);
  const stored = sessionStorage.getItem(KEY);
  return isScenario(stored) ? stored : 'default';
}

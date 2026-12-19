import type { PublicMachineSummary } from '../api/types';

/** 指标类型,写在 data-metric 上决定颜色(ui-spec §1.1)。 */
export type Metric = 'cpu' | 'mem' | 'disk' | 'net';

export type MachineStatus = 'online' | 'offline' | 'pending';

export const STATUS_LABELS: Record<MachineStatus, string> = { online: '在线', offline: '离线', pending: '等待连接' };

export function machineStatus({
  online,
  last_seen_at,
}: Pick<PublicMachineSummary, 'online' | 'last_seen_at'>): MachineStatus {
  if (online) return 'online';
  return last_seen_at ? 'offline' : 'pending';
}

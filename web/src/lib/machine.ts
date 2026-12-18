import type { PublicMachineSummary } from '../api/types';

export type MachineStatus = 'online' | 'offline' | 'pending';

export const STATUS_LABELS: Record<MachineStatus, string> = { online: '在线', offline: '离线', pending: '等待连接' };

export function machineStatus({
  online,
  last_seen_at,
}: Pick<PublicMachineSummary, 'online' | 'last_seen_at'>): MachineStatus {
  if (online) return 'online';
  return last_seen_at ? 'offline' : 'pending';
}

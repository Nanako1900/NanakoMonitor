import type { PublicMachineSummary } from '../api/types';
import { machineStatus, STATUS_LABELS } from '../lib/machine';
import { RelativeTime } from './RelativeTime';

interface StatusBadgeProps {
  machine: Pick<PublicMachineSummary, 'online' | 'last_seen_at'>;
  /** 离线时在旁边显示最后在线时间;旁边另有一栏时关掉 */
  showSeen?: boolean;
}

export function StatusBadge({ machine, showSeen = true }: StatusBadgeProps) {
  const status = machineStatus(machine);
  return (
    <span className="status">
      <span className={`status-dot status-dot--${status}`} aria-hidden="true" />
      {STATUS_LABELS[status]}
      {showSeen && status === 'offline' && machine.last_seen_at && (
        <span className="status-seen">
          最后在线 <RelativeTime iso={machine.last_seen_at} />
        </span>
      )}
    </span>
  );
}

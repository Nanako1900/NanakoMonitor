import type { PublicMachineSummary } from '../api/types';
import { machineStatus, STATUS_LABELS } from '../lib/machine';
import { RelativeTime } from './RelativeTime';

export function StatusBadge({ machine }: { machine: Pick<PublicMachineSummary, 'online' | 'last_seen_at'> }) {
  const status = machineStatus(machine);
  return (
    <span className="status">
      <span className={`status-dot status-dot--${status}`} aria-hidden="true" />
      {STATUS_LABELS[status]}
      {status === 'offline' && machine.last_seen_at && (
        <span className="status-seen">
          最后在线 <RelativeTime iso={machine.last_seen_at} />
        </span>
      )}
    </span>
  );
}

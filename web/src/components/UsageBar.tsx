import { formatPercent } from '../lib/format';
import { Icon } from './Icon';

function usageLevel(pct: number) {
  if (pct >= 90) return 'danger';
  return pct >= 80 ? 'warning' : 'normal';
}

/** pct 为 null(总量为 0 或没有数据)时不画条,由旁边的文字显示"—"。 */
export function UsageBar({ label, pct }: { label: string; pct: number | null }) {
  if (pct == null) return null;
  const value = Math.min(100, Math.max(0, pct));
  return (
    <div
      className="usage"
      role="meter"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={Number(value.toFixed(1))}
    >
      <div className={`usage-fill usage-fill--${usageLevel(pct)}`} style={{ transform: `translateX(${value - 100}%)` }} />
    </div>
  );
}

/** 百分比数字;占用 ≥ 80% 时前面加警示图标,≥ 90% 时数字也变色。 */
export function UsageValue({ pct }: { pct: number | null }) {
  const level = pct == null ? 'normal' : usageLevel(pct);
  return (
    <strong className={`level level--${level}`}>
      {level !== 'normal' && <Icon name="alert" className={`icon--${level}`} />}
      {formatPercent(pct)}
    </strong>
  );
}

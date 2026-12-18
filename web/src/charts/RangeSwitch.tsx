import type { HistoryRange } from '../api/types';
import { RANGES } from './series';

/** 用原生单选框实现,方向键切换和选中状态的播报由浏览器负责。 */
export function RangeSwitch({ value, onChange }: { value: HistoryRange; onChange: (range: HistoryRange) => void }) {
  return (
    <div role="radiogroup" aria-label="时间范围" className="range-switch">
      {RANGES.map((range) => (
        <label key={range.value}>
          <input
            type="radio"
            name="range"
            value={range.value}
            checked={range.value === value}
            onChange={() => onChange(range.value)}
          />
          <span>{range.label}</span>
        </label>
      ))}
    </div>
  );
}

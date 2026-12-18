// 显示格式见 docs/ui-spec.md §0。

export const EMPTY = '—';
const UNITS = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];

type Num = number | null | undefined;

function unitIndex(bytes: number) {
  let index = 0;
  // 四舍五入后会变成 1024.0 时进到下一个单位
  while (index < UNITS.length - 1 && bytes / 1024 ** index >= 1023.95) index += 1;
  return index;
}

export function formatBytes(bytes: Num) {
  if (bytes == null) return EMPTY;
  const unit = unitIndex(bytes);
  return `${(bytes / 1024 ** unit).toFixed(1)} ${UNITS[unit]}`;
}

export const formatRate = (bps: Num) => (bps == null ? EMPTY : `${formatBytes(bps)}/s`);

/** 两个值共用总量的单位:`2.0 / 4.0 GiB`。 */
export function formatUsedOfTotal(used: number, total: number) {
  const unit = unitIndex(total);
  return `${(used / 1024 ** unit).toFixed(1)} / ${(total / 1024 ** unit).toFixed(1)} ${UNITS[unit]}`;
}

export const formatPercent = (value: Num) => (value == null ? EMPTY : `${value.toFixed(1)}%`);
export const formatMs = (value: Num) => (value == null ? EMPTY : `${value.toFixed(1)} ms`);
export const formatLoad = (value: Num) => (value == null ? EMPTY : value.toFixed(2));
export const formatCount = (value: Num) => (value == null ? EMPTY : String(Math.round(value)));

/** 总量为 0 时没有百分比。 */
export const percentOf = (used: Num, total: Num) => (used == null || !total ? null : (used / total) * 100);

export function formatUptime(seconds: Num) {
  if (seconds == null) return EMPTY;
  const minutes = Math.floor(seconds / 60);
  const hours = Math.floor(minutes / 60);
  if (hours >= 24) return `${Math.floor(hours / 24)} 天 ${hours % 24} 小时`;
  if (hours >= 1) return `${hours} 小时 ${minutes % 60} 分`;
  return `${minutes} 分`;
}

const pad = (value: number) => String(value).padStart(2, '0');

export function formatDateTime(date: Date) {
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${formatClock(date)}:${pad(date.getSeconds())}`;
}
export const formatClock = (date: Date) => `${pad(date.getHours())}:${pad(date.getMinutes())}`;
export const formatMonthDay = (date: Date) => `${pad(date.getMonth() + 1)}-${pad(date.getDate())}`;
export const formatYearMonth = (date: Date) => `${date.getFullYear()}-${pad(date.getMonth() + 1)}`;

export function formatRelative(date: Date, now: number) {
  const seconds = Math.floor((now - date.getTime()) / 1000);
  if (seconds < 60) return '刚刚';
  if (seconds < 3600) return `${Math.floor(seconds / 60)} 分钟前`;
  if (seconds < 86400) return `${Math.floor(seconds / 3600)} 小时前`;
  return `${Math.floor(seconds / 86400)} 天前`;
}

export function formatStep(seconds: number) {
  if (seconds < 60) return `${seconds} 秒`;
  if (seconds < 3600) return `${seconds / 60} 分钟`;
  return `${seconds / 3600} 小时`;
}

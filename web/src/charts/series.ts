import type { HistoryRange, MetricsHistoryResponse, PingColumnarSeries, TargetPingHistory } from '../api/types';
import { formatCount, formatLoad, formatMs, formatPercent, formatRate, formatUsedOfTotal, percentOf } from '../lib/format';
import type { Metric } from '../lib/machine';

type Column = (number | null)[];

export const RANGES: { value: HistoryRange; label: string }[] = [
  { value: '1h', label: '1 小时' },
  { value: '6h', label: '6 小时' },
  { value: '24h', label: '24 小时' },
  { value: '7d', label: '7 天' },
  { value: '30d', label: '30 天' },
  { value: '1y', label: '1 年' },
];
export const DEFAULT_RANGE: HistoryRange = '24h';
export const isRange = (value: string | null): value is HistoryRange => RANGES.some((r) => r.value === value);
export const rangeLabel = (range: HistoryRange) => RANGES.find((r) => r.value === range)!.label;

export type YKind = 'percent' | 'rate' | 'ms' | 'load' | 'count';

export interface ChartSeries {
  label: string;
  values: Column;
  /** 光标图例里的文字 */
  text: (index: number) => string;
  /** 取 --chart-{color} */
  color: 1 | 2;
  /** dashed 只用于峰值,画在下层;dotted 用于同一张图的第三条线 */
  stroke: 'solid' | 'dashed' | 'dotted';
}

export interface TimeWindow {
  range: HistoryRange;
  from: number;
  to: number;
  step: number;
}

export interface ChartModel {
  /** 决定曲线颜色 */
  metric: Metric;
  title: string;
  label: string;
  window: TimeWindow;
  yKind: YKind;
  timestamps: number[];
  series: ChartSeries[];
  /** 只出现在图例、不画曲线的值 */
  extras?: { label: string; text: (index: number) => string }[];
  /** 与 timestamps 等长的丢包率 */
  lossRate?: Column;
}

/** 相邻时间戳之差超过 1.5 个步长时,在缺口两端各插一个空点,让曲线断开、光标落在缺口里时显示"—"。 */
export function withGaps<K extends string>(
  timestamps: number[],
  columns: Record<K, Column>,
  step: number,
): { timestamps: number[]; columns: Record<K, Column> } {
  const keys = Object.keys(columns) as K[];
  const outTimestamps: number[] = [];
  const out = Object.fromEntries(keys.map((key) => [key, []])) as unknown as Record<K, Column>;
  const pushEmpty = (ts: number) => {
    outTimestamps.push(ts);
    for (const key of keys) out[key].push(null);
  };
  timestamps.forEach((ts, i) => {
    const previous = timestamps[i - 1];
    if (i > 0 && ts - previous > 1.5 * step) {
      pushEmpty(previous + step);
      if (ts - step > previous + step) pushEmpty(ts - step);
    }
    outTimestamps.push(ts);
    for (const key of keys) out[key].push(columns[key][i]);
  });
  return { timestamps: outTimestamps, columns: out };
}

function stats(values: Column) {
  let sum = 0;
  let count = 0;
  let max = -Infinity;
  for (const value of values) {
    if (value == null) continue;
    sum += value;
    count += 1;
    max = Math.max(max, value);
  }
  return count ? { avg: sum / count, max } : null;
}

const line = (
  label: string,
  color: ChartSeries['color'],
  values: Column,
  format: (value: number | null) => string,
  stroke: ChartSeries['stroke'] = 'solid',
): ChartSeries => ({ label, color, values, stroke, text: (i) => format(values[i]) });

function usageLine(label: string, color: ChartSeries['color'], used: Column, total: Column): ChartSeries {
  const values = used.map((value, i) => percentOf(value, total[i]));
  return {
    label,
    color,
    values,
    stroke: 'solid',
    text: (i) => {
      const pct = values[i];
      return pct == null ? formatPercent(null) : `${formatPercent(pct)}(${formatUsedOfTotal(used[i]!, total[i]!)})`;
    },
  };
}

/** 8 张指标图,见 ui-spec §6.2。 */
export function metricsCharts(response: MetricsHistoryResponse): ChartModel[] {
  const { timestamps: rawTimestamps, ...rawColumns } = response.series;
  const { timestamps, columns: c } = withGaps(rawTimestamps, rawColumns, response.step_seconds);
  const window = toWindow(response);
  const aggregated = response.step_seconds > 30;

  // 文字摘要取第一条序列;peak 是它的桶内峰值列,缺省用序列自身
  const chart = (
    metric: Metric,
    title: string,
    yKind: YKind,
    series: ChartSeries[],
    format: (v: number) => string,
    peak: Column = series[0].values,
  ): ChartModel => {
    const average = stats(series[0].values)?.avg;
    const max = stats(peak)?.max;
    const text = average != null && max != null ? `平均 ${format(average)},最高 ${format(max)}` : '暂无数据';
    return { metric, title, yKind, series, window, timestamps, label: `${title},最近 ${rangeLabel(window.range)},${text}` };
  };

  return [
    chart(
      'cpu',
      'CPU 使用率',
      'percent',
      [
        line('CPU', 1, c.cpu_pct, formatPercent),
        ...(aggregated ? [line('峰值', 2, c.cpu_max_pct, formatPercent, 'dashed')] : []),
      ],
      formatPercent,
      c.cpu_max_pct,
    ),
    chart(
      'cpu',
      '负载',
      'load',
      [
        line('1 分钟', 1, c.load_1, formatLoad),
        line('5 分钟', 2, c.load_5, formatLoad),
        line('15 分钟', 2, c.load_15, formatLoad, 'dotted'),
      ],
      formatLoad,
    ),
    chart(
      'mem',
      '内存',
      'percent',
      [
        usageLine('内存', 1, c.mem_used_bytes, c.mem_total_bytes),
        usageLine('Swap', 2, c.swap_used_bytes, c.swap_total_bytes),
      ],
      formatPercent,
    ),
    chart(
      'disk',
      '磁盘使用',
      'percent',
      [usageLine('磁盘', 1, c.disk_used_bytes, c.disk_total_bytes)],
      formatPercent,
    ),
    chart(
      'disk',
      '磁盘读写',
      'rate',
      [line('读', 1, c.disk_read_bps, formatRate), line('写', 2, c.disk_write_bps, formatRate)],
      formatRate,
    ),
    chart(
      'net',
      '网络',
      'rate',
      [
        line('下行', 1, c.net_rx_bps, formatRate),
        line('上行', 2, c.net_tx_bps, formatRate),
        ...(aggregated
          ? [
              line('下行峰值', 1, c.net_rx_max_bps, formatRate, 'dashed'),
              line('上行峰值', 2, c.net_tx_max_bps, formatRate, 'dashed'),
            ]
          : []),
      ],
      formatRate,
      c.net_rx_max_bps,
    ),
    chart(
      'net',
      '连接数',
      'count',
      [line('TCP', 1, c.tcp_conns, formatCount), line('UDP', 2, c.udp_conns, formatCount)],
      formatCount,
    ),
    chart('cpu', '进程数', 'count', [line('进程', 1, c.process_count, formatCount)], formatCount),
  ];
}

export function toWindow(response: {
  range: HistoryRange;
  from_ts: number;
  to_ts: number;
  step_seconds: number;
}): TimeWindow {
  return { range: response.range, from: response.from_ts, to: response.to_ts, step: response.step_seconds };
}

/** 整个范围的汇总:平均延迟取非空点的平均值,丢包按 Σloss / Σsent。 */
export function pingSummary(series: PingColumnarSeries) {
  const sum = (values: number[]) => values.reduce((a, b) => a + b, 0);
  return {
    latency: formatMs(stats(series.avg_rtt_ms)?.avg),
    loss: formatPercent(percentOf(sum(series.loss_count), sum(series.sent_count))),
  };
}

export function pingChart({ name, series }: TargetPingHistory, window: TimeWindow): ChartModel {
  const { timestamps: rawTimestamps, ...rawColumns } = series;
  const { timestamps, columns: c } = withGaps(rawTimestamps, rawColumns, window.step);
  const { latency, loss } = pingSummary(series);
  const hasData = rawTimestamps.length > 0;
  return {
    metric: 'net',
    title: name,
    label: `${name} 延迟,最近 ${rangeLabel(window.range)},${hasData ? `平均 ${latency},丢包 ${loss}` : '暂无数据'}`,
    window,
    yKind: 'ms',
    timestamps,
    series: [line('平均', 1, c.avg_rtt_ms, formatMs)],
    extras: [
      { label: '最小', text: (i) => formatMs(c.min_rtt_ms[i]) },
      { label: '最大', text: (i) => formatMs(c.max_rtt_ms[i]) },
      { label: '抖动', text: (i) => formatMs(c.jitter_ms[i]) },
      {
        label: '丢包',
        text: (i) =>
          c.loss_rate[i] == null ? '—' : `${c.loss_count[i]}/${c.sent_count[i]}(${formatPercent(c.loss_rate[i])})`,
      },
    ],
    lossRate: c.loss_rate,
  };
}

/** 丢包率对应 --loss-{level},0 表示不着色(ui-spec §6.3)。 */
export function lossLevel(rate: number | null) {
  if (rate == null || rate <= 0) return 0;
  if (rate < 5) return 1;
  if (rate < 20) return 2;
  if (rate < 50) return 3;
  return rate < 100 ? 4 : 5;
}

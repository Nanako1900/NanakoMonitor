import { memo, useCallback, useMemo } from 'react';
import type { publicApi } from '../api/public';
import type { HistoryRange, TargetPingHistory } from '../api/types';
import { ErrorState } from '../components/ErrorState';
import { formatStep } from '../lib/format';
import { useRequest } from '../lib/useRequest';
import { Chart, ChartSkeleton } from './Chart';
import { RangeSwitch } from './RangeSwitch';
import { metricsCharts, pingChart, pingSummary, toWindow, type TimeWindow } from './series';

const LOSS_LEGEND = ['<5%', '5–20%', '20–50%', '50–<100%', '100%'];

interface HistorySectionProps {
  machineId: string;
  api: Pick<typeof publicApi, 'getMetrics' | 'getPing'>;
  range: HistoryRange;
  onRangeChange: (range: HistoryRange) => void;
  /** 目标 id → 地址,只有后台传入;需要引用稳定 */
  addresses?: ReadonlyMap<string, string>;
}

/** 历史指标图与 ping 图,共用一个时间范围切换器。实时数据每 2 秒更新一次,用 memo 避免跟着重绘。 */
export const HistorySection = memo(function HistorySection({
  machineId,
  api,
  range,
  onRangeChange,
  addresses,
}: HistorySectionProps) {
  const pollMs = range === '1h' ? 60_000 : undefined;
  const loadMetrics = useCallback((s: AbortSignal) => api.getMetrics(machineId, range, s), [api, machineId, range]);
  const loadPing = useCallback((s: AbortSignal) => api.getPing(machineId, range, s), [api, machineId, range]);
  const metrics = useRequest(loadMetrics, pollMs);
  const ping = useRequest(loadPing, pollMs);

  const charts = useMemo(() => metrics.data && metricsCharts(metrics.data), [metrics.data]);
  const pingWindow = useMemo(() => ping.data && toWindow(ping.data), [ping.data]);
  const targets = useMemo(
    () => ping.data && [...ping.data.targets].sort((a, b) => a.sort_order - b.sort_order),
    [ping.data],
  );

  return (
    <div className="history">
      <section aria-labelledby="history-title">
        <h2 id="history-title">历史</h2>
        <div className="history-toolbar">
          <RangeSwitch value={range} onChange={onRangeChange} />
          <span className="muted small">{precision(metrics.data?.step_seconds, ping.data?.step_seconds)}</span>
        </div>
        {metrics.error ? (
          <ErrorState prefix="图表加载失败" message={metrics.error.message} onRetry={metrics.retry} />
        ) : (
          <div className="chart-grid">
            {charts
              ? charts.map((model) => <Chart key={model.title} model={model} refreshing={metrics.loading} />)
              : Array.from({ length: 8 }, (_, i) => <ChartSkeleton key={i} />)}
          </div>
        )}
      </section>

      <section aria-labelledby="ping-title">
        <h2 id="ping-title">Ping 延迟与丢包</h2>
        <p className="loss-legend">
          丢包:
          {LOSS_LEGEND.map((text, i) => (
            <span key={text}>
              <span
                className={i === 4 ? 'loss-swatch loss-swatch--full' : 'loss-swatch'}
                style={{ backgroundColor: `var(--loss-${i + 1})` }}
                aria-hidden="true"
              />
              {text}
            </span>
          ))}
        </p>
        {ping.error && <ErrorState prefix="图表加载失败" message={ping.error.message} onRetry={ping.retry} />}
        {!ping.error && targets?.length === 0 && <p className="state">没有对这台机器生效的 ping 目标</p>}
        {!ping.error && targets?.length !== 0 && (
          <div className="chart-grid">
            {targets && pingWindow
              ? targets.map((target) => (
                  <PingChart
                    key={target.target_id}
                    target={target}
                    address={addresses?.get(target.target_id)}
                    window={pingWindow}
                    refreshing={ping.loading}
                  />
                ))
              : Array.from({ length: 2 }, (_, i) => <ChartSkeleton key={i} />)}
          </div>
        )}
      </section>
    </div>
  );
});

function precision(metricsStep?: number, pingStep?: number) {
  if (!metricsStep) return null;
  const suffix = pingStep && pingStep !== metricsStep ? `(ping ${formatStep(pingStep)})` : '';
  return `精度 ${formatStep(metricsStep)}${suffix}`;
}

function PingChart({
  target,
  address,
  window,
  refreshing,
}: {
  target: TargetPingHistory;
  address?: string;
  window: TimeWindow;
  refreshing: boolean;
}) {
  const model = useMemo(() => pingChart(target, window), [target, window]);
  const { latency, loss } = useMemo(() => pingSummary(target.series), [target]);
  return (
    <Chart
      model={model}
      refreshing={refreshing}
      heading={
        <>
          <span className="tag">{target.type.toUpperCase()}</span>
          <span className="chart-summary">
            平均延迟 <strong>{latency}</strong> · 丢包 <strong>{loss}</strong>
          </span>
          {address && <span className="chart-address">{address}</span>}
        </>
      }
    />
  );
}

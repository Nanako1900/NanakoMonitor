import type {
  HistoryRange,
  MetricsHistoryResponse,
  PingHistoryResponse,
  PublicMachineSummary,
  PublicPingTarget,
} from '../api/types';

const DAY = 86400;
const RANGES: Record<HistoryRange, { seconds: number; metrics: number; ping: number }> = {
  '1h': { seconds: 3600, metrics: 30, ping: 60 },
  '6h': { seconds: 6 * 3600, metrics: 30, ping: 60 },
  '24h': { seconds: DAY, metrics: 30, ping: 60 },
  '7d': { seconds: 7 * DAY, metrics: 300, ping: 300 },
  '30d': { seconds: 30 * DAY, metrics: 300, ping: 300 },
  '1y': { seconds: 365 * DAY, metrics: 3600, ping: 3600 },
};

/** 由时间戳决定的 0–1 伪随机数,刷新时同一时刻的值不变。 */
function noise(ts: number, seed: number) {
  const x = Math.sin(ts * 12.9898 + seed * 78.233) * 43758.5453;
  return x - Math.floor(x);
}
const wave = (ts: number, period: number) => (Math.sin((ts / period) * 2 * Math.PI) + 1) / 2;

/** 时间范围的 52%–58% 没有数据,用来检查曲线断开;机器离线后也没有数据。 */
function timeline(machine: PublicMachineSummary, range: HistoryRange, step: number) {
  const { seconds } = RANGES[range];
  const to = Math.floor(Date.now() / 1000 / step) * step;
  const from = to - seconds;
  const timestamps: number[] = [];
  const end = machine.online ? to : machine.last_seen_at ? Date.parse(machine.last_seen_at) / 1000 : 0;
  for (let ts = from; ts <= Math.min(to, end); ts += step) {
    const position = (ts - from) / seconds;
    if (position < 0.52 || position > 0.58) timestamps.push(ts);
  }
  return { from, to, seconds, timestamps };
}

export function metricsHistory(machine: PublicMachineSummary, range: HistoryRange): MetricsHistoryResponse {
  const step = RANGES[range].metrics;
  const { from, to, timestamps } = timeline(machine, range, step);
  const column = (fn: (ts: number) => number) => timestamps.map(fn);
  const int = (fn: (ts: number) => number) => column((ts) => Math.round(fn(ts)));
  const peak = step > 30 ? 1.6 : 1;

  const cpu = (ts: number) => 15 + 35 * wave(ts, DAY) + 12 * noise(ts, 1);
  const rx = (ts: number) => 2e5 + 2.4e6 * wave(ts, DAY) * (0.6 + 0.4 * noise(ts, 2));
  const tx = (ts: number) => 1e5 + 1.2e6 * wave(ts, DAY) * (0.6 + 0.4 * noise(ts, 3));
  const memTotal = machine.latest_metrics?.mem_total_bytes ?? 4 * 1024 ** 3;
  const swapTotal = machine.latest_metrics?.swap_total_bytes ?? 1024 ** 3;
  const diskTotal = machine.latest_metrics?.disk_total_bytes ?? 40 * 1024 ** 3;

  return {
    machine_id: machine.id,
    range,
    step_seconds: step,
    from_ts: from,
    to_ts: to,
    series: {
      timestamps,
      cpu_pct: column(cpu),
      cpu_max_pct: column((ts) => Math.min(100, cpu(ts) * peak)),
      load_1: column((ts) => cpu(ts) / 25),
      load_5: column((ts) => 0.5 + wave(ts, DAY) * 1.2 + noise(ts, 4) * 0.1),
      load_15: column((ts) => 0.5 + wave(ts - 1800, DAY)),
      mem_used_bytes: int((ts) => memTotal * (0.4 + 0.15 * wave(ts, DAY / 2) + 0.01 * noise(ts, 5))),
      mem_total_bytes: int(() => memTotal),
      swap_used_bytes: int((ts) => swapTotal * 0.1 * wave(ts, DAY)),
      swap_total_bytes: int(() => swapTotal),
      disk_used_bytes: int((ts) => diskTotal * (0.25 + (0.1 * (ts - from)) / (to - from))),
      disk_total_bytes: int(() => diskTotal),
      disk_read_bps: int((ts) => 3e5 * noise(ts, 6) ** 4),
      disk_write_bps: int((ts) => 1e5 + 5e5 * noise(ts, 7) ** 3),
      net_rx_bps: int(rx),
      net_rx_max_bps: int((ts) => rx(ts) * peak),
      net_tx_bps: int(tx),
      net_tx_max_bps: int((ts) => tx(ts) * peak),
      tcp_conns: int((ts) => 80 + 90 * wave(ts, DAY) + 10 * noise(ts, 8)),
      udp_conns: int((ts) => 10 + 8 * noise(ts, 9)),
      process_count: int((ts) => 138 + 10 * noise(ts, 10)),
    },
  };
}

/** 第一个目标依次出现 5 档丢包,其余目标只有零星丢包。 */
const LOSS_PERIODS = [
  { from: 0.1, to: 0.16, loss: 0.03 },
  { from: 0.25, to: 0.31, loss: 0.1 },
  { from: 0.4, to: 0.46, loss: 0.35 },
  { from: 0.68, to: 0.74, loss: 0.75 },
  { from: 0.85, to: 0.9, loss: 1 },
];

export function pingHistory(
  machine: PublicMachineSummary,
  targets: PublicPingTarget[],
  range: HistoryRange,
): PingHistoryResponse {
  const step = RANGES[range].ping;
  const { from, to, seconds, timestamps } = timeline(machine, range, step);

  return {
    machine_id: machine.id,
    range,
    step_seconds: step,
    from_ts: from,
    to_ts: to,
    targets: targets.map((target, index) => {
      const lossAt = (ts: number) => {
        const position = (ts - from) / seconds;
        if (index === 0) return LOSS_PERIODS.find((p) => position >= p.from && position < p.to)?.loss ?? 0;
        return noise(ts, 100 + index) > 0.995 ? 0.05 : 0;
      };
      const sent = timestamps.map(() => step);
      const loss = timestamps.map((ts) => Math.round(step * lossAt(ts)));
      const base = 28 + index * 6;
      const rtt = (fn: (ts: number) => number) =>
        timestamps.map((ts, i) => (loss[i] === sent[i] ? null : Number(fn(ts).toFixed(2))));
      const avg = (ts: number) => base + 8 * wave(ts, DAY) + 4 * noise(ts, 200 + index);
      return {
        target_id: target.id,
        name: target.name,
        type: target.type,
        sort_order: target.sort_order,
        series: {
          timestamps,
          sent_count: sent,
          loss_count: loss,
          loss_rate: loss.map((lost, i) => (lost / sent[i]) * 100),
          min_rtt_ms: rtt((ts) => avg(ts) - 3),
          avg_rtt_ms: rtt(avg),
          max_rtt_ms: rtt((ts) => avg(ts) + 15 * noise(ts, 300 + index)),
          jitter_ms: rtt((ts) => 0.5 + 2 * noise(ts, 400 + index)),
        },
      };
    }),
  };
}

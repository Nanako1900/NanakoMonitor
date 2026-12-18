import { memo, useCallback, useEffect } from 'react';
import { publicApi } from '../api/public';
import type { PublicMachineSummary } from '../api/types';
import { ErrorState } from '../components/ErrorState';
import { Layout } from '../components/Layout';
import { LiveBanner } from '../components/LiveBanner';
import { StatusBadge } from '../components/StatusBadge';
import { UsageBar } from '../components/UsageBar';
import { EMPTY, formatBytes, formatPercent, formatRate, formatUptime, percentOf } from '../lib/format';
import { useTitle } from '../lib/hooks';
import { machineStatus, STATUS_LABELS } from '../lib/machine';
import { Link } from '../lib/router';
import { useRequest } from '../lib/useRequest';
import { useLive } from '../live/liveStore';
import { publicLive } from '../live/publicLive';

export function Overview() {
  useTitle();
  const load = useCallback((signal: AbortSignal) => publicApi.listMachines(signal), []);
  const { data, error, retry } = useRequest(load);
  useEffect(() => {
    if (data) publicLive.seed(data.machines);
  }, [data]);
  const machines = useLive(publicLive, (s) => s.machines);
  const disconnected = useLive(publicLive, (s) => s.disconnected);

  return (
    <Layout
      brand={<h1>NanakoMonitor</h1>}
      aside={
        machines && (
          <span className="muted small">
            共 {machines.length} 台 · 在线 {machines.filter((m) => m.online).length} 台
          </span>
        )
      }
      footer={
        // 整页跳转:/admin 的登录守卫在服务端
        <a className="hit" href="/admin">
          管理后台
        </a>
      }
    >
      <LiveBanner disconnected={disconnected} />
      <MachineGrid machines={machines} errorMessage={error?.message} onRetry={retry} />
    </Layout>
  );
}

function MachineGrid({
  machines,
  errorMessage,
  onRetry,
}: {
  machines: PublicMachineSummary[] | null;
  errorMessage?: string;
  onRetry: () => void;
}) {
  if (!machines && errorMessage) return <ErrorState message={errorMessage} onRetry={onRetry} />;
  if (!machines) {
    return (
      <div className="machine-grid" aria-busy="true" aria-label="加载中">
        {[0, 1, 2].map((i) => (
          <div key={i} className="card machine-card">
            {[0, 1, 2, 3, 4].map((row) => (
              <div key={row} className="skeleton skeleton-line" />
            ))}
          </div>
        ))}
      </div>
    );
  }
  if (machines.length === 0) return <p className="state state--empty">暂无机器</p>;
  return (
    <ul className="machine-grid">
      {machines.map((machine) => (
        <li key={machine.id}>
          <MachineCard machine={machine} />
        </li>
      ))}
    </ul>
  );
}

const MachineCard = memo(function MachineCard({ machine }: { machine: PublicMachineSummary }) {
  const { name, system_info: system, latest_metrics: m } = machine;
  const systemText = system ? `${system.os_name} · ${system.arch}` : EMPTY;
  return (
    <Link
      href={`/machines/${encodeURIComponent(machine.id)}`}
      className={m ? 'card machine-card' : 'card machine-card machine-card--idle'}
      aria-label={`${name},${STATUS_LABELS[machineStatus(machine)]}`}
    >
      <h2 className="machine-name" title={name}>
        {name}
      </h2>
      <StatusBadge machine={machine} />
      <p className="machine-system" title={systemText}>
        {systemText}
      </p>
      <UsageRow label="CPU" meter="CPU 使用率" pct={m && m.cpu_pct} note={system && `${system.cpu_cores} 核`} />
      <UsageRow
        label="内存"
        meter="内存使用率"
        pct={m && percentOf(m.mem_used_bytes, m.mem_total_bytes)}
        note={m && `${formatBytes(m.mem_used_bytes)} / ${formatBytes(m.mem_total_bytes)}`}
      />
      <UsageRow
        label="磁盘"
        meter="磁盘使用率"
        pct={m && percentOf(m.disk_used_bytes, m.disk_total_bytes)}
        note={m && `${formatBytes(m.disk_used_bytes)} / ${formatBytes(m.disk_total_bytes)}`}
      />
      <p className="row">
        <span className="muted">网络</span>
        <span>{m ? `↓ ${formatRate(m.net_rx_bps)}\u2003↑ ${formatRate(m.net_tx_bps)}` : EMPTY}</span>
      </p>
      <p className="row">
        <span className="muted">运行</span>
        <span>{formatUptime(m?.uptime_seconds)}</span>
      </p>
    </Link>
  );
});

function UsageRow(props: { label: string; meter: string; pct: number | null; note: string | null }) {
  return (
    <div>
      <p className="row">
        <span className="muted">{props.label}</span>
        <span>{props.pct == null ? EMPTY : [formatPercent(props.pct), props.note].filter(Boolean).join(' · ')}</span>
      </p>
      <UsageBar label={props.meter} pct={props.pct} />
    </div>
  );
}

import { memo, useCallback, useEffect } from 'react';
import { publicApi } from '../api/public';
import type { PublicMachineSummary } from '../api/types';
import { ErrorState } from '../components/ErrorState';
import { Icon } from '../components/Icon';
import { Layout } from '../components/Layout';
import { LiveBanner } from '../components/LiveBanner';
import { RelativeTime } from '../components/RelativeTime';
import { StatusBadge } from '../components/StatusBadge';
import { UsageBar, UsageValue } from '../components/UsageBar';
import { EMPTY, formatRate, formatUptime, formatUsedOfTotal, percentOf } from '../lib/format';
import { useTitle } from '../lib/hooks';
import { machineStatus, STATUS_LABELS, type Metric } from '../lib/machine';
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
          <div key={i} className="card machine-card machine-card--skeleton">
            <div className="skeleton skeleton-line" />
            <div className="skeleton skeleton-block" />
            <div className="skeleton skeleton-line" />
          </div>
        ))}
      </div>
    );
  }
  if (machines.length === 0) {
    return (
      <div className="state state--empty">
        <Icon name="server" />
        <p>暂无机器</p>
      </div>
    );
  }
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

export const MachineCard = memo(function MachineCard({ machine }: { machine: PublicMachineSummary }) {
  const { name, system_info: system, latest_metrics: m } = machine;
  const status = machineStatus(machine);
  const systemText = system && `${system.os_name} · ${system.arch}`;
  const lastSeen = status === 'offline' && (
    <>
      最后在线 <RelativeTime iso={machine.last_seen_at!} />
    </>
  );
  return (
    <Link
      href={`/machines/${encodeURIComponent(machine.id)}`}
      className="card machine-card"
      aria-label={`${name},${STATUS_LABELS[status]}`}
    >
      <div className="machine-head">
        <h2 className="machine-name" title={name}>
          {name}
        </h2>
        <StatusBadge machine={machine} showSeen={false} />
        {systemText && (
          <p className="machine-sub" title={systemText}>
            {systemText}
          </p>
        )}
        {m && lastSeen && <p className="machine-sub">{lastSeen}</p>}
      </div>
      {m ? (
        <>
          <div className="machine-metrics">
            <Usage metric="cpu" label="CPU" meter="CPU 使用率" pct={m.cpu_pct} note={system && `${system.cpu_cores} 核`} />
            <Usage
              metric="mem"
              label="内存"
              meter="内存使用率"
              pct={percentOf(m.mem_used_bytes, m.mem_total_bytes)}
              note={usedOfTotal(m.mem_used_bytes, m.mem_total_bytes)}
            />
            <Usage
              metric="disk"
              label="磁盘"
              meter="磁盘使用率"
              pct={percentOf(m.disk_used_bytes, m.disk_total_bytes)}
              note={usedOfTotal(m.disk_used_bytes, m.disk_total_bytes)}
            />
          </div>
          <dl className="machine-foot">
            <div>
              <dt>↓ 下行</dt>
              <dd>{formatRate(m.net_rx_bps)}</dd>
            </div>
            <div>
              <dt>↑ 上行</dt>
              <dd>{formatRate(m.net_tx_bps)}</dd>
            </div>
            <div>
              <dt>运行</dt>
              <dd>{formatUptime(m.uptime_seconds)}</dd>
            </div>
          </dl>
        </>
      ) : (
        <p className={`machine-empty machine-empty--${status}`}>
          <Icon name={status} className={`icon--${status}`} />
          <span>
            {status === 'offline' && <>已离线 · {lastSeen}</>}
            {status === 'pending' && '等待 agent 首次连接'}
            {status === 'online' && '已连接,等待第一份数据'}
          </span>
        </p>
      )}
    </Link>
  );
});

/** 数字和单位之间不换行:卡片窄时折成"12.0 /"和"40.0 GiB"。 */
const usedOfTotal = (used: number, total: number) =>
  total ? formatUsedOfTotal(used, total).replace(/ (\S+)$/, '\u00a0$1') : null;

function Usage(props: { metric: Metric; label: string; meter: string; pct: number | null; note: string | null }) {
  return (
    <div data-metric={props.metric}>
      <span className="machine-label">{props.label}</span>
      <span className="machine-value">
        <UsageValue pct={props.pct} />
      </span>
      {/* 没有百分比时留一条空轨道,三栏保持对齐 */}
      {props.pct == null ? <div className="usage" /> : <UsageBar label={props.meter} pct={props.pct} />}
      <span className="machine-note">{props.note ?? EMPTY}</span>
    </div>
  );
}

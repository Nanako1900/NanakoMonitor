import { useCallback, useEffect, type ReactNode } from 'react';
import { publicApi } from '../api/public';
import type { HistoryRange, PublicMachineSummary, RealtimeMetrics, SystemInfo } from '../api/types';
import { HistorySection } from '../charts/HistorySection';
import { DEFAULT_RANGE, isRange } from '../charts/series';
import { ErrorState } from '../components/ErrorState';
import { Layout } from '../components/Layout';
import { LiveBanner } from '../components/LiveBanner';
import { RelativeTime } from '../components/RelativeTime';
import { StatusBadge } from '../components/StatusBadge';
import { UsageBar } from '../components/UsageBar';
import {
  EMPTY,
  formatBytes,
  formatCount,
  formatDateTime,
  formatLoad,
  formatPercent,
  formatRate,
  formatUptime,
  percentOf,
} from '../lib/format';
import { useTitle } from '../lib/hooks';
import { Link, navigate, useLocation } from '../lib/router';
import { useRequest } from '../lib/useRequest';
import { useLive } from '../live/liveStore';
import { publicLive } from '../live/publicLive';

export function MachineDetail({ id }: { id: string }) {
  const range = useRangeParam();
  const load = useCallback((signal: AbortSignal) => publicApi.getMachine(id, signal), [id]);
  const { data, error, retry } = useRequest(load);
  const live = useLive(publicLive, (s) => s.machines?.find((m) => m.id === id));
  const synced = useLive(publicLive, (s) => s.synced);
  const disconnected = useLive(publicLive, (s) => s.disconnected);

  // 收到过 snapshot 后以实时机器表为准:表里没有就是已删除或未公开
  const machine = live ?? (synced ? undefined : data?.machine);
  const missing = !machine && (synced || error?.code === 'MACHINE_NOT_FOUND');
  useTitle(machine?.name);

  let content: ReactNode;
  if (missing) {
    content = (
      <div className="state">
        <p>机器不存在或未公开</p>
        <Link className="hit" href="/">
          返回总览
        </Link>
      </div>
    );
  } else if (!machine && error) {
    content = <ErrorState message={error.message} onRetry={retry} />;
  } else {
    content = (
      <>
        {machine ? <MachineBody machine={machine} /> : <DetailSkeleton />}
        <HistorySection machineId={id} api={publicApi} range={range} onRangeChange={setRangeParam} />
      </>
    );
  }

  return (
    <Layout brand={<Link href="/">NanakoMonitor</Link>}>
      <LiveBanner disconnected={disconnected} />
      {!missing && (
        <Link className="hit" href="/">
          ← 总览
        </Link>
      )}
      {content}
    </Layout>
  );
}

function setRangeParam(range: HistoryRange) {
  const url = new URL(window.location.href);
  url.searchParams.set('range', range);
  navigate(url.pathname + url.search, { replace: true });
}

/** 缺省或不合法的 range 按 24h 处理,并改写地址栏。 */
function useRangeParam() {
  const value = useLocation().search.get('range');
  const valid = isRange(value);
  useEffect(() => {
    if (!valid) setRangeParam(DEFAULT_RANGE);
  }, [valid]);
  return valid ? value : DEFAULT_RANGE;
}

function MachineBody({ machine }: { machine: PublicMachineSummary }) {
  const offlineSince = !machine.online && machine.last_seen_at;
  return (
    <>
      <div className="detail-title">
        <h1>{machine.name}</h1>
        <StatusBadge machine={machine} />
      </div>
      <div role="status">
        {offlineSince && (
          <p className="banner">
            这台机器已离线,最后在线 {formatDateTime(new Date(offlineSince))}(<RelativeTime iso={offlineSince} />)
          </p>
        )}
      </div>
      <section aria-labelledby="system-title">
        <h2 id="system-title">机器信息</h2>
        <div className="card">
          <SystemDetails system={machine.system_info} />
        </div>
      </section>
      <section aria-labelledby="realtime-title">
        <h2 id="realtime-title">实时数据</h2>
        {machine.latest_metrics ? (
          <Realtime metrics={machine.latest_metrics} />
        ) : (
          <p className="card muted">暂无实时数据</p>
        )}
      </section>
    </>
  );
}

function SystemDetails({ system }: { system: SystemInfo | null }) {
  if (!system) return <p className="muted">这台机器还没有上报机器信息</p>;
  const rows = [
    ['系统', system.os_name],
    ['内核', system.kernel_version],
    ['架构', system.arch],
    ['CPU', `${system.cpu_model}(${system.cpu_cores} 核)`],
    ['虚拟化', system.virt_type],
  ];
  return (
    <dl className="system-list">
      {rows.map(([label, value]) => (
        <div key={label}>
          <dt>{label}</dt>
          <dd>{value}</dd>
        </div>
      ))}
    </dl>
  );
}

function Realtime({ metrics: m }: { metrics: RealtimeMetrics }) {
  const usedOfTotal = (used: number, total: number) => `${formatBytes(used)} / ${formatBytes(total)}`;
  const usage = (label: string, pct: number | null, detail?: string) => (
    <>
      <p className="tile-value">
        {formatPercent(pct)}
        {pct != null && detail && <span className="muted small">{detail}</span>}
      </p>
      <UsageBar label={label} pct={pct} />
    </>
  );
  return (
    <>
      <div className="tiles">
        <Tile title="CPU" note={`负载 ${[m.load_1, m.load_5, m.load_15].map(formatLoad).join(' / ')}`}>
          {usage('CPU 使用率', m.cpu_pct)}
        </Tile>
        <Tile
          title="内存"
          note={m.swap_total_bytes ? `Swap ${usedOfTotal(m.swap_used_bytes, m.swap_total_bytes)}` : 'Swap 未启用'}
        >
          {usage(
            '内存使用率',
            percentOf(m.mem_used_bytes, m.mem_total_bytes),
            usedOfTotal(m.mem_used_bytes, m.mem_total_bytes),
          )}
        </Tile>
        <Tile title="磁盘总量">
          {usage(
            '磁盘使用率',
            percentOf(m.disk_used_bytes, m.disk_total_bytes),
            usedOfTotal(m.disk_used_bytes, m.disk_total_bytes),
          )}
        </Tile>
        <Tile title="磁盘读写">
          读 {formatRate(m.disk_read_bps)} · 写 {formatRate(m.disk_write_bps)}
        </Tile>
        <Tile title="网络速率">
          ↓ {formatRate(m.net_rx_bps)} · ↑ {formatRate(m.net_tx_bps)}
        </Tile>
        <Tile title="累计流量">
          ↓ {formatBytes(m.net_rx_total_bytes)} · ↑ {formatBytes(m.net_tx_total_bytes)}(开机以来)
        </Tile>
        <Tile title="连接与进程">
          TCP {formatCount(m.tcp_conns)} · UDP {formatCount(m.udp_conns)} · 进程 {formatCount(m.process_count)}
        </Tile>
        <Tile title="运行时长">{formatUptime(m.uptime_seconds)}</Tile>
      </div>

      <div className="card mounts">
        <h3>挂载点</h3>
        {m.disks.length === 0 && <p className="muted">{EMPTY}</p>}
        <ul>
          {m.disks.map((disk, i) => {
            const pct = percentOf(disk.used_bytes, disk.total_bytes);
            return (
              <li key={`${i}:${disk.mountpoint}`}>
                <span className="mount-path" title={disk.mountpoint}>
                  {disk.mountpoint}
                </span>
                <span className="muted small">{disk.fs_type}</span>
                <span className="mount-usage">
                  {pct == null ? EMPTY : <UsageBar label={`${disk.mountpoint} 使用率`} pct={pct} />}
                </span>
                <span className="mount-size small">{usedOfTotal(disk.used_bytes, disk.total_bytes)}</span>
              </li>
            );
          })}
        </ul>
        {m.disks_truncated && (
          <p className="muted small">挂载点超过 64 个,只列出其中 64 个(含 /);上方磁盘总量按全部挂载点统计。</p>
        )}
      </div>
    </>
  );
}

function Tile({ title, note, children }: { title: string; note?: string; children: ReactNode }) {
  return (
    <div className="card tile">
      <h3>{title}</h3>
      <div>{children}</div>
      {note && <p className="muted small">{note}</p>}
    </div>
  );
}

function DetailSkeleton() {
  return (
    <div className="detail-skeleton" aria-busy="true" aria-label="加载中">
      <div className="skeleton skeleton-title" />
      <div className="skeleton skeleton-block" />
      <div className="tiles">
        {[0, 1, 2].map((i) => (
          <div key={i} className="skeleton skeleton-block" />
        ))}
      </div>
      <div className="skeleton skeleton-block" />
    </div>
  );
}

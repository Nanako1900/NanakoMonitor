import { useCallback, useEffect, useMemo, type ReactNode } from 'react';
import { publicApi } from '../api/public';
import type { HistoryRange, PublicMachineSummary, PublicPingTarget, RealtimeMetrics, SystemInfo } from '../api/types';
import { HistorySection } from '../charts/HistorySection';
import { DEFAULT_RANGE, isRange } from '../charts/series';
import { ErrorState } from '../components/ErrorState';
import { Icon } from '../components/Icon';
import { Layout } from '../components/Layout';
import { LiveBanner } from '../components/LiveBanner';
import { RelativeTime } from '../components/RelativeTime';
import { StatusBadge } from '../components/StatusBadge';
import { UsageBar, UsageValue } from '../components/UsageBar';
import {
  EMPTY,
  formatBytes,
  formatCount,
  formatDateTime,
  formatLoad,
  formatRate,
  formatUptime,
  percentOf,
} from '../lib/format';
import { useTitle } from '../lib/hooks';
import type { Metric } from '../lib/machine';
import { Link, navigate, useLocation } from '../lib/router';
import { useRequest } from '../lib/useRequest';
import { useLive, type LiveStore } from '../live/liveStore';
import { publicLive } from '../live/publicLive';

export function MachineDetail({ id }: { id: string }) {
  const disconnected = useLive(publicLive, (s) => s.disconnected);
  return (
    <Layout brand={<Link href="/">NanakoMonitor</Link>}>
      <LiveBanner disconnected={disconnected} />
      <DetailContent
        id={id}
        api={publicApi}
        store={publicLive}
        back={{ href: '/', label: '← 总览' }}
        missing={{ message: '机器不存在或未公开', link: '返回总览' }}
      />
    </Layout>
  );
}

interface DetailContentProps<M extends PublicMachineSummary, T extends PublicPingTarget> {
  id: string;
  /** 公开接口或管理接口,两者的历史数据格式相同 */
  api: Pick<typeof publicApi, 'getMetrics' | 'getPing'> & {
    getMachine: (id: string, signal?: AbortSignal) => Promise<{ machine: M; ping_targets: T[] }>;
  };
  store: LiveStore<M>;
  back: { href: string; label: string };
  missing: { message: string; link: string };
  /** 标题下方的附加信息(仅后台) */
  meta?: (machine: M) => ReactNode;
  /** ping 图标题下显示的目标地址(仅后台) */
  targetAddress?: (target: T) => string;
}

/** 公开详情页与后台详情页共用的内容,不含页面框架。targetAddress 需要引用稳定。 */
export function DetailContent<M extends PublicMachineSummary, T extends PublicPingTarget>({
  id,
  api,
  store,
  back,
  missing: missingText,
  meta,
  targetAddress,
}: DetailContentProps<M, T>) {
  const range = useRangeParam();
  const load = useCallback((signal: AbortSignal) => api.getMachine(id, signal), [api, id]);
  const { data, error, retry } = useRequest(load);
  const live = useLive(store, (s) => s.machines?.find((m) => m.id === id));
  const synced = useLive(store, (s) => s.synced);
  const addresses = useMemo(
    () => targetAddress && data && new Map(data.ping_targets.map((t) => [t.id, targetAddress(t)])),
    [targetAddress, data],
  );

  // 收到过 snapshot 后以实时机器表为准:表里没有就是已删除或未公开
  const machine = live ?? (synced ? undefined : data?.machine);
  const missing = !machine && (synced || error?.code === 'MACHINE_NOT_FOUND');
  useTitle(machine?.name);

  if (missing) {
    return (
      <div className="state">
        <p>{missingText.message}</p>
        <Link className="hit" href={back.href}>
          {missingText.link}
        </Link>
      </div>
    );
  }
  return (
    <>
      <Link className="hit" href={back.href}>
        {back.label}
      </Link>
      {!machine && error ? (
        <ErrorState message={error.message} onRetry={retry} />
      ) : (
        <>
          {machine ? <MachineBody machine={machine} meta={meta?.(machine)} /> : <DetailSkeleton />}
          <HistorySection machineId={id} api={api} range={range} onRangeChange={setRangeParam} addresses={addresses} />
        </>
      )}
    </>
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

function MachineBody({ machine, meta }: { machine: PublicMachineSummary; meta?: ReactNode }) {
  const offlineSince = !machine.online && machine.last_seen_at;
  return (
    <>
      <div className="detail-title">
        <h1>{machine.name}</h1>
        <StatusBadge machine={machine} />
        {meta}
      </div>
      <div role="status">
        {offlineSince && (
          <div className="banner">
            <Icon name="alert" className="icon--warning" />
            <p>
              这台机器已离线,最后在线 {formatDateTime(new Date(offlineSince))}(<RelativeTime iso={offlineSince} />)
            </p>
          </div>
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
        <UsageValue pct={pct} />
        {pct != null && detail && <span className="muted small">{detail}</span>}
      </p>
      <UsageBar label={label} pct={pct} />
    </>
  );
  return (
    <>
      <div className="tiles">
        <Tile metric="cpu" title="CPU" note={`负载 ${[m.load_1, m.load_5, m.load_15].map(formatLoad).join(' / ')}`}>
          {usage('CPU 使用率', m.cpu_pct)}
        </Tile>
        <Tile
          metric="mem"
          title="内存"
          note={m.swap_total_bytes ? `Swap ${usedOfTotal(m.swap_used_bytes, m.swap_total_bytes)}` : 'Swap 未启用'}
        >
          {usage(
            '内存使用率',
            percentOf(m.mem_used_bytes, m.mem_total_bytes),
            usedOfTotal(m.mem_used_bytes, m.mem_total_bytes),
          )}
        </Tile>
        <Tile metric="disk" title="磁盘总量">
          {usage(
            '磁盘使用率',
            percentOf(m.disk_used_bytes, m.disk_total_bytes),
            usedOfTotal(m.disk_used_bytes, m.disk_total_bytes),
          )}
        </Tile>
        <Tile metric="disk" title="磁盘读写">
          <Pairs
            rows={[
              ['读', formatRate(m.disk_read_bps)],
              ['写', formatRate(m.disk_write_bps)],
            ]}
          />
        </Tile>
        <Tile metric="net" title="网络速率">
          <Pairs
            rows={[
              ['↓ 下行', formatRate(m.net_rx_bps)],
              ['↑ 上行', formatRate(m.net_tx_bps)],
            ]}
          />
        </Tile>
        <Tile metric="net" title="累计流量" note="开机以来">
          <Pairs
            rows={[
              ['↓ 下行', formatBytes(m.net_rx_total_bytes)],
              ['↑ 上行', formatBytes(m.net_tx_total_bytes)],
            ]}
          />
        </Tile>
        <Tile metric="net" title="连接与进程">
          <Pairs
            rows={[
              ['TCP', formatCount(m.tcp_conns)],
              ['UDP', formatCount(m.udp_conns)],
              ['进程', formatCount(m.process_count)],
            ]}
          />
        </Tile>
        <Tile title="运行时长">
          <p className="tile-value">
            <strong>{formatUptime(m.uptime_seconds)}</strong>
          </p>
        </Tile>
      </div>

      <div className="card mounts" data-metric="disk">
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

function Pairs({ rows }: { rows: [label: string, value: string][] }) {
  return (
    <dl className="tile-pairs">
      {rows.map(([label, value]) => (
        <div key={label}>
          <dt>{label}</dt>
          <dd>{value}</dd>
        </div>
      ))}
    </dl>
  );
}

function Tile(props: { title: string; metric?: Metric; note?: string; children: ReactNode }) {
  const { title, metric, note, children } = props;
  return (
    <div className="card tile" data-metric={metric}>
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
        {Array.from({ length: 8 }, (_, i) => (
          <div key={i} className="skeleton skeleton-block" />
        ))}
      </div>
      <div className="skeleton skeleton-block" />
    </div>
  );
}

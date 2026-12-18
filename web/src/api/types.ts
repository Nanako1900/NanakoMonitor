// 与 docs/contracts/openapi.yaml 的 schema 一一对应,字段不另起别名。

export type HistoryRange = '1h' | '6h' | '24h' | '7d' | '30d' | '1y';
export type ProbeType = 'icmp' | 'tcp';

export interface SystemInfo {
  os_name: string;
  kernel_version: string;
  arch: 'amd64' | 'arm64';
  cpu_model: string;
  cpu_cores: number;
  virt_type: string;
}

export interface DiskMountUsage {
  mountpoint: string;
  fs_type: string;
  used_bytes: number;
  total_bytes: number;
}

/** 所有 `*_bps` 字段的单位都是字节/秒。 */
export interface RealtimeMetrics {
  cpu_pct: number;
  load_1: number;
  load_5: number;
  load_15: number;
  mem_used_bytes: number;
  mem_total_bytes: number;
  swap_used_bytes: number;
  swap_total_bytes: number;
  disk_used_bytes: number;
  disk_total_bytes: number;
  disks: DiskMountUsage[];
  disks_truncated: boolean;
  disk_read_bps: number;
  disk_write_bps: number;
  net_rx_bps: number;
  net_tx_bps: number;
  net_rx_total_bytes: number;
  net_tx_total_bytes: number;
  tcp_conns: number;
  udp_conns: number;
  process_count: number;
  uptime_seconds: number;
}

export interface PublicMachineSummary {
  id: string;
  name: string;
  sort_order: number;
  online: boolean;
  last_seen_at: string | null;
  system_info: SystemInfo | null;
  latest_metrics: RealtimeMetrics | null;
}

export interface PublicMachineListResponse {
  server_time: string;
  machines: PublicMachineSummary[];
}

export interface PublicPingTarget {
  id: string;
  name: string;
  type: ProbeType;
  sort_order: number;
}

export interface PublicMachineDetailResponse {
  server_time: string;
  machine: PublicMachineSummary;
  ping_targets: PublicPingTarget[];
}

export type MetricsColumn =
  | 'cpu_pct'
  | 'cpu_max_pct'
  | 'load_1'
  | 'load_5'
  | 'load_15'
  | 'mem_used_bytes'
  | 'mem_total_bytes'
  | 'swap_used_bytes'
  | 'swap_total_bytes'
  | 'disk_used_bytes'
  | 'disk_total_bytes'
  | 'disk_read_bps'
  | 'disk_write_bps'
  | 'net_rx_bps'
  | 'net_rx_max_bps'
  | 'net_tx_bps'
  | 'net_tx_max_bps'
  | 'tcp_conns'
  | 'udp_conns'
  | 'process_count';

export type MetricsColumnarSeries = { timestamps: number[] } & Record<MetricsColumn, number[]>;

export interface MetricsHistoryResponse {
  machine_id: string;
  range: HistoryRange;
  step_seconds: number;
  from_ts: number;
  to_ts: number;
  series: MetricsColumnarSeries;
}

export interface PingColumnarSeries {
  timestamps: number[];
  sent_count: number[];
  loss_count: number[];
  loss_rate: number[];
  min_rtt_ms: (number | null)[];
  avg_rtt_ms: (number | null)[];
  max_rtt_ms: (number | null)[];
  jitter_ms: (number | null)[];
}

export interface TargetPingHistory {
  target_id: string;
  name: string;
  type: ProbeType;
  sort_order: number;
  series: PingColumnarSeries;
}

export interface PingHistoryResponse {
  machine_id: string;
  range: HistoryRange;
  step_seconds: number;
  from_ts: number;
  to_ts: number;
  targets: TargetPingHistory[];
}

export interface AdminSessionResponse {
  sub: string;
  name: string;
  /** 没有头像时为空字符串 */
  picture: string;
  expires_at: string;
  panel_version: string;
}

export interface AdminMachine extends PublicMachineSummary {
  is_public: boolean;
  agent_version: string | null;
  ipv4: string | null;
  ipv6: string | null;
  upgrade_command: string;
  created_at: string;
  updated_at: string;
}

export interface AdminMachineListResponse {
  server_time: string;
  panel_version: string;
  uninstall_command: string;
  machines: AdminMachine[];
}

export interface AdminMachineDetailResponse {
  server_time: string;
  machine: AdminMachine;
  ping_targets: AdminPingTarget[];
}

export interface CreateMachineRequest {
  name: string;
  is_public?: boolean;
}

export type UpdateMachineRequest = Partial<Pick<AdminMachine, 'name' | 'is_public'>>;

/** 明文 key 只在这一次响应里出现(AC-12)。 */
export interface MachineKeyIssuedResponse {
  machine: AdminMachine;
  agent_key: string;
  install_command: string;
}

export type TargetScope = 'all' | 'selected';

export interface AdminPingTarget extends PublicPingTarget {
  address: string;
  port: number | null;
  enabled: boolean;
  scope: TargetScope;
  machine_ids: string[];
  created_at: string;
  updated_at: string;
}

export interface AdminPingTargetListResponse {
  targets: AdminPingTarget[];
}

export type CreatePingTargetRequest = Pick<
  AdminPingTarget,
  'name' | 'type' | 'address' | 'port' | 'enabled' | 'scope' | 'machine_ids'
>;
export type UpdatePingTargetRequest = Partial<CreatePingTargetRequest>;

export interface ErrorResponse {
  error: { code: string; message: string; details?: Record<string, unknown> | null };
}

/** 浏览器 WebSocket 消息(docs/contracts/browser-ws-protocol.md §2);公开端与管理端只有机器模型不同。 */
export type LiveMessage<M extends PublicMachineSummary> =
  | { type: 'snapshot'; ts: string; data: { machines: M[] } }
  | {
      type: 'realtime';
      ts: string;
      data: Pick<PublicMachineSummary, 'online' | 'last_seen_at' | 'latest_metrics'> & { machine_id: string };
    }
  | { type: 'machine_upserted'; ts: string; data: { machine: M } }
  | { type: 'machine_removed'; ts: string; data: { machine_id: string } };

import type { AdminMachine, AdminPingTarget, RealtimeMetrics, SystemInfo } from '../api/types';
import type { Scenario } from './scenario';

const GIB = 1024 ** 3;
const uuid = (group: string, n: number) => `0198c4a1-${group}-7000-8000-${String(n).padStart(12, '0')}`;

const DEBIAN: SystemInfo = {
  os_name: 'Debian GNU/Linux 12 (bookworm)',
  kernel_version: '6.1.0-28-amd64',
  arch: 'amd64',
  cpu_model: 'AMD EPYC 7763 64-Core Processor',
  cpu_cores: 4,
  virt_type: 'kvm',
};

const METRICS: RealtimeMetrics = {
  cpu_pct: 37.4,
  load_1: 1.42,
  load_5: 1.18,
  load_15: 0.95,
  mem_used_bytes: 2 * GIB,
  mem_total_bytes: 4 * GIB,
  swap_used_bytes: 0,
  swap_total_bytes: GIB,
  disk_used_bytes: 12 * GIB,
  disk_total_bytes: 40 * GIB,
  disks: [{ mountpoint: '/', fs_type: 'ext4', used_bytes: 12 * GIB, total_bytes: 40 * GIB }],
  disks_truncated: false,
  disk_read_bps: 40960,
  disk_write_bps: 163840,
  net_rx_bps: 1250000,
  net_tx_bps: 840000,
  net_rx_total_bytes: 98765432100,
  net_tx_total_bytes: 54321098700,
  tcp_conns: 128,
  udp_conns: 14,
  process_count: 142,
  uptime_seconds: 864210,
};

export const PANEL_VERSION = 'v0.1.0';
export const SCRIPTS_URL = `https://raw.githubusercontent.com/Nanako1900/NanakoMonitor/${PANEL_VERSION}/scripts`;

/** 刚新建、agent 还没有连接过的机器。 */
export function newMachine(id: string, name: string, is_public: boolean, sort_order: number): AdminMachine {
  const now = new Date().toISOString();
  return {
    id,
    name,
    is_public,
    sort_order,
    online: false,
    last_seen_at: null,
    agent_version: null,
    ipv4: null,
    ipv6: null,
    system_info: null,
    latest_metrics: null,
    upgrade_command: `curl -fsSL ${SCRIPTS_URL}/install.sh | sh -s -- --version ${PANEL_VERSION}`,
    created_at: now,
    updated_at: now,
  };
}

/** agent 连上之后的机器。IP 都取自文档专用地址段。 */
export const connectedMachine = (machine: AdminMachine): AdminMachine => ({
  ...machine,
  online: true,
  last_seen_at: new Date().toISOString(),
  agent_version: PANEL_VERSION,
  ipv4: machine.ipv4 ?? `203.0.113.${(machine.sort_order % 250) + 1}`,
  ipv6: machine.ipv6 ?? `2001:db8:85a3:8d3:1319:8a2e:370:${(0x7300 + machine.sort_order).toString(16)}`,
  system_info: machine.system_info ?? DEBIAN,
  latest_metrics: METRICS,
});

const machine = (n: number, name: string, patch: Partial<AdminMachine> = {}): AdminMachine => ({
  ...connectedMachine(newMachine(uuid('1111', n), name, true, n)),
  ...patch,
});

export function createMachines(scenario: Scenario): AdminMachine[] {
  if (scenario === 'empty') return [];
  if (scenario === 'many') return Array.from({ length: 100 }, (_, i) => machine(i + 1, `节点-${i + 1}`));
  return [
    machine(1, '东京-01'),
    machine(2, '香港-02', {
      latest_metrics: {
        ...METRICS,
        cpu_pct: 96.3,
        mem_used_bytes: Math.round(3.4 * GIB),
        disk_used_bytes: 3800 * GIB,
        disk_total_bytes: 4096 * GIB,
        disks: Array.from({ length: 64 }, (_, i) => ({
          mountpoint: i === 0 ? '/' : `/srv/storage/datacenter-hongkong/volume-${i}/very/long/path/for/backup`,
          fs_type: i % 2 ? 'xfs' : 'ext4',
          used_bytes: Math.round((64 - i) * 0.9 * GIB),
          total_bytes: 64 * GIB,
        })),
        disks_truncated: true,
      },
    }),
    machine(3, '法兰克福数据中心二号机房主数据库只读副本兼离线报表计算与夜间备份归档服务器eu-central-01', {
      system_info: {
        ...DEBIAN,
        os_name: 'Ubuntu 24.04.1 LTS (Noble Numbat) with Extended Security Maintenance',
        arch: 'arm64',
        cpu_model: 'Ampere(R) Altra(R) Max Processor M128-30 @ 3.00GHz (Neoverse-N1)',
        cpu_cores: 128,
        virt_type: 'dedicated',
      },
      latest_metrics: { ...METRICS, cpu_pct: 4.2, swap_total_bytes: 0, uptime_seconds: 2820 },
    }),
    machine(4, '洛杉矶-03', {
      online: false,
      last_seen_at: new Date(Date.now() - OFFLINE_SECONDS * 1000).toISOString(),
      latest_metrics: null,
    }),
    newMachine(uuid('1111', 5), '新加坡-04', true, 5),
    machine(6, '内网备份-05', { is_public: false, ipv6: null }),
  ];
}

/** "洛杉矶-03"离线的时长,它的历史也在那时停止。 */
const OFFLINE_SECONDS = 3 * 3600;

export function createTargets(scenario: Scenario): AdminPingTarget[] {
  if (scenario === 'no-targets') return [];
  const created_at = new Date().toISOString();
  const target = (n: number, name: string, patch: Partial<AdminPingTarget> = {}): AdminPingTarget => ({
    id: uuid('0000', n),
    name,
    type: 'icmp',
    address: `198.51.100.${n}`,
    port: null,
    enabled: true,
    scope: 'all',
    machine_ids: [],
    sort_order: n,
    created_at,
    updated_at: created_at,
    ...patch,
  });
  const presets = ['北京', '上海', '广州'].flatMap((city) => ['电信', '联通', '移动'].map((isp) => city + isp));
  const targets = presets.map((name, i) => target(i + 1, name));
  if (scenario === 'empty') return targets;
  if (scenario === 'many') {
    const custom = Array.from({ length: 21 }, (_, i) => target(i + 10, `自建目标 ${i + 10}`, { type: 'tcp', port: 443 }));
    return [...targets, ...custom];
  }
  return [
    ...targets,
    target(10, '自建目标 10', {
      type: 'tcp',
      address: '2001:db8:85a3:8d3:1319:8a2e:370:7348',
      port: 443,
      scope: 'selected',
      machine_ids: [1, 2, 6].map((n) => uuid('1111', n)),
    }),
    target(11, '已经停用的备用线路探测目标用来检查很长的名称在表格和卡片里是否会省略', {
      address: 'probe.backup-line.very-long-subdomain-for-layout-check.example.com',
      enabled: false,
    }),
  ];
}

const jitter = (value: number, ratio: number) => Math.max(0, value * (1 + (Math.random() - 0.5) * ratio));

/** 2 秒后的下一组实时数据。 */
export function nextMetrics(m: RealtimeMetrics): RealtimeMetrics {
  const rx = Math.round(jitter(m.net_rx_bps || 1e6, 0.4));
  const tx = Math.round(jitter(m.net_tx_bps || 5e5, 0.4));
  return {
    ...m,
    cpu_pct: Math.min(100, jitter(m.cpu_pct, 0.1)),
    load_1: jitter(m.load_1, 0.05),
    disk_read_bps: Math.round(jitter(40960, 1)),
    disk_write_bps: Math.round(jitter(163840, 1)),
    net_rx_bps: rx,
    net_tx_bps: tx,
    net_rx_total_bytes: m.net_rx_total_bytes + rx * 2,
    net_tx_total_bytes: m.net_tx_total_bytes + tx * 2,
    uptime_seconds: m.uptime_seconds + 2,
  };
}

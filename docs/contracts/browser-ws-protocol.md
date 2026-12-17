# 浏览器实时数据 WebSocket 协议

本文规定前端页面(公开页与管理后台)订阅面板实时状态的 WebSocket 协议,对应 `AC-11`、`AC-20`、`AC-21`、`AC-23`、`AC-25`、`AC-40`、`AC-41`。所有字段结构与 `docs/contracts/openapi.yaml` 中的 Schema 完全一致,前端可直接据此构造 Mock 流。

---

## 1. 端点与权限隔离

为在类型与代码层面彻底杜绝未公开机器及敏感字段泄露(`AC-40`、`AC-41`),公开页面与管理后台使用**两个物理隔离的只读 WebSocket 端点**:

| 端点 | 鉴权要求 | `Origin` 要求 | 推送范围与字段边界 |
|---|---|---|---|
| `GET /api/v1/public/ws` | 无需登录 | 若带 `Origin`,允许同源访问 | **仅 `is_public = true` 的机器**;严格使用 `PublicMachineSummary` 模型,**绝不含 `ipv4`、`ipv6`、`hostname`、`agent_version`、`key` 及任何未公开机器事件**(`AC-40`)。 |
| `GET /api/v1/admin/ws` | 必须携带有效 `nanako_session` Cookie 且 `sub ∈ ADMIN_SUBS`;否则握手直接返回 HTTP `401` 或 `403`(`AC-1`、`AC-5`) | `Origin` 必须等于 `PUBLIC_URL` Origin,否则返回 `403` | 全部机器(含不公开机器),使用 `AdminMachine` 模型(含 `ipv4`、`ipv6`、`agent_version`、`is_public`)(`AC-21`、`AC-41`)。 |

### 保活、会话失效即断连与自动重连(`AC-5`、`AC-6`、`AC-7`)
- 两个端点均为**服务端单向推送流**(浏览器无需发业务消息,服务端忽略客户端发来的文本帧)。
- **管理端(`/api/v1/admin/ws`)会话生命周期强绑定**:
  - 服务端按 `session_token_hash`(及 `sub`、`expires_at`)登记每条活跃的管理端 WebSocket 连接。
  - 当管理员调用 `POST /api/v1/admin/session/logout` 退出登录时(`AC-6`),服务端在删除会话记录的同时,**在 < 1 秒内主动以 Close `4401 session_expired` 关闭该会话关联的全部 `/api/v1/admin/ws` 连接**,立即停止推送未公开机器与双栈 IP 数据。
  - 服务端在每 20 秒心跳周期(以及连接对应的 `expires_at` 到期定时器)复核会话在 `sessions` 表中仍存在、未过 7 天有效期(`AC-7`)且 `sub` 仍在 `ADMIN_SUBS` 白名单内(`AC-5`);任一条件不满足时立即以 Close `4401 session_expired` 断开连接。前端收到 `4401` 后不再盲目重连,而是跳转刷新登录态。
- 服务端每 20 秒发送 WebSocket `Ping` 控制帧;网络瞬断(非 `4401`)时客户端按 `1s → 2s → 5s` 退避自动重连,重连成功后立即收到一帧全量 `snapshot` 对齐最新状态。

---

## 2. 消息信封与事件类型

所有消息均为 UTF-8 JSON 文本帧:

```json
{
  "type": "事件类型",
  "ts": "2026-12-17T10:48:02Z",
  "data": {}
}
```

共 4 种事件类型:

### 2.1 `snapshot` — 建连首帧全量状态
连接升级成功后服务端在 1 秒内立即发送首帧 `snapshot`,包含按 `sort_order ASC, created_at ASC, id ASC` 排好序的机器列表:

- **公开端(`/api/v1/public/ws`)示例**:
  ```json
  {
    "type": "snapshot",
    "ts": "2026-12-17T10:48:00Z",
    "data": {
      "machines": [
        {
          "id": "0198c4a1-1111-7000-8000-000000000001",
          "name": "东京-01",
          "sort_order": 1,
          "online": true,
          "last_seen_at": "2026-12-17T10:48:00Z",
          "system_info": {
            "os_name": "Debian GNU/Linux 12 (bookworm)",
            "kernel_version": "6.1.0-28-amd64",
            "arch": "amd64",
            "cpu_model": "AMD EPYC 7763 64-Core Processor",
            "cpu_cores": 4,
            "virt_type": "kvm"
          },
          "latest_metrics": {
            "cpu_pct": 37.4,
            "load_1": 1.42,
            "load_5": 1.18,
            "load_15": 0.95,
            "mem_used_bytes": 2147483648,
            "mem_total_bytes": 4294967296,
            "swap_used_bytes": 0,
            "swap_total_bytes": 1073741824,
            "disk_used_bytes": 12884901888,
            "disk_total_bytes": 42949672960,
            "disks": [
              {
                "mountpoint": "/",
                "fs_type": "ext4",
                "used_bytes": 12884901888,
                "total_bytes": 42949672960
              }
            ],
            "disks_truncated": false,
            "disk_read_bps": 40960,
            "disk_write_bps": 163840,
            "net_rx_bps": 1250000,
            "net_tx_bps": 840000,
            "net_rx_total_bytes": 98765432100,
            "net_tx_total_bytes": 54321098700,
            "tcp_conns": 128,
            "udp_conns": 14,
            "process_count": 142,
            "uptime_seconds": 864210
          }
        }
      ]
    }
  }
  ```

- **管理端(`/api/v1/admin/ws`)差异**:`data.machines` 元素为 `openapi.yaml` 中的 `AdminMachine`(额外包含 `is_public`、`agent_version`、`ipv4`、`ipv6`、`upgrade_command`、`created_at`、`updated_at`)。

### 2.2 `realtime` — 在线机器 2 秒增量指标推送(`AC-23`)
面板每收到在线 Agent 的 `realtime` 帧(或每 2 秒合并推送一次当前在线机器增量),向客户端推送(公开端自动过滤 `is_public = false` 的机器):

```json
{
  "type": "realtime",
  "ts": "2026-12-17T10:48:02Z",
  "data": {
    "machine_id": "0198c4a1-1111-7000-8000-000000000001",
    "online": true,
    "last_seen_at": "2026-12-17T10:48:02Z",
    "latest_metrics": {
      "cpu_pct": 39.1,
      "load_1": 1.45,
      "load_5": 1.19,
      "load_15": 0.95,
      "mem_used_bytes": 2151677952,
      "mem_total_bytes": 4294967296,
      "swap_used_bytes": 0,
      "swap_total_bytes": 1073741824,
      "disk_used_bytes": 12884901888,
      "disk_total_bytes": 42949672960,
      "disks": [
        {
          "mountpoint": "/",
          "fs_type": "ext4",
          "used_bytes": 12884901888,
          "total_bytes": 42949672960
        }
      ],
      "disks_truncated": false,
      "disk_read_bps": 0,
      "disk_write_bps": 81920,
      "net_rx_bps": 980000,
      "net_tx_bps": 620000,
      "net_rx_total_bytes": 98767392100,
      "net_tx_total_bytes": 54322338700,
      "tcp_conns": 129,
      "udp_conns": 14,
      "process_count": 142,
      "uptime_seconds": 864212
    }
  }
}
```

### 2.3 `machine_upserted` — 机器上线/离线、新增、改名或排序变更(`AC-11`、`AC-20`、`AC-25`)
当机器满 30 秒离线、重连恢复在线、新建、改名、排序变更,或从不公开改为公开时立即推送完整单机对象(公开端为 `PublicMachineSummary`,管理端为 `AdminMachine`):

```json
{
  "type": "machine_upserted",
  "ts": "2026-12-17T10:48:32Z",
  "data": {
    "machine": {
      "id": "0198c4a1-1111-7000-8000-000000000001",
      "name": "东京-01",
      "sort_order": 1,
      "online": false,
      "last_seen_at": "2026-12-17T10:48:02Z",
      "system_info": {
        "os_name": "Debian GNU/Linux 12 (bookworm)",
        "kernel_version": "6.1.0-28-amd64",
        "arch": "amd64",
        "cpu_model": "AMD EPYC 7763 64-Core Processor",
        "cpu_cores": 4,
        "virt_type": "kvm"
      },
      "latest_metrics": null
    }
  }
}
```

### 2.4 `machine_removed` — 机器被删除或对公开端隐藏(`AC-14`、`AC-41`)
- 当机器被管理员删除时,公开端与管理端均收到 `machine_removed`。
- 当机器被管理员从 `is_public: true` 改为 `is_public: false` 时,**公开端收到 `machine_removed`**(立即从公开列表和详情页移除),管理端收到 `machine_upserted`(`is_public: false`)。

```json
{
  "type": "machine_removed",
  "ts": "2026-12-17T10:49:00Z",
  "data": {
    "machine_id": "0198c4a1-1111-7000-8000-000000000001"
  }
}
```

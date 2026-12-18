# Agent 与面板 WebSocket 通信协议

本文单独规定被监控机器上的 `nanako-agent` 与面板后端之间的通信协议(对应 `docs/PRD.md` "契约需要覆盖 → agent 与面板之间的通信协议",架构决策背景见 `docs/adr/0001-agent-panel-ws-and-backfill.md`)。

---

## 1. 连接、传输安全与鉴权

### 1.1 端点与传输要求(`AC-45`)
- **端点路径**:`GET /api/v1/agent/ws`
- **连接方向**:仅由 Agent 主动向面板发起出站连接;Agent 自身不监听任何入站端口。
- **TLS 强制规则**:
  - 生产环境只允许 `wss://`(由面板 `https://` 地址自动将 `https://` 映射为 `wss://`)。
  - 若配置的服务器地址为 `http://` / `ws://`,Agent 默认拒绝启动并报错退出;仅当配置文件/启动参数显式声明 `--insecure-http`(仅限本地测试)时才允许 `ws://`(`AC-45`)。

### 1.2 握手鉴权(`AC-12`、`AC-13`、`AC-15`、`AC-46`)
Agent 在 HTTP Upgrade 请求头携带:

```http
GET /api/v1/agent/ws HTTP/1.1
Host: monitor.example.com
Upgrade: websocket
Connection: Upgrade
Authorization: Bearer nm_8xK2pL9vQ4nR7tY1wA6sD3fG5hJ0cV8bN2mK4xQ7E9r
X-Agent-Protocol-Version: 1
User-Agent: nanako-agent/v0.1.0 (linux; amd64)
```

- 面板提取 `Bearer` 令牌,计算 `lower(hex(SHA-256(token)))` 并在 `machines` 表按 `WHERE key_hash = ? AND deleting = 0` 匹配(常量时间复核):
  - **key 缺失、格式错误、已重新生成作废或机器已删除**:面板在 HTTP 层直接返回 `401 Unauthorized`(JSON 错误体 `{"error":{"code":"INVALID_AGENT_KEY","message":"agent key 无效或已吊销"}}`),不升级 WebSocket,后台绝不自动创建新机器(`AC-15`),且面板日志不得记录明文 key(`AC-46`)。
  - **协议主版本不支持**:返回 `426 Upgrade Required`(`{"error":{"code":"UNSUPPORTED_PROTOCOL_VERSION","message":"不支持的 Agent 协议版本"}}`)。
  - **校验通过**:返回 `101 Switching Protocols` 升级为 WebSocket;若该 `machine_id` 已有未关闭的旧连接,面板先向旧连接发送 Close `4000 superseded` 并将其替换。

### 1.3 心跳、离线判定与即时吊销(`AC-13`、`AC-14`、`AC-25`)
- **保活机制**:Agent 每 2 秒发送一次 `realtime` 帧;面板每 10 秒发送一次 WebSocket 控制帧 `Ping`,Agent 必须在 5 秒内自动回 `Pong`。面板对连接维护 **15 秒读截止时间**(收到任何合法帧或 `Pong` 即续期 `last_seen_at`)。
- **重连退避**:连接失败或断开后,Agent 采用带 `±20%` 随机抖动的指数退避重连:`1s → 2s → 4s → 8s → 16s → 最大 30s`(若收到 HTTP `401`,退避下限提高至 `30s` 避免无效高频撞库)。
- **离线与恢复判定(`AC-13`、`AC-25`)**:
  - **普通断线 30 秒宽限期**:非吊销类连接断开后,面板保留该机器在线态直至 `now - last_seen_at >= 30s`,满 30 秒仍未重连则将机器标为 `online = false`、`latest_metrics = null`,并通过浏览器 WebSocket 广播 `online = false` 的 `machine_upserted` 事件及 `last_seen_at`。
  - **重新生成 key 立即标离线(不等待 30 秒)**:管理员重新生成 key 时,旧凭据已永久失效、旧 Agent 不可能自动恢复;面板在主动断开旧连接并丢弃其在途消息、取消未到期 30 秒离线定时器的同时,**立即将该机器标为 `online = false`、`latest_metrics = null`,并立即向浏览器 WebSocket 广播一次 `online = false` 的 `machine_upserted`**。
  - **新连接 `hello` 必推上线事件**:每当一条新通过握手鉴权的 Agent 连接发来首条合法 `hello` 时,面板立即更新静态信息与 `last_seen_at`、将机器置为 `online = true`,并**总是立即向浏览器 WebSocket 广播一次 `online = true` 的 `machine_upserted`**(即使距上次断开不足 30 秒也必定广播);Agent 发送首条 `hello` 后紧接着立即发送首帧 `realtime`(不等待首个 2 秒周期),确保重连后在 **< 2 秒内**(满足 `AC-25` 5 秒要求)恢复在线与实时数据。
- **主动吊销关闭码**:
  - `4000` (`superseded`):同一机器的新连接已接管。
  - `4001` (`key_revoked`):管理员重新生成了 key,面板在 **< 1 秒内**(满足 `AC-13` 1 分钟要求)主动断开旧连接,同时立即将机器置为 `online = false` 并向浏览器端推送 `machine_upserted`。
  - `4002` (`machine_deleted`):管理员删除了该机器(`AC-14`)。

---

## 2. 协议版本号与统一消息信封

所有业务帧均为 UTF-8 JSON 文本帧,顶层信封结构固定为:

```json
{
  "v": 1,
  "type": "消息类型字符串",
  "ts": 1797504480,
  "payload": {}
}
```

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `v` | `integer` | 是 | 协议主版本号,第一期固定为 `1`。新增可选字段保持 `v = 1` 向后兼容;不兼容破坏性变更才递增 `v`。 |
| `type` | `string` | 是 | 消息类型枚举(见第 3、4 节)。遇到未知 `type` 时接收方记录调试日志并忽略,不主动断连。 |
| `ts` | `integer` | 是 | 发送方当前 UTC Unix 秒。 |
| `payload` | `object` | 是 | 随 `type` 变化的消息体。 |

单帧最大允许大小:面板对入站帧设置 `ReadLimit = 1 MiB`,超出即关闭连接(`1009 Message Too Big`)。

---

## 3. Agent → 面板消息类型

### 3.1 `hello` — 连接初始化与机器静态信息(`AC-21`、`AC-22`)
WebSocket 建连后 Agent **第一条**必须发送 `hello`;运行期间若内核/IP 发生变化也可再次发送更新。

```json
{
  "v": 1,
  "type": "hello",
  "ts": 1797504480,
  "payload": {
    "agent_version": "v0.1.0",
    "ipv4": "203.0.113.10",
    "ipv6": "2001:db8::10",
    "system_info": {
      "os_name": "Debian GNU/Linux 12 (bookworm)",
      "kernel_version": "6.1.0-28-amd64",
      "arch": "amd64",
      "cpu_model": "AMD EPYC 7763 64-Core Processor",
      "cpu_cores": 4,
      "virt_type": "kvm"
    }
  }
}
```

- **双栈 IP 采集与按协议栈独立兜底(`AC-21`、`AC-40`)**:
  1. **Agent 侧上报**:Agent 扫描本机非虚拟网卡,仅提取**公网全局单播地址**(排除回环、链路本地、RFC 1918 私网 IPv4 `10.0.0.0/8`、`172.16.0.0/12`、`192.168.0.0/16`、CGNAT `100.64.0.0/10` 以及 IPv6 ULA `fc00::/7`);若某协议栈在网卡上无公网地址(例如 AWS / 阿里云 1:1 NAT 云主机网卡仅配私网 IPv4),该协议栈字段上报 `null`。
  2. **面板侧按协议栈分别兜底**:面板对 `ipv4` 和 `ipv6` **独立判断**(而非仅当两者同时为 `null` 时才兜底):若 `hello.payload.ipv4` 非空则取上报值,若为 `null` 且解析出的真实客户端连接 IP 为 IPv4,则以该连接 IPv4 填入 `machines.ipv4`;`ipv6` 同理独立处理。这样在网卡仅有私网 IPv4 + 公网 IPv6 的 1:1 NAT 双栈云主机上,若通过 IPv4 连入仍能正确补齐公网 `ipv4`。
  3. **反向代理来源 IP 可信解析(`TRUSTED_PROXIES`)**:仅当底层 TCP `RemoteAddr` 落在环境变量 `TRUSTED_PROXIES` 配置的可信代理网段内(默认覆盖本地与容器网络 `127.0.0.0/8,::1,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16`)时,面板才从右向左逆序遍历 `X-Forwarded-For` 取**第一个不属于 `TRUSTED_PROXIES` 的地址**(若无 `X-Forwarded-For` 则回退 `X-Real-IP` / `RemoteAddr`),防止客户端伪造最左侧转发头;若直连 `RemoteAddr` 不在可信代理网段内,一律忽略所有转发头直接使用 `RemoteAddr`。
  4. **隐私隔离**:`ipv4` 与 `ipv6` **仅在管理后台可见,绝不进入任何公开 API 或公开 WebSocket(`AC-40`)**。
- **严禁上报主机名 `hostname`**(`AC-40`)。
- **入站字符串双端清洗与截断(绝不因展示字段丢弃整帧)**:
  - **Agent 端与服务端使用同一套确定性清洗/截断规则**:先将非法 UTF-8 字节替换为 `U+FFFD` 并剔除所有 ASCII 控制字符(`0x00–0x1F`、`0x7F`)与 Unicode 双向/格式控制字符(BiDi override);对受字符白名单约束的字段(`agent_version` 仅保留 `[A-Za-z0-9._+-]`,`virt_type` 仅保留 `[A-Za-z0-9._-]`)剔除白名单外字符;清洗后若为空串则回退为 `"unknown"`;最后按 **UTF-8 字符(rune)边界**截断至长度上限:`agent_version` ≤ 64、`os_name` ≤ 128、`kernel_version` ≤ 128、`cpu_model` ≤ 128、`virt_type` ≤ 32。
  - Agent 在上报前先执行一次清洗截断;服务端收到 `hello` 时再做幂等兜底清洗截断并**照常接收该帧、回复 `welcome` 及下发目标**(若服务端发生了兜底截断/清洗,仅记限流调试日志,绝不丢弃 `hello` 帧)。

### 3.2 `realtime` — 2 秒实时指标快照(`AC-22`、`AC-23`、`AC-24`)
每 **2 秒**发送一次。面板仅在内存中更新最新快照并向已订阅的浏览器 WebSocket 推送,**不写入 SQLite,断线期间也不缓冲补传**。

```json
{
  "v": 1,
  "type": "realtime",
  "ts": 1797504482,
  "payload": {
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
```

#### 采集口径强制约定(`AC-22`、`AC-24`)
- **CPU 总使用率 `cpu_pct`**:由相邻两次读取 `/proc/stat` 首行 `cpu` 时间片差值计算:`(delta_total - delta_idle - delta_iowait) / delta_total * 100`,范围 `[0, 100]`。
- **内存 `mem_used_bytes`**:读取 `/proc/meminfo`,严格按 `(MemTotal - MemAvailable) * 1024` 计算(与 `AC-24` 口径一致)。
- **Swap**:`SwapTotal * 1024` 与 `(SwapTotal - SwapFree) * 1024`。
- **磁盘挂载点 `disks` 与汇总 `disk_used_bytes` / `disk_total_bytes`**:
  - 读取 `/proc/mounts`,排除虚拟与只读镜像文件系统:`tmpfs`、`devtmpfs`、`overlay`、`squashfs`、`proc`、`sysfs`、`cgroup`、`cgroup2`、`devpts`、`nsfs`、`autofs`、`efivarfs`、`tracefs`、`securityfs`、`pstore`、`bpf`、`ramfs`、`iso9660`、`udf`、`fuse.portal`。
  - 对每个真实挂载点调用 `statfs`:`total_bytes = f_blocks * f_frsize`,`used_bytes = (f_blocks - f_bfree) * f_frsize`(与 GNU `df -B1` 的 `Size` 和 `Used` 列口径一致,误差 < 1%,满足 `AC-24`)。
  - 按底层块设备号 `st_dev` 去重后对**全部真实块设备**求和得到顶层 `disk_used_bytes` 与 `disk_total_bytes`(该汇总必须在 `disks` 列表截断至 64 项**之前**完成,确保即使挂载点超过 64 个,整机总容量与已用量仍与 `df -B1` 一致,`AC-24`)。
  - **挂载点清洗与超 64 项确定性截断(绝不丢弃 `realtime` 帧)**:
    1. **字段清洗截断(Agent 与服务端同规)**:`mountpoint` 剔除控制字符与 Unicode BiDi 字符、确保以 `/` 开头(为空或不以 `/` 开头时补 `/` 或回退为 `"/unknown"`),按 UTF-8 字符边界截断至 256 字符;`fs_type` 仅保留 `[A-Za-z0-9._-]`(为空回退 `"unknown"`),截断至 32 字符。
    2. **超过 64 个挂载点时的确定性取舍规则**:当真实挂载点数量 `> 64`(如多 dataset 的 ZFS / Proxmox 宿主机)时,按固定优先级排序——**根挂载点 `"/"` 始终排第 1(若存在),其余按 `total_bytes DESC` → `used_bytes DESC` → `mountpoint ASC`(字典序)稳定排序,保留前 64 项**,并将布尔字段 `disks_truncated` 设为 `true`(未超限时为 `false`)。服务端入站时执行相同兜底排序截断,并置 `disks_truncated = payload.disks_truncated || (原始项数 > 64)`,照常接收并广播该帧。
- **磁盘读写速率 `disk_read_bps` / `disk_write_bps`**:单位固定为**字节/秒(bytes/s,非 bit/s)**。读取 `/proc/diskstats`(Linux 内核扇区大小固定为 `512` 字节),仅汇总 `/sys/block/` 下的顶层块设备(天然排除子分区以避免与整盘重复计数;排除 `loop*`、`ram*`、`zram*`、`sr*`、`fd*`,以及 `/sys/block/<dev>/slaves` 非空的上层映射设备 `dm-*`/`md*` 以避免与底层物理盘重复计数),按相邻采样窗口读/写完成扇区增量 `× 512 / Δt` 求和并四舍五入为非负整数。
- **网络速率 `net_rx_bps` / `net_tx_bps` 与累计流量 `net_rx_total_bytes` / `net_tx_total_bytes`**:读取 `/proc/net/dev`,**严格排除** `lo`、`docker*`、`veth*`、`br-*`、`virbr*` 网卡(`AC-24`),其余网卡求和计算开机累计字节数(bytes)与相邻采样窗口字节差速率(单位固定为**字节/秒,bytes/s,非 bit/s**,四舍五入为非负整数)。

### 3.3 `metrics_batch` — 30 秒时序指标点上报与补传(`AC-26`、`AC-27`)
Agent 在每个 `bucket_ts % 30 == 0` 的对齐窗口结束时生成一条 30 秒聚合样本(取该 30 秒内 2 秒采样的均值),放入环形缓冲区并发送 `metrics_batch`:

```json
{
  "v": 1,
  "type": "metrics_batch",
  "ts": 1797504510,
  "payload": {
    "batch_id": "m-1797504510-001",
    "points": [
      {
        "bucket_ts": 1797504480,
        "cpu_pct": 36.8,
        "load_1": 1.40,
        "load_5": 1.17,
        "load_15": 0.95,
        "mem_used_bytes": 2147483648,
        "mem_total_bytes": 4294967296,
        "swap_used_bytes": 0,
        "swap_total_bytes": 1073741824,
        "disk_used_bytes": 12884901888,
        "disk_total_bytes": 42949672960,
        "disk_read_bps": 38912,
        "disk_write_bps": 152000,
        "net_rx_bps": 1180000,
        "net_tx_bps": 810000,
        "tcp_conns": 126,
        "udp_conns": 14,
        "process_count": 142
      }
    ]
  }
}
```

- 在线常态下 `points` 每次含 1 条;断线重连补传时按 `bucket_ts` 升序打包,单批最多 **120 条**(即 60 分钟数据一次即可传完)。
- `bucket_ts` 必须满足 `bucket_ts % 30 == 0`;`disk_read_bps`、`disk_write_bps`、`net_rx_bps`、`net_tx_bps` 的单位均为**字节/秒(bytes/s,非 bit/s)**。

### 3.4 `ping_batch` — 每分钟 Ping 探测结果上报与补传(`AC-34`、`AC-35`、`AC-36`、`AC-26`)
Agent 对生效目标列表中每个目标每秒独立发起 1 次探测(单次超时 **1000 ms**;TCP 目标测量 `TCP 建连成功` 耗时并立即关闭连接,连接拒绝/超时/DNS 失败均记入 `loss_count`)。每到 `bucket_ts % 60 == 0` 汇总上一分钟结果发送 `ping_batch`:

```json
{
  "v": 1,
  "type": "ping_batch",
  "ts": 1797504540,
  "payload": {
    "batch_id": "p-1797504540-001",
    "records": [
      {
        "target_id": "0198c4a1-0000-7000-8000-000000000001",
        "bucket_ts": 1797504480,
        "sent_count": 60,
        "loss_count": 2,
        "loss_rate": 3.33,
        "min_rtt_ms": 28.14,
        "avg_rtt_ms": 31.62,
        "max_rtt_ms": 47.90,
        "jitter_ms": 2.45
      },
      {
        "target_id": "0198c4a1-0000-7000-8000-000000000002",
        "bucket_ts": 1797504480,
        "sent_count": 60,
        "loss_count": 60,
        "loss_rate": 100.0,
        "min_rtt_ms": null,
        "avg_rtt_ms": null,
        "max_rtt_ms": null,
        "jitter_ms": null
      }
    ]
  }
}
```

- **抖动 `jitter_ms` 计算口径**:该分钟所有成功探测样本中相邻两次成功 RTT 差值绝对值的算术平均 `mean(|rtt[i] - rtt[i-1]|)`(仅 1 个成功包时为 `0.0`)。
- **100% 丢包强制规则(`AC-36`)**:当某目标整分钟全部超时或不可达(`loss_count == sent_count`)时,**必须照常上报该条记录**,`loss_rate = 100.0`,四个延迟字段 `min_rtt_ms`、`avg_rtt_ms`、`max_rtt_ms`、`jitter_ms` 均设为 `null`,绝不允许省略不上报。
- 单批最多 **300 条**记录。

---

## 4. 面板 → Agent 消息类型(`AC-33`、`AC-44`)

**安全铁律(`AC-44`)**:面板下发给 Agent 的协议中**只存在以下三类消息**,没有任何命令字符串、脚本参数、文件路径或终端通道。

### 4.1 `welcome` — 握手确认
面板收到合法 `hello` 后立即回复 `welcome`:

```json
{
  "v": 1,
  "type": "welcome",
  "ts": 1797504480,
  "payload": {
    "machine_id": "0198c4a1-1111-7000-8000-000000000001",
    "server_time": 1797504480,
    "realtime_interval_sec": 2,
    "metrics_interval_sec": 30,
    "ping_interval_sec": 60
  }
}
```

- **单向只读约定(`AC-44`)**:`realtime_interval_sec`、`metrics_interval_sec`、`ping_interval_sec` 仅为服务端声明的协议预期常量(供日志自检或版本诊断),**Agent 固定按自身编译内置周期(2s / 30s / 60s)运行,绝不根据 `welcome` 返回的数值动态改变采集或探测频率**,防止该字段演变为远程改写 Agent 行为的配置入口。

### 4.2 `targets_sync` — 下发当前机器生效的 Ping 目标列表(`AC-32`、`AC-33`、`AC-44`)
触发时机:
1. Agent 完成 `hello` 握手后立即下发一次全量生效列表;
2. 管理员新建、修改、停用、启用或删除任何 Ping 目标后,面板在 **< 2 秒内**(远快于 `AC-33` 的 2 分钟要求)向受影响的在线 Agent 推送最新全量列表。

```json
{
  "v": 1,
  "type": "targets_sync",
  "ts": 1797504480,
  "payload": {
    "revision": 12,
    "targets": [
      {
        "target_id": "0198c4a1-0000-7000-8000-000000000001",
        "type": "icmp",
        "address": "106.37.71.253",
        "port": null
      },
      {
        "target_id": "0198c4a1-0000-7000-8000-000000000010",
        "type": "tcp",
        "address": "202.96.209.133",
        "port": 53
      }
    ]
  }
}
```

- `targets` 仅包含当前对该机器**启用(`enabled = true`)且在应用范围内(`scope = 'all'` 或显式勾选该机器)**的目标;每个元素严格只含 `target_id`、`type`、`address`、`port` 四个字段(`AC-44`)。
- Agent 收到后对比本地运行中的探测协程集合:新增目标立即启动探测,配置变更的目标重建探测协程,不在列表中的目标立即停止探测并丢弃当前未满一分钟的半成品计数。
- 断线期间 Agent 继续按最后一次收到的 `targets` 列表在本地探测并将每分钟结果写入环形缓冲区,保证面板短暂重启期间 Ping 图表同样不缺口(`AC-26`)。

### 4.3 `ack` — 历史批次落库确认
面板将 `metrics_batch` 或 `ping_batch` 事务提交到 SQLite 后返回 `ack`:

```json
{
  "v": 1,
  "type": "ack",
  "ts": 1797504510,
  "payload": {
    "batch_id": "m-1797504510-001",
    "accepted_count": 1
  }
}
```

---

## 5. 断线补传与幂等去重流程(`AC-26`)

```text
Agent                                              面板 (SQLite)
  |--- (面板重启 / 断网 <= 30 分钟) ------------------>  (连接中断)
  | 本地继续每 30s 产出 metrics 点、每 60s 产出 ping 点   
  | 存入内存环形缓冲区(上限:120 条 metrics + 60m*N 条 ping)
  |                                                    
  |=== WSS 重连成功:hello -> welcome + targets_sync ===|
  |                                                    |
  |--- metrics_batch (batch_id=m-1, 升序最多 120 条) -->| BEGIN IMMEDIATE;
  |                                                    | INSERT INTO metrics_30s ...
  |                                                    |   ON CONFLICT(machine_id, bucket_ts) DO NOTHING;
  |<-- ack (batch_id=m-1) -----------------------------| COMMIT; + 触发 5m/1h 桶重算
  | 从环形缓冲区移除 m-1 对应记录                         |
  |                                                    |
  |--- ping_batch (batch_id=p-1, 升序最多 300 条) ----->| INSERT INTO ping_1m ...
  |                                                    |   ON CONFLICT(machine_id, target_id, bucket_ts) DO NOTHING;
  |<-- ack (batch_id=p-1) -----------------------------| COMMIT; + 触发 5m/1h 桶重算
```

- **不丢不重保证**:
  1. 若 `metrics_batch` 已写入 SQLite 但 `ack` 在返回途中再次断网,下次重连后 Agent 会重发同一批 `bucket_ts`;面板通过自然复合主键 `ON CONFLICT DO NOTHING` 自动幂等忽略重复点并返回 `ack`。
  2. 若 `ping_batch` 中包含断网期间已被管理员删除(不存在于 `ping_targets` 或 `deleting = 1`)的 `target_id`,面板在插入前过滤掉这些记录,其余合法记录正常入库并返回 `ack`,避免外键错误卡死补传队列。
  3. 面板拒绝 `bucket_ts > server_now + 120`(时钟严重超前)或 `bucket_ts < server_now - 604800`(早于 7 天保留期)的无效点并在 `ack` 中跳过,不阻塞后续正常点。

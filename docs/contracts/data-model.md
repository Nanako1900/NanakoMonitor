# 数据模型、降采样清理、预置目标与运维数据契约

本文覆盖 `docs/PRD.md` 中数据表结构、key 哈希存储、三级降采样与自动清理、预置三网 Ping 目标、`/data` 目录与每日备份恢复、模拟数据生成命令,以及数据增长与故障边界。设计决策背景见 `docs/adr/0002-sqlite-timeseries-schema-and-rollup.md`。

---

## 1. `/data` 目录布局与连接约定

容器内所有持久化状态统一存放在挂载卷 `/data` 下(`AC-47`、`AC-48`、`AC-49`):

```text
/data/
├── monitor.db               # SQLite 主库文件
├── monitor.db-wal           # WAL 日志(运行期自动维护)
├── monitor.db-shm           # WAL 共享内存索引
└── backups/                 # 每日自动快照目录(保留最近 7 份)
    └── monitor-20261217-030000.db
```

### SQLite 连接参数
驱动固定使用纯 Go 实现 `modernc.org/sqlite`(无需 CGO):

- **写连接池**:`MaxOpenConns = 1`(串行执行写事务,从根源避免并发写返回 `SQLITE_BUSY`)。
- **读连接池**:`MaxOpenConns = max(4, NumCPU)`(并发支撑公开页与后台图表查询)。
- **每个连接初始化 PRAGMA**:
  ```sql
  PRAGMA journal_mode = WAL;
  PRAGMA synchronous = NORMAL;
  PRAGMA foreign_keys = ON;
  PRAGMA busy_timeout = 5000;
  PRAGMA temp_store = MEMORY;
  ```

---

## 2. 数据库表结构(DDL)

说明:
- 所有时间戳均为 **UTC Unix 秒**(`INTEGER NOT NULL`),API 层对机器/会话元数据时统一格式化为 RFC 3339 UTC 字符串(如 `2026-12-17T10:30:00Z`),时序数组直接传输整数秒以供前端 `uPlot` 直接消费并按浏览器本地时区渲染。
- 主键 ID(`machines.id`、`ping_targets.id`)使用服务端生成的 UUID v7 或小写 UUID v4 字符串(36 字符)。
- 指标表中所有 `*_bytes` 列单位均为字节(bytes),所有 `*_bps` 速率列(`disk_read_bps`、`disk_write_bps`、`net_rx_bps`、`net_tx_bps`、`net_rx_max_bps`、`net_tx_max_bps`)单位均为**字节/秒(bytes/s,非 bit/s)**。
- 迁移至 PostgreSQL 时,仅需移除 `WITHOUT ROWID` 子句并将 `INTEGER` 时间戳/字节数列映射为 `BIGINT`。

```sql
-- 1. 增量结构迁移记录表(只增不改,启动时按 version 顺序在事务内执行)
CREATE TABLE IF NOT EXISTS schema_migrations (
    version     INTEGER PRIMARY KEY,
    applied_at  INTEGER NOT NULL
);

-- 2. 系统状态键值表(记录首次预置标记 presets_seeded,以及降采样持久化进度水位 rollup_5m_last_bucket_ts / rollup_1h_last_bucket_ts)
CREATE TABLE IF NOT EXISTS system_meta (
    key         TEXT PRIMARY KEY,
    value       TEXT NOT NULL,
    updated_at  INTEGER NOT NULL
);

-- 3. 被监控机器表(AC-10..AC-22, AC-40, AC-41)
-- 注意:
-- (1) 绝不存储明文 key 或可逆密文;key_hash 为 hex(SHA-256(raw_agent_key))(64 位小写十六进制)
-- (2) is_public 默认值为 1(默认公开):依据 AC-11"新建机器并执行安装命令后,2 分钟内后台和公开页面都显示这台机器在线并有指标",默认公开使标准添加流程无需额外手动开启步骤;管理员可在新建或编辑时随时设为不公开
-- (3) deleting = 1 表示机器处于异步分批清理历史数据阶段:所有列表/详情查询与 Agent 鉴权均过滤 WHERE deleting = 0
CREATE TABLE IF NOT EXISTS machines (
    id              TEXT PRIMARY KEY,
    name            TEXT NOT NULL CHECK (length(trim(name)) BETWEEN 1 AND 50),
    key_hash        TEXT NOT NULL UNIQUE CHECK (length(key_hash) = 64),
    is_public       INTEGER NOT NULL DEFAULT 1 CHECK (is_public IN (0, 1)),
    deleting        INTEGER NOT NULL DEFAULT 0 CHECK (deleting IN (0, 1)),
    sort_order      INTEGER NOT NULL DEFAULT 0,
    agent_version   TEXT,
    ipv4            TEXT,
    ipv6            TEXT,
    os_name         TEXT,
    kernel_version  TEXT,
    arch            TEXT,
    cpu_model       TEXT,
    cpu_cores       INTEGER,
    virt_type       TEXT,
    disks_snapshot  TEXT,                -- 最近一次挂载点 JSON 数组快照(不含敏感路径外信息)
    last_seen_at    INTEGER,             -- 最后收到 Agent 有效消息的 Unix 秒;从未连接为 NULL
    key_rotated_at  INTEGER NOT NULL,
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_machines_public_sort
    ON machines (deleting, is_public, sort_order ASC, created_at ASC, id ASC);

-- 4. 管理后台会话表(AC-2, AC-5, AC-6, AC-7, AC-46)
-- 注意:绝不存储 Nanako 的 access_token / refresh_token;token_hash 为 hex(SHA-256(cookie_token))
CREATE TABLE IF NOT EXISTS sessions (
    token_hash  TEXT PRIMARY KEY CHECK (length(token_hash) = 64),
    sub         TEXT NOT NULL,           -- Nanako userinfo.sub,按不透明字符串处理(兼容 UUID 与老账号数字)
    name        TEXT NOT NULL,
    picture     TEXT NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL,
    expires_at  INTEGER NOT NULL         -- created_at + 604800(7 天)
);

CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions (expires_at);

-- 5. Ping 探测目标表(AC-30..AC-33, AC-38)
CREATE TABLE IF NOT EXISTS ping_targets (
    id          TEXT PRIMARY KEY,
    name        TEXT NOT NULL CHECK (length(trim(name)) BETWEEN 1 AND 50),
    type        TEXT NOT NULL CHECK (type IN ('icmp', 'tcp')),
    address     TEXT NOT NULL CHECK (length(trim(address)) BETWEEN 1 AND 253),
    port        INTEGER CHECK (
                    (type = 'icmp' AND port IS NULL) OR
                    (type = 'tcp' AND port BETWEEN 1 AND 65535)
                ),
    enabled     INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    deleting    INTEGER NOT NULL DEFAULT 0 CHECK (deleting IN (0, 1)),
    scope       TEXT NOT NULL CHECK (scope IN ('all', 'selected')),
    sort_order  INTEGER NOT NULL DEFAULT 0,
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_ping_targets_sort
    ON ping_targets (deleting, sort_order ASC, created_at ASC, id ASC);

-- 6. Ping 目标与指定机器关联表(仅当 scope = 'selected' 时写入;AC-32)
CREATE TABLE IF NOT EXISTS ping_target_machines (
    target_id   TEXT NOT NULL REFERENCES ping_targets(id) ON DELETE CASCADE,
    machine_id  TEXT NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
    PRIMARY KEY (target_id, machine_id)
) WITHOUT ROWID;

CREATE INDEX IF NOT EXISTS idx_ping_target_machines_machine
    ON ping_target_machines (machine_id);

-- 7. 机器指标 — 30 秒原始点(保留 7 天;bucket_ts % 30 = 0;AC-22, AC-26, AC-27)
CREATE TABLE IF NOT EXISTS metrics_30s (
    machine_id        TEXT NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
    bucket_ts         INTEGER NOT NULL,
    cpu_pct           REAL NOT NULL,
    load_1            REAL NOT NULL,
    load_5            REAL NOT NULL,
    load_15           REAL NOT NULL,
    mem_used_bytes    INTEGER NOT NULL,
    mem_total_bytes   INTEGER NOT NULL,
    swap_used_bytes   INTEGER NOT NULL,
    swap_total_bytes  INTEGER NOT NULL,
    disk_used_bytes   INTEGER NOT NULL,
    disk_total_bytes  INTEGER NOT NULL,
    disk_read_bps     INTEGER NOT NULL,
    disk_write_bps    INTEGER NOT NULL,
    net_rx_bps        INTEGER NOT NULL,
    net_tx_bps        INTEGER NOT NULL,
    tcp_conns         INTEGER NOT NULL,
    udp_conns         INTEGER NOT NULL,
    process_count     INTEGER NOT NULL,
    PRIMARY KEY (machine_id, bucket_ts)
) WITHOUT ROWID;

-- 8. 机器指标 — 5 分钟聚合点(保留 90 天;bucket_ts % 300 = 0;AC-27)
CREATE TABLE IF NOT EXISTS metrics_5m (
    machine_id        TEXT NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
    bucket_ts         INTEGER NOT NULL,
    sample_count      INTEGER NOT NULL,
    cpu_pct           REAL NOT NULL,     -- 桶内平均值
    cpu_max_pct       REAL NOT NULL,     -- 桶内峰值
    load_1            REAL NOT NULL,
    load_5            REAL NOT NULL,
    load_15           REAL NOT NULL,
    mem_used_bytes    INTEGER NOT NULL,
    mem_total_bytes   INTEGER NOT NULL,  -- 桶内 MAX(mem_total_bytes)
    swap_used_bytes   INTEGER NOT NULL,
    swap_total_bytes  INTEGER NOT NULL,
    disk_used_bytes   INTEGER NOT NULL,
    disk_total_bytes  INTEGER NOT NULL,
    disk_read_bps     INTEGER NOT NULL,
    disk_write_bps    INTEGER NOT NULL,
    net_rx_bps        INTEGER NOT NULL,
    net_rx_max_bps    INTEGER NOT NULL,
    net_tx_bps        INTEGER NOT NULL,
    net_tx_max_bps    INTEGER NOT NULL,
    tcp_conns         INTEGER NOT NULL,
    udp_conns         INTEGER NOT NULL,
    process_count     INTEGER NOT NULL,
    PRIMARY KEY (machine_id, bucket_ts)
) WITHOUT ROWID;

-- 9. 机器指标 — 1 小时聚合点(保留 2 年 = 730 天;bucket_ts % 3600 = 0;AC-27)
CREATE TABLE IF NOT EXISTS metrics_1h (
    machine_id        TEXT NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
    bucket_ts         INTEGER NOT NULL,
    sample_count      INTEGER NOT NULL,
    cpu_pct           REAL NOT NULL,
    cpu_max_pct       REAL NOT NULL,
    load_1            REAL NOT NULL,
    load_5            REAL NOT NULL,
    load_15           REAL NOT NULL,
    mem_used_bytes    INTEGER NOT NULL,
    mem_total_bytes   INTEGER NOT NULL,
    swap_used_bytes   INTEGER NOT NULL,
    swap_total_bytes  INTEGER NOT NULL,
    disk_used_bytes   INTEGER NOT NULL,
    disk_total_bytes  INTEGER NOT NULL,
    disk_read_bps     INTEGER NOT NULL,
    disk_write_bps    INTEGER NOT NULL,
    net_rx_bps        INTEGER NOT NULL,
    net_rx_max_bps    INTEGER NOT NULL,
    net_tx_bps        INTEGER NOT NULL,
    net_tx_max_bps    INTEGER NOT NULL,
    tcp_conns         INTEGER NOT NULL,
    udp_conns         INTEGER NOT NULL,
    process_count     INTEGER NOT NULL,
    PRIMARY KEY (machine_id, bucket_ts)
) WITHOUT ROWID;

-- 10. Ping 结果 — 1 分钟原始汇总点(保留 7 天;bucket_ts % 60 = 0;AC-34, AC-36)
-- 注意:当 100% 丢包(loss_count = sent_count)时,记录必须写入,loss_rate = 100.0,四个 *_ms 列为 NULL(AC-36)
CREATE TABLE IF NOT EXISTS ping_1m (
    machine_id   TEXT NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
    target_id    TEXT NOT NULL REFERENCES ping_targets(id) ON DELETE CASCADE,
    bucket_ts    INTEGER NOT NULL,
    sent_count   INTEGER NOT NULL CHECK (sent_count > 0),
    loss_count   INTEGER NOT NULL CHECK (loss_count BETWEEN 0 AND sent_count),
    loss_rate    REAL NOT NULL CHECK (loss_rate BETWEEN 0.0 AND 100.0),
    min_rtt_ms   REAL,
    avg_rtt_ms   REAL,
    max_rtt_ms   REAL,
    jitter_ms    REAL,
    PRIMARY KEY (machine_id, target_id, bucket_ts)
) WITHOUT ROWID;

-- 11. Ping 结果 — 5 分钟聚合点(保留 90 天;bucket_ts % 300 = 0;AC-27, AC-37)
CREATE TABLE IF NOT EXISTS ping_5m (
    machine_id   TEXT NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
    target_id    TEXT NOT NULL REFERENCES ping_targets(id) ON DELETE CASCADE,
    bucket_ts    INTEGER NOT NULL,
    sent_count   INTEGER NOT NULL,
    loss_count   INTEGER NOT NULL,
    loss_rate    REAL NOT NULL,
    min_rtt_ms   REAL,
    avg_rtt_ms   REAL,
    max_rtt_ms   REAL,
    jitter_ms    REAL,
    PRIMARY KEY (machine_id, target_id, bucket_ts)
) WITHOUT ROWID;

-- 12. Ping 结果 — 1 小时聚合点(保留 2 年 = 730 天;bucket_ts % 3600 = 0;AC-27, AC-37)
CREATE TABLE IF NOT EXISTS ping_1h (
    machine_id   TEXT NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
    target_id    TEXT NOT NULL REFERENCES ping_targets(id) ON DELETE CASCADE,
    bucket_ts    INTEGER NOT NULL,
    sent_count   INTEGER NOT NULL,
    loss_count   INTEGER NOT NULL,
    loss_rate    REAL NOT NULL,
    min_rtt_ms   REAL,
    avg_rtt_ms   REAL,
    max_rtt_ms   REAL,
    jitter_ms    REAL,
    PRIMARY KEY (machine_id, target_id, bucket_ts)
) WITHOUT ROWID;
```

### Agent Key 生成与存储规范(`AC-12`、`AC-46`)
- 生成格式:`nm_` + 32 字节 `crypto/rand` 随机数的无填充 base64url 编码(总长 46 字符,256 bit 熵)。
- 数据库存储:`machines.key_hash = lower(hex(sha256(raw_key)))`。
- 校验方式:面板从 `Authorization: Bearer <raw_key>` 提取明文后计算 SHA-256 哈希查询 `machines`,并使用 `crypto/subtle.ConstantTimeCompare` 复核;任何日志中禁止打印 `raw_key`。

---

## 3. 降采样(Rollup)、查询映射与自动清理

### 3.1 时间范围与精度自动路由(`AC-27`、`AC-29`、`AC-37`)

| 查询参数 `range` | 时间跨度 | 指标数据源表 | 指标步长 | 单指标最多点数 | Ping 数据源表 | Ping 步长 | 单目标最多点数 |
|---|---|---|---|---|---|---|---|
| `1h` | 3,600 秒 | `metrics_30s` | 30 秒 | 120 | `ping_1m` | 60 秒 | 60 |
| `6h` | 21,600 秒 | `metrics_30s` | 30 秒 | 720 | `ping_1m` | 60 秒 | 360 |
| `24h` | 86,400 秒 | `metrics_30s` | 30 秒 | 2,880 | `ping_1m` | 60 秒 | 1,440 |
| `7d` | 604,800 秒 | `metrics_5m` | 300 秒 | 2,016 | `ping_5m` | 300 秒 | 2,016 |
| `30d` | 2,592,000 秒 | `metrics_5m` | 300 秒 | 8,640 | `ping_5m` | 300 秒 | 8,640 |
| `1y` | 31,536,000 秒 | `metrics_1h` | 3,600 秒 | 8,760 | `ping_1h` | 3,600 秒 | 8,760 |

### 3.2 降采样聚合算法

1. **桶对齐规则**:
   - 5 分钟桶:`bucket_5m = (bucket_ts / 300) * 300`
   - 1 小时桶:`bucket_1h = (bucket_ts / 3600) * 3600`(`metrics_1h` 与 `ping_1h` 由对应的 `5m` 表聚合生成,保证即使原始 7 天数据已过期也能重算 90 天内的 1 小时桶)。
2. **指标聚合规则(`metrics_30s -> metrics_5m -> metrics_1h`)**:
   - 均值列(`AVG`,字节与连接数四舍五入为整数):`cpu_pct`、`load_1`、`load_5`、`load_15`、`mem_used_bytes`、`swap_used_bytes`、`disk_used_bytes`、`disk_read_bps`、`disk_write_bps`、`net_rx_bps`、`net_tx_bps`、`tcp_conns`、`udp_conns`、`process_count`(从 `5m` 聚合到 `1h` 时按 `sample_count` 加权平均)。
   - 峰值/容量列(`MAX`):`cpu_max_pct`、`net_rx_max_bps`、`net_tx_max_bps`、`mem_total_bytes`、`swap_total_bytes`、`disk_total_bytes`。
3. **Ping 聚合规则(`ping_1m -> ping_5m -> ping_1h`)**:
   - `sent_count = SUM(sent_count)`
   - `loss_count = SUM(loss_count)`
   - `loss_rate = ROUND(SUM(loss_count) * 100.0 / SUM(sent_count), 2)`
   - 记桶内成功收到响应的包数 `recv_i = sent_count_i - loss_count_i`:
     - 若桶内 `SUM(recv_i) == 0`(全时段 100% 丢包,`AC-36`):`min_rtt_ms`、`avg_rtt_ms`、`max_rtt_ms`、`jitter_ms` 均为 `NULL`。
     - 若 `SUM(recv_i) > 0`:
       - `min_rtt_ms = MIN(min_rtt_ms)`
       - `max_rtt_ms = MAX(max_rtt_ms)`
       - `avg_rtt_ms = SUM(avg_rtt_ms * recv_i) / SUM(recv_i)`
       - `jitter_ms = SUM(jitter_ms * recv_i) / SUM(recv_i)`
4. **持久化进度水位、启动补算与断线补传联动(`AC-26`)**:
   - **持久化进度水位**:`system_meta` 表维护两个十进制 Unix 秒水位键:
     - `rollup_5m_last_bucket_ts`:最近一次已完成聚合的 `5m` 桶起始时间戳。
     - `rollup_1h_last_bucket_ts`:最近一次已完成聚合的 `1h` 桶起始时间戳。
   - **启动自动追平**:面板每次启动(含 Coolify 重新部署耗时数十分钟后恢复)时读取上述水位(首次建库尚无水位时,取原始表 `MIN(bucket_ts)` 对齐桶或当前已闭合前一桶作为起点),按桶顺序逐批追平 `(last_bucket_ts + step) .. 当前最新已闭合桶`,并在每个桶聚合事务内同步推进 `system_meta` 水位,确保重启窗口内的 `5m`/`1h` 桶绝不漏算。
   - **常态调度**:定时任务每 5 分钟(偏移 +15 秒)从 `rollup_5m_last_bucket_ts` 推进至最新已闭合 `5m` 桶;每整点(+30 秒)从 `rollup_1h_last_bucket_ts` 推进至最新已闭合 `1h` 桶。
   - **断线补传重算**:收到 Agent 补传批次(设批次最小、最大时间戳分别为 `min_ts`、`max_ts`)时,先对齐到对应桶起点再与水位比较:
     - `5m` 桶:记 `min_bucket_5m = floor(min_ts / 300) * 300`、`max_bucket_5m = floor(max_ts / 300) * 300`;当 `min_bucket_5m <= rollup_5m_last_bucket_ts` 时,将该机器 `[min_bucket_5m, min(max_bucket_5m, rollup_5m_last_bucket_ts)]` 范围内的全部 `5m` 桶加入去重重算队列。
     - `1h` 桶:记 `min_bucket_1h = floor(min_ts / 3600) * 3600`、`max_bucket_1h = floor(max_ts / 3600) * 3600`;当 `min_bucket_1h <= rollup_1h_last_bucket_ts` 时,在受影响的 `5m` 桶更新后一并重算 `[min_bucket_1h, min(max_bucket_1h, rollup_1h_last_bucket_ts)]` 范围内的全部 `1h` 桶(均在 10 秒内以 `INSERT ... ON CONFLICT DO UPDATE` 幂等完成)。

### 3.3 保留期与自动清理(`AC-28`、`AC-14`、`AC-38`)

| 表名 | 保留期 | 清理条件 |
|---|---|---|
| `metrics_30s`、`ping_1m` | 7 天(604,800 秒) | `bucket_ts < now - 604800` |
| `metrics_5m`、`ping_5m` | 90 天(7,776,000 秒) | `bucket_ts < now - 7776000` |
| `metrics_1h`、`ping_1h` | 2 年 / 730 天(63,072,000 秒) | `bucket_ts < now - 63072000` |
| `sessions` | 会话到期即失效 | `expires_at < now` |

- **执行频率**:面板启动后延迟 1 分钟执行首次清理,此后每 1 小时执行一次;内部保留可由测试直接调用的 `RunRetentionCleanup(ctx, now)` 方法以供 `AC-28` 自动化验收。
- **走主键前缀的高效清理(零二级索引开销)**:
  - 对 `metrics_*`:遍历所有 `machine_id`,执行 `DELETE FROM metrics_30s WHERE machine_id = ? AND bucket_ts < ?`(直接命中复合主键前缀,无需全表扫描)。
  - 对 `ping_*`:遍历 `(machine_id, target_id)` 组合,执行 `DELETE FROM ping_1m WHERE machine_id = ? AND target_id = ? AND bucket_ts < ?`。
  - **删除机器(`AC-14`)与删除目标(`AC-38`)的无竞态三步流程**(与 `openapi.yaml` 完全一致):
    1. **第一步(毫秒级墓碑与凭据立即作废)**:在单个写事务内将目标行标记为 `deleting = 1`——对机器同时将 `key_hash` 覆盖为新生成的未下发随机 64 位十六进制值(使旧 key 在毫秒级永久失效,彻底杜绝清理期间 Agent 退避重连竞态,`AC-14`、`AC-15`),对目标同时将 `enabled = 0`(若受影响行数为 0 则返回 `404`);所有公开/管理查询与 Agent 握手均过滤 `WHERE deleting = 0`,因此资源在第一步提交瞬间即从界面消失。
    2. **第二步(即时断连与状态同步)**:对机器立即以 Close `4002 machine_deleted` 关闭活跃 Agent 连接(丢弃该连接在途未落库批次)并向浏览器 WebSocket 推送 `machine_removed`;对目标立即向原作用范围内的在线 Agent 下推新 `targets_sync` 使其停止探测。
    3. **第三步(分批清理历史数据并物理删主表行)**:按主键前缀分批删除该机器或该目标在 6 张(或 3 张)时序表中的历史记录(单批最多 10,000 行,单次写锁持有 < 50 ms),全部清空后执行 `DELETE FROM machines WHERE id = ?`(或 `DELETE FROM ping_targets WHERE id = ?`,级联清理 `ping_target_machines`)。面板启动时自动扫描残留的 `deleting = 1` 记录继续完成步骤 3,保证进程中途重启后清理不留残余。

---

## 4. 预置三网 Ping 目标(`AC-30`、PRD 待决问题 4)

首次初始化数据库时,在单个事务内检查 `system_meta` 中是否存在 `key = 'presets_seeded'`。若不存在,插入以下 9 个预置目标并写入 `('presets_seeded', '1')`。**一旦初始化完成,管理员后续修改、停用或全部删除这些目标后重启容器,均不会再次自动插入(`AC-30`、`AC-48`)。**

默认预置清单(北京 / 上海 / 广州 × 电信 / 联通 / 移动,均选用对应省份运营商长期稳定的官方公共 DNS / 核心骨干 IPv4,默认 `type = 'icmp'`、`scope = 'all'`、`enabled = 1`):

| `sort_order` | `name` | `type` | `address` | `port` | `scope` | 说明(运营商与自治域) |
|---|---|---|---|---|---|---|
| 1 | `北京电信` | `icmp` | `106.37.71.253` | `null` | `all` | 北京电信骨干拨测节点(AS4134,原 `219.141.136.10` 禁 ICMP 已替换) |
| 2 | `北京联通` | `icmp` | `123.125.81.6` | `null` | `all` | 北京联通公共 DNS(AS4837,原 `202.106.0.20` 禁 ICMP 已替换) |
| 3 | `北京移动` | `icmp` | `221.179.155.161` | `null` | `all` | 北京移动公共 DNS / CMNET(AS9808) |
| 4 | `上海电信` | `icmp` | `202.96.209.133` | `null` | `all` | 上海电信公共 DNS(AS4134) |
| 5 | `上海联通` | `icmp` | `210.22.97.1` | `null` | `all` | 上海联通公共 DNS(AS4837) |
| 6 | `上海移动` | `icmp` | `211.136.112.200` | `null` | `all` | 上海移动公共 DNS(AS9808) |
| 7 | `广州电信` | `icmp` | `202.96.128.86` | `null` | `all` | 广东电信公共 DNS(AS4134) |
| 8 | `广州联通` | `icmp` | `210.21.196.6` | `null` | `all` | 广东联通公共 DNS(AS4837) |
| 9 | `广州移动` | `icmp` | `211.136.192.6` | `null` | `all` | 广东移动公共 DNS(AS9808) |

> 注:该清单作为契约默认值提交人确认;若人在契约评审中选择改为 `TCP 53` 或 NextTrace 域名方案,仅需替换首次种子数据常量,不影响表结构与接口字段。

---

## 5. 每日自动备份恢复(`AC-48`、`AC-49`)与模拟数据命令(`AC-29`)

### 5.1 每日自动快照备份(`AC-49`)
- **机制**:面板后台每日 UTC `03:00`(以及距离上次备份超过 24 小时的容器启动后 5 分钟补跑)在 `/data/backups/` 执行:
  ```sql
  VACUUM INTO '/data/backups/monitor-YYYYMMDD-HHMMSS.db.tmp';
  ```
  完成后原子重命名为 `monitor-YYYYMMDD-HHMMSS.db`,按文件名时间戳降序保留最新 **7 份**,自动删除更早的快照文件。
- **恢复规程(写入 `README.md`,`AC-49`、`AC-52`)**:
  1. 停止面板容器(避免容器继续写入 `/data/monitor.db`)。
  2. 删除或移走现有的 `/data/monitor.db`、`/data/monitor.db-wal`、`/data/monitor.db-shm`。
  3. 将选定的 `/data/backups/monitor-YYYYMMDD-HHMMSS.db` 复制为 `/data/monitor.db`。
  4. 重新启动面板容器并通过 `/healthz` 与页面确认数据恢复。

### 5.2 模拟数据生成子命令契约(`AC-29`、`AC-28`)
面板服务端二进制提供内置子命令 `seed`,用于性能基准测试(`AC-29`)与过期清理测试(`AC-28`):

```bash
nanako-server seed \
  --db /data/monitor.db \
  --machines 50 \
  --targets 9 \
  --days 365 \
  [--include-expired]
```

- 按与真实生产完全一致的三级保留窗口批量写入:`[now-7d, now]` 写入 `metrics_30s` + `ping_1m`,`[now-90d, now]` 写入 `metrics_5m` + `ping_5m`,`[now-days, now]` 写入 `metrics_1h` + `ping_1h`。
- 传入 `--include-expired` 时额外在三层表各自保留期之前写入一批过期样本点,供 `AC-28` 验证清理任务运行后过期记录被完全清除。

---

## 6. 容量增长、外部故障与版本演进评估

### 6.1 数据量增长估算
- **50 台机器 × 9 个目标(AC-29 基准规模,满 2 年)**:
  - `metrics_30s`(100.8 万行)+ `metrics_5m`(129.6 万行)+ `metrics_1h`(87.6 万行) ≈ 250 MB。
  - `ping_1m`(453.6 万行)+ `ping_5m`(1,166.4 万行)+ `ping_1h`(788.4 万行) ≈ 1.35 GB。
  - 含 B-Tree 页开销后总库大小稳定在 **1.6–2.0 GB**(因有自动保留清理,2 年后达到稳态不再无限增长);7 份备份合计约 12–14 GB。
- **100 台机器 × 30 个目标(PRD 假设上限,满 2 年)**:
  - 稳态库大小约 **9–11 GB**;每秒写入约 3.3 条 `metrics_30s` + 50 条 `ping_1m`(按每分钟批次合并后每秒 < 2 次 SQLite 事务),远低于 WAL 单写连接每秒数千事务的吞吐上限。

### 6.2 外部服务故障表现
- **Nanako OAuth 服务不可用或超时**:所有出站 OAuth HTTP 调用强制设置 **10 秒超时**。故障期间仅影响新发起的 `/admin` 登录(回调页展示"登录失败"与重试入口,`AC-4`);**公开页面、Agent 数据上报以及已持有 7 天有效 Cookie 的管理员会话均完全不受影响**。
- **被测 Ping 目标不可达或 DNS 解析失败**:Agent 单次探测超时固定为 **1 秒**,DNS 解析失败或连接超时均计入该秒 `loss_count`,每分钟正常产出 `loss_rate = 100.0` 记录(`AC-36`),不会阻塞其他目标或指标采集协程。
- **面板重启或与 Agent 网络中断**:Agent 在内存环形缓冲区保留最近 60 分钟的 30 秒指标与 1 分钟 Ping 汇总,并以带随机抖动的指数退避(1s → 2s → 4s → ... → 最大 30s)重连,30 分钟内恢复均无图表缺口(`AC-26`)。

### 6.3 对已有数据与运行中旧版本的兼容性
- 当前为从零开始的第一期(`v0.1.0`),尚无存量生产数据。
- 后续版本演进遵循**先加后删、向前兼容**规则:
  - 数据库通过 `schema_migrations` 顺序执行只增迁移(新增列必须 `NULL` 或带 `DEFAULT`),禁止就地破坏性删表;任何可能丢失历史数据的变更必须先停下交由人确认。
  - Agent 尚未按 `AC-16` 升级前,面板通过 WebSocket 协议版本号 `v` 兼容旧版 Agent 缺失的新增可选字段。

-- 001_initial_schema.sql
-- Complete Phase 1 database schema matching docs/contracts/data-model.md §2 verbatim.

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
    disks_snapshot  TEXT,
    last_seen_at    INTEGER,
    key_rotated_at  INTEGER NOT NULL,
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_machines_public_sort
    ON machines (deleting, is_public, sort_order ASC, created_at ASC, id ASC);

-- 4. 管理后台会话表(AC-2, AC-5, AC-6, AC-7, AC-46)
CREATE TABLE IF NOT EXISTS sessions (
    token_hash  TEXT PRIMARY KEY CHECK (length(token_hash) = 64),
    sub         TEXT NOT NULL,
    name        TEXT NOT NULL,
    picture     TEXT NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL,
    expires_at  INTEGER NOT NULL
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

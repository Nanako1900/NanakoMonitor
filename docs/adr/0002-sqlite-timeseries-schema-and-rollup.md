# 0002 SQLite 时序表结构、三级降采样与保留清理策略

状态:提议

## 背景

`docs/PRD.md` 规定面板使用纯 Go SQLite 驱动 `modernc.org/sqlite`(开启 WAL,不依赖 CGO),单实例部署在 Coolify,所有持久化数据位于 `/data`:

- 指标保存精度:30 秒原始点保留 7 天、5 分钟聚合保留 90 天、1 小时聚合保留 2 年(`AC-27`、"约束 → 数据精度")。
- Ping 结果保存精度:每分钟原始点保留 7 天,同样聚合成 5 分钟(保留 90 天)和 1 小时(保留 2 年)(`AC-34`、"约束 → 数据精度")。
- 过期数据自动清理(`AC-28`),删除机器或删除目标时历史数据级联清除(`AC-14`、`AC-38`)。
- 50 台机器 × 每台 9 个 Ping 目标 × 1 年历史数据规模下,任意时间范围(`1h`/`6h`/`24h`/`7d`/`30d`/`1y`)详情页图表需在 2 秒内显示(`AC-29`)。
- 每天在 `/data/backups` 自动生成快照并保留最近 7 份,支持按文档恢复(`AC-48`、`AC-49`)。
- SQL 需尽量使用标准写法,便于未来迁移至 PostgreSQL("约束 → 数据库")。

## 决定

1. **按精度物理分表 + 自然复合主键**:
   - 指标拆分为 `metrics_30s`、`metrics_5m`、`metrics_1h` 三张表,均以 `(machine_id, bucket_ts)` 为复合主键。
   - Ping 结果拆分为 `ping_1m`、`ping_5m`、`ping_1h` 三张表,均以 `(machine_id, target_id, bucket_ts)` 为复合主键。
   - 时序表在 SQLite 中声明 `WITHOUT ROWID`,使数据直接按 `(machine_id, [target_id,] bucket_ts)` 聚簇存储在主键 B-Tree 上,单机任意时间段查询只需一次连续范围扫描,无需回表且无需额外二级索引(仅需额外建立 `idx_ping_*_target_ts(target_id, bucket_ts)` 或分批按 `target_id` 清理以加速单目标删除)。
   - 时间戳字段统一使用 UTC Unix 秒(`INTEGER NOT NULL`),避免时区字符串解析差异,也方便直接映射为 PostgreSQL `BIGINT`。
2. **时间范围与查询精度固定映射**:
   - `1h`、`6h`、`24h` 读原始表(`metrics_30s`、`ping_1m`),单序列最多 2,880 个点。
   - `7d`、`30d` 读 5 分钟聚合表(`metrics_5m`、`ping_5m`),单序列最多 8,640 个点。
   - `1y` 读 1 小时聚合表(`metrics_1h`、`ping_1h`),单序列最多 8,760 个点。
3. **持续增量降采样 + 持久化水位启动补算 + 补传重算**:
   - 面板在 `system_meta` 表持久化最近已聚合完成的桶时间戳(`rollup_5m_last_bucket_ts` 与 `rollup_1h_last_bucket_ts`);面板进程每次启动时从持久化水位依次补算至当前最新已闭合桶,避免面板重启或重新部署期间产生 `5m`/`1h` 图表缺口(`AC-26`)。
   - 面板内置后台调度器:每 5 分钟推进已闭合的 `5m` 桶并更新水位,每小时推进已闭合的 `1h` 桶并更新水位;使用 `INSERT INTO ... SELECT ... ON CONFLICT DO UPDATE` 幂等覆盖。
   - 当收到 Agent 断线补传(`AC-26`)时,先把补传最小时间戳对齐到桶起点再与水位比较(`floor(min_ts / 300) * 300 <= rollup_5m_last_bucket_ts` 触发 `5m` 桶重算,`floor(min_ts / 3600) * 3600 <= rollup_1h_last_bucket_ts` 在 `5m` 桶更新后触发 `1h` 桶重算),在 1 分钟内重算对应聚合桶,确保落在最新已聚合桶内部的补传点也不被遗漏,`7d`/`30d`/`1y` 视图同样无缺口。
4. **分批清理防写锁饥饿**:
   - 清理任务每小时运行一次(并支持测试主动触发),对 6 张时序表按保留截止时间分批删除(每批事务最多删除 10,000 行,批次间短暂让出写锁),避免长事务阻塞 Agent 实时落库。
5. **SQLite 连接池与在线备份**:
   - 区分**单写连接**(`MaxOpenConns=1`,串行化写事务避免 `SQLITE_BUSY`)与**只读连接池**(`?mode=ro`,并发服务图表查询)。
   - 启动连接统一执行 `PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA foreign_keys=ON; PRAGMA busy_timeout=5000;`。
   - 每日备份使用 SQLite 原生 `VACUUM INTO '/data/backups/monitor-YYYYMMDD-HHMMSS.db'`,在不中断在线读写的前提下生成紧凑、无 WAL 依赖的一致性单文件快照,随后清理超出最近 7 份的旧快照(`AC-49`)。

## 备选方案

### 方案 A:单张 `metrics` 表 + `resolution` 字段区分精度
- **优点**:表数量少,查询代码可复用同一表名。
- **放弃原因**:原始点(30s)和长期聚合点(1h)写入/淘汰频率相差 120 倍,混在同一棵 B-Tree 中会导致频繁页分裂与碎片,且聚合表比原始表多出 `max` 等统计列,拆表结构更清晰。

### 方案 B:只存原始点,查询时实时 `GROUP BY` 降采样
- **优点**:无后台聚合任务。
- **放弃原因**:直接违反"30 秒点只保留 7 天、1 小时聚合保留 2 年"的存储约束(`AC-27`);即使保留原始点,50 台 × 9 目标 × 1 年的原始 Ping 记录高达 2.36 亿行,无法在单机 SQLite 上稳定满足 2 秒查询目标(`AC-29`)。

### 方案 C:业务元数据用 SQLite,时序数据另起嵌入式 TSDB(如 VictoriaMetrics / Pebble)
- **优点**:大规模写入压缩率更高。
- **放弃原因**:破坏了单文件事务外键一致性(`AC-14`/`AC-38` 删除级联)和 `/data/backups` 单快照恢复流程(`AC-49`),同时背离 PRD 已确认的"数据库用 SQLite,方便以后迁移到 PostgreSQL"约束。

## 后果

- **变容易的**:在 50 台 × 9 目标 × 2 年满载规模下,数据库总大小约 1.6 GB,单机详情页任意范围查询仅扫描数千至数万条聚簇记录,延迟在数十毫秒级,充足满足 `AC-29` 的 2 秒指标;备份文件独立完整,直接替换 `/data/monitor.db` 即可恢复。
- **变困难的**:迁移到 PostgreSQL 时需去掉 SQLite 特有的 `WITHOUT ROWID` 子句并将 `VACUUM INTO` 替换为 `pg_dump`(其余列类型、主键与 `ON CONFLICT` 语法与 PostgreSQL 完全兼容)。
- **需要留意的**:删除拥有 2 年数据的机器或目标时,历史 Ping 记录可能达数十万行;必须先在单事务内将主表行标记为 `deleting = 1` 并立即作废机器 `key_hash`(或停用目标)、主动断开连接,再按表分批清理时序数据并最终删除主表行,既杜绝清理期间旧 key 重连竞态(`AC-14`),又避免长写锁阻塞其他请求。

## 回退

- 若未来机器规模远超 100 台导致单机 SQLite 写入或体积成为瓶颈,由于全部时间字段均为整数 Unix 秒且 SQL 遵循标准 `INSERT ... ON CONFLICT` / 聚合函数写法,可通过数据访问层接口切换到 PostgreSQL(或 TimescaleDB),API 契约与 Agent 协议无需任何改动。

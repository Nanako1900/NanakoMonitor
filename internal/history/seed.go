package history

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Nanako1900/NanakoMonitor/internal/db"
	"github.com/Nanako1900/NanakoMonitor/internal/machines"
	"github.com/Nanako1900/NanakoMonitor/internal/version"
)

const (
	seedMultiRowBatch = 200
	seedTxRowBudget   = 40000
	expiredSampleRows = 10
)

// SeedOptions configures the `nanako-server seed` simulated data generator
// (docs/contracts/data-model.md §5.2, AC-28, AC-29).
type SeedOptions struct {
	DBPath         string
	Machines       int
	Targets        int
	Days           int
	IncludeExpired bool
	Now            time.Time
}

// SeedResult reports the generated row counts and database file size produced by RunSeed.
type SeedResult struct {
	MachinesCreated int
	TargetsTotal    int
	Metrics30sRows  int64
	Metrics5mRows   int64
	Metrics1hRows   int64
	Ping1mRows      int64
	Ping5mRows      int64
	Ping1hRows      int64
	DBSizeBytes     int64
	Elapsed         time.Duration
}

type presetPingTarget struct {
	SortOrder int
	Name      string
	Type      string
	Address   string
	Port      *int
}

// Default 9 three-ISP preset Ping targets from docs/contracts/data-model.md §4.
var canonicalPresetTargets = []presetPingTarget{
	{SortOrder: 1, Name: "北京电信", Type: "icmp", Address: "106.37.71.253"},
	{SortOrder: 2, Name: "北京联通", Type: "icmp", Address: "123.125.81.6"},
	{SortOrder: 3, Name: "北京移动", Type: "icmp", Address: "221.179.155.161"},
	{SortOrder: 4, Name: "上海电信", Type: "icmp", Address: "202.96.209.133"},
	{SortOrder: 5, Name: "上海联通", Type: "icmp", Address: "210.22.97.1"},
	{SortOrder: 6, Name: "上海移动", Type: "icmp", Address: "211.136.112.200"},
	{SortOrder: 7, Name: "广州电信", Type: "icmp", Address: "202.96.128.86"},
	{SortOrder: 8, Name: "广州联通", Type: "icmp", Address: "210.21.196.6"},
	{SortOrder: 9, Name: "广州移动", Type: "icmp", Address: "211.136.192.6"},
}

// RunSeed populates a SQLite database at opts.DBPath with realistic simulated machines,
// ping targets, 3-tier metrics history, and 3-tier ping history matching production retention windows.
func RunSeed(ctx context.Context, opts SeedOptions, out io.Writer) (SeedResult, error) {
	if strings.TrimSpace(opts.DBPath) == "" {
		return SeedResult{}, errors.New("seed: --db path must not be empty")
	}
	if opts.Machines < 1 {
		return SeedResult{}, errors.New("seed: --machines must be >= 1")
	}
	if opts.Targets < 0 {
		return SeedResult{}, errors.New("seed: --targets must be >= 0")
	}
	if opts.Days < 1 {
		return SeedResult{}, errors.New("seed: --days must be >= 1")
	}
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	} else {
		opts.Now = opts.Now.UTC()
	}
	if out == nil {
		out = io.Discard
	}

	startedAt := time.Now()
	nowUnix := opts.Now.Unix()

	store, err := db.OpenFile(ctx, opts.DBPath)
	if err != nil {
		return SeedResult{}, fmt.Errorf("open sqlite db %s: %w", opts.DBPath, err)
	}
	defer func() { _ = store.Close() }()

	// Optimize bulk B-Tree loading during offline seeding, then checkpoint and restore NORMAL sync before exit.
	for _, pragma := range []string{
		"PRAGMA synchronous = OFF",
		"PRAGMA cache_size = -131072",
		"PRAGMA wal_autocheckpoint = 10000",
	} {
		if _, err := store.Writer.ExecContext(ctx, pragma); err != nil {
			return SeedResult{}, fmt.Errorf("configure seed pragma (%s): %w", pragma, err)
		}
	}

	machineIDs, err := seedMachines(ctx, store.Writer, opts.Machines, opts.Now, nowUnix)
	if err != nil {
		return SeedResult{}, err
	}
	targetIDs, err := seedTargets(ctx, store.Writer, opts.Targets, opts.Now, nowUnix)
	if err != nil {
		return SeedResult{}, err
	}

	totalSpanSec := int64(opts.Days) * 86400
	ts30s := buildTierTimestamps(nowUnix, min(totalSpanSec, Retention30sSec), Retention30sSec, Step30s, opts.IncludeExpired)
	ts1m := buildTierTimestamps(nowUnix, min(totalSpanSec, Retention30sSec), Retention30sSec, Step1m, opts.IncludeExpired)
	ts5m := buildTierTimestamps(nowUnix, min(totalSpanSec, Retention5mSec), Retention5mSec, Step5m, opts.IncludeExpired)
	ts1h := buildTierTimestamps(nowUnix, totalSpanSec, Retention1hSec, Step1h, opts.IncludeExpired)

	_, _ = fmt.Fprintf(out, "Seeding %s: %d machines, %d targets, %d days (include_expired=%v)...\n",
		store.DBPath, len(machineIDs), len(targetIDs), opts.Days, opts.IncludeExpired)

	var res SeedResult
	res.MachinesCreated = len(machineIDs)
	res.TargetsTotal = len(targetIDs)

	if res.Metrics30sRows, err = bulkInsertMetrics30s(ctx, store.Writer, machineIDs, ts30s); err != nil {
		return res, err
	}
	if res.Metrics5mRows, err = bulkInsertMetricsAgg(ctx, store.Writer, "metrics_5m", 10, machineIDs, ts5m); err != nil {
		return res, err
	}
	if res.Metrics1hRows, err = bulkInsertMetricsAgg(ctx, store.Writer, "metrics_1h", 120, machineIDs, ts1h); err != nil {
		return res, err
	}

	if len(targetIDs) > 0 {
		if res.Ping1mRows, err = bulkInsertPing(ctx, store.Writer, "ping_1m", 60, machineIDs, targetIDs, ts1m); err != nil {
			return res, err
		}
		if res.Ping5mRows, err = bulkInsertPing(ctx, store.Writer, "ping_5m", 300, machineIDs, targetIDs, ts5m); err != nil {
			return res, err
		}
		if res.Ping1hRows, err = bulkInsertPing(ctx, store.Writer, "ping_1h", 3600, machineIDs, targetIDs, ts1h); err != nil {
			return res, err
		}
	}

	// Persist rollup watermarks so starting nanako-server on the seeded DB begins caught-up immediately.
	wm5m := LatestClosedBucket(nowUnix, Step5m)
	wm1h := LatestClosedBucket(nowUnix, Step1h)
	for _, kv := range [][2]string{
		{MetaKeyRollup5m, strconv.FormatInt(wm5m, 10)},
		{MetaKeyRollup1h, strconv.FormatInt(wm1h, 10)},
	} {
		if _, err := store.Writer.ExecContext(
			ctx,
			`INSERT INTO system_meta (key, value, updated_at)
			 VALUES (?, ?, ?)
			 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			kv[0], kv[1], nowUnix,
		); err != nil {
			return res, fmt.Errorf("persist seed watermark %s: %w", kv[0], err)
		}
	}

	_, _ = store.Writer.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	_, _ = store.Writer.ExecContext(ctx, "PRAGMA synchronous = NORMAL")

	if info, statErr := os.Stat(store.DBPath); statErr == nil {
		res.DBSizeBytes = info.Size()
	}
	res.Elapsed = time.Since(startedAt)

	_, _ = fmt.Fprintf(out,
		"Seed complete in %s (db=%.1f MiB): metrics_30s=%d metrics_5m=%d metrics_1h=%d ping_1m=%d ping_5m=%d ping_1h=%d\n",
		res.Elapsed.Round(time.Millisecond),
		float64(res.DBSizeBytes)/(1024*1024),
		res.Metrics30sRows, res.Metrics5mRows, res.Metrics1hRows,
		res.Ping1mRows, res.Ping5mRows, res.Ping1hRows,
	)
	return res, nil
}

// buildTierTimestamps returns a strictly ascending slice of aligned bucket_ts timestamps.
// When includeExpired is true, expiredSampleRows timestamps strictly older than (nowUnix - retentionSec)
// are prepended ahead of the active [fromTS..toTS] window.
func buildTierTimestamps(nowUnix, activeSpanSec, retentionSec, stepSec int64, includeExpired bool) []int64 {
	toTS := AlignBucket(nowUnix, stepSec)
	fromTS := AlignBucket(nowUnix-activeSpanSec, stepSec) + stepSec
	if fromTS > toTS {
		fromTS = toTS
	}

	activeCount := int((toTS-fromTS)/stepSec) + 1
	extra := 0
	if includeExpired {
		extra = expiredSampleRows
	}
	out := make([]int64, 0, extra+activeCount)

	if includeExpired {
		// Ensure every expired timestamp satisfies bucket_ts < nowUnix - retentionSec.
		cutoff := nowUnix - retentionSec
		lastExpired := AlignBucket(cutoff, stepSec)
		if lastExpired >= cutoff {
			lastExpired -= stepSec
		}
		firstExpired := lastExpired - int64(expiredSampleRows-1)*stepSec
		for ts := firstExpired; ts <= lastExpired; ts += stepSec {
			if ts < fromTS {
				out = append(out, ts)
			}
		}
	}

	for ts := fromTS; ts <= toTS; ts += stepSec {
		out = append(out, ts)
	}
	return out
}

func seedMachines(ctx context.Context, writer *sql.DB, count int, now time.Time, nowUnix int64) ([]string, error) {
	ids := make([]string, count)
	for i := 0; i < count; i++ {
		// Offset milliseconds slightly so UUIDv7 values are already monotonically increasing.
		id, err := machines.GenerateUUIDv7(now.Add(time.Duration(i) * time.Millisecond))
		if err != nil {
			return nil, err
		}
		ids[i] = id
	}
	sort.Strings(ids)

	var maxOrder int
	if err := writer.QueryRowContext(ctx, "SELECT COALESCE(MAX(sort_order), 0) FROM machines").Scan(&maxOrder); err != nil {
		return nil, fmt.Errorf("query max machine sort_order: %w", err)
	}

	tx, err := writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO machines (
			id, name, key_hash, is_public, deleting, sort_order,
			agent_version, ipv4, os_name, kernel_version, arch,
			cpu_model, cpu_cores, virt_type, disks_snapshot,
			last_seen_at, key_rotated_at, created_at, updated_at
		) VALUES (?, ?, ?, 1, 0, ?, ?, ?, ?, ?, ?, ?, ?, 'kvm', ?, ?, ?, ?, ?)
	`)
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	defer func() { _ = stmt.Close() }()

	const disksSnap = `[{"mountpoint":"/","fs_type":"ext4","used_bytes":17179869184,"total_bytes":68719476736}]`
	archs := []string{"amd64", "arm64"}
	oses := []string{"Debian GNU/Linux 12 (bookworm)", "Ubuntu 24.04.1 LTS"}
	kernels := []string{"6.1.0-28-amd64", "6.8.0-49-generic"}
	cpus := []string{"AMD EPYC 7763 64-Core Processor", "Neoverse-N1"}

	for i, id := range ids {
		name := fmt.Sprintf("模拟节点-%02d", i+1)
		sum := sha256.Sum256([]byte("seed-machine-key-" + id))
		keyHash := hex.EncodeToString(sum[:])
		ipv4 := fmt.Sprintf("198.51.100.%d", (i%250)+1)
		variant := i % 2
		cores := 2 + (i%4)*2

		if _, err := stmt.ExecContext(
			ctx,
			id, name, keyHash, maxOrder+i+1,
			version.Version, ipv4, oses[variant], kernels[variant], archs[variant],
			cpus[variant], cores, disksSnap,
			nowUnix, nowUnix, nowUnix, nowUnix,
		); err != nil {
			_ = tx.Rollback()
			return nil, fmt.Errorf("insert seeded machine %d: %w", i+1, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit seeded machines: %w", err)
	}
	return ids, nil
}

func seedTargets(ctx context.Context, writer *sql.DB, count int, now time.Time, nowUnix int64) ([]string, error) {
	if count == 0 {
		return nil, nil
	}

	// Reuse existing non-deleting ping_targets first so seeding onto an initialized DB never duplicates presets.
	rows, err := writer.QueryContext(ctx, "SELECT id FROM ping_targets WHERE deleting = 0 ORDER BY sort_order ASC, created_at ASC, id ASC")
	if err != nil {
		return nil, fmt.Errorf("query existing ping_targets: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	if len(ids) >= count {
		ids = ids[:count]
		sort.Strings(ids)
		return ids, nil
	}

	need := count - len(ids)
	startIdx := len(ids)
	newIDs := make([]string, need)
	for i := 0; i < need; i++ {
		id, gErr := machines.GenerateUUIDv7(now.Add(time.Duration(1000+i) * time.Millisecond))
		if gErr != nil {
			return nil, gErr
		}
		newIDs[i] = id
	}
	sort.Strings(newIDs)

	tx, err := writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO ping_targets (
			id, name, type, address, port, enabled, deleting, scope, sort_order, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, 1, 0, 'all', ?, ?, ?)
	`)
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	defer func() { _ = stmt.Close() }()

	for i, id := range newIDs {
		idx := startIdx + i
		var p presetPingTarget
		if idx < len(canonicalPresetTargets) {
			p = canonicalPresetTargets[idx]
		} else {
			port := 443
			p = presetPingTarget{
				SortOrder: idx + 1,
				Name:      fmt.Sprintf("模拟目标-%02d", idx+1),
				Type:      "tcp",
				Address:   fmt.Sprintf("203.0.113.%d", (idx%250)+1),
				Port:      &port,
			}
		}
		if _, err := stmt.ExecContext(ctx, id, p.Name, p.Type, p.Address, p.Port, p.SortOrder, nowUnix, nowUnix); err != nil {
			_ = tx.Rollback()
			return nil, fmt.Errorf("insert seeded ping_target %d: %w", idx+1, err)
		}
	}

	if startIdx == 0 && count >= len(canonicalPresetTargets) {
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO system_meta (key, value, updated_at)
			 VALUES (?, '1', ?)
			 ON CONFLICT(key) DO UPDATE SET value = '1', updated_at = excluded.updated_at`,
			MetaKeyPresetsSeeded, nowUnix,
		); err != nil {
			_ = tx.Rollback()
			return nil, fmt.Errorf("mark presets_seeded: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit seeded ping_targets: %w", err)
	}

	ids = append(ids, newIDs...)
	sort.Strings(ids)
	return ids, nil
}

func buildMultiRowInsertSQL(table string, cols []string, rowCount int) string {
	var b strings.Builder
	b.Grow(128 + rowCount*(len(cols)*3+4))
	b.WriteString("INSERT INTO ")
	b.WriteString(table)
	b.WriteString(" (")
	b.WriteString(strings.Join(cols, ", "))
	b.WriteString(") VALUES ")

	rowPlaceholder := "(" + strings.TrimSuffix(strings.Repeat("?,", len(cols)), ",") + ")"
	for i := 0; i < rowCount; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(rowPlaceholder)
	}
	b.WriteString(" ON CONFLICT DO NOTHING")
	return b.String()
}

func fastPRNG(state uint64) uint64 {
	state ^= state >> 12
	state ^= state << 25
	state ^= state >> 27
	return state * 0x2545F4914F6CDD1D
}

func bulkInsertMetrics30s(ctx context.Context, writer *sql.DB, machineIDs []string, timestamps []int64) (int64, error) {
	cols := []string{
		"machine_id", "bucket_ts",
		"cpu_pct", "load_1", "load_5", "load_15",
		"mem_used_bytes", "mem_total_bytes",
		"swap_used_bytes", "swap_total_bytes",
		"disk_used_bytes", "disk_total_bytes",
		"disk_read_bps", "disk_write_bps",
		"net_rx_bps", "net_tx_bps",
		"tcp_conns", "udp_conns", "process_count",
	}
	multiSQL := buildMultiRowInsertSQL("metrics_30s", cols, seedMultiRowBatch)
	singleSQL := buildMultiRowInsertSQL("metrics_30s", cols, 1)

	const (
		memTotal  int64 = 4 * 1024 * 1024 * 1024
		swapTotal int64 = 1 * 1024 * 1024 * 1024
		diskTotal int64 = 64 * 1024 * 1024 * 1024
	)

	args := make([]any, 0, seedMultiRowBatch*len(cols))
	var totalInserted int64
	var tx *sql.Tx
	var multiStmt, singleStmt *sql.Stmt
	rowsInTx := 0

	commitBatch := func() error {
		if tx == nil {
			return nil
		}
		if multiStmt != nil {
			_ = multiStmt.Close()
			multiStmt = nil
		}
		if singleStmt != nil {
			_ = singleStmt.Close()
			singleStmt = nil
		}
		err := tx.Commit()
		tx = nil
		rowsInTx = 0
		return err
	}
	defer func() {
		if tx != nil {
			if multiStmt != nil {
				_ = multiStmt.Close()
			}
			if singleStmt != nil {
				_ = singleStmt.Close()
			}
			_ = tx.Rollback()
		}
	}()

	ensureTx := func() error {
		if tx != nil {
			return nil
		}
		var err error
		tx, err = writer.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		multiStmt, err = tx.PrepareContext(ctx, multiSQL)
		if err != nil {
			return err
		}
		singleStmt, err = tx.PrepareContext(ctx, singleSQL)
		return err
	}

	rng := uint64(0x9E3779B97F4A7C15)
	buffered := 0

	flushArgs := func() error {
		if buffered == 0 {
			return nil
		}
		if err := ensureTx(); err != nil {
			return err
		}
		if buffered == seedMultiRowBatch {
			if _, err := multiStmt.ExecContext(ctx, args...); err != nil {
				return err
			}
		} else {
			width := len(cols)
			for i := 0; i < buffered; i++ {
				if _, err := singleStmt.ExecContext(ctx, args[i*width:(i+1)*width]...); err != nil {
					return err
				}
			}
		}
		totalInserted += int64(buffered)
		rowsInTx += buffered
		args = args[:0]
		buffered = 0
		if rowsInTx >= seedTxRowBudget {
			return commitBatch()
		}
		return nil
	}

	for mIdx, mid := range machineIDs {
		baseCPU := 12.0 + float64(mIdx%25)
		for _, ts := range timestamps {
			if err := ctx.Err(); err != nil {
				return totalInserted, err
			}
			rng = fastPRNG(rng ^ uint64(ts))
			r := float64(rng&0xFFFF) / 65535.0
			dayPhase := float64((ts%86400)/3600) / 24.0

			cpu := baseCPU + 25.0*dayPhase + 10.0*r
			l1 := cpu / 25.0
			l5 := l1 * 0.92
			l15 := l1 * 0.85
			memUsed := int64(float64(memTotal) * (0.42 + 0.15*r))
			swapUsed := int64(float64(swapTotal) * 0.05 * r)
			diskUsed := int64(float64(diskTotal) * (0.30 + 0.05*dayPhase))
			diskRead := int64(32768 + (rng % 262144))
			diskWrite := int64(65536 + ((rng >> 8) % 524288))
			netRx := int64(250000 + ((rng >> 16) % 2000000))
			netTx := int64(150000 + ((rng >> 24) % 1200000))
			tcpC := 80 + int((rng>>32)%90)
			udpC := 10 + int((rng>>40)%12)
			procC := 130 + int((rng>>48)%25)

			args = append(args,
				mid, ts,
				cpu, l1, l5, l15,
				memUsed, memTotal,
				swapUsed, swapTotal,
				diskUsed, diskTotal,
				diskRead, diskWrite,
				netRx, netTx,
				tcpC, udpC, procC,
			)
			buffered++
			if buffered == seedMultiRowBatch {
				if err := flushArgs(); err != nil {
					return totalInserted, fmt.Errorf("insert metrics_30s batch: %w", err)
				}
			}
		}
	}

	if err := flushArgs(); err != nil {
		return totalInserted, fmt.Errorf("flush metrics_30s remainder: %w", err)
	}
	if err := commitBatch(); err != nil {
		return totalInserted, fmt.Errorf("commit metrics_30s: %w", err)
	}
	return totalInserted, nil
}

func bulkInsertMetricsAgg(ctx context.Context, writer *sql.DB, table string, sampleCount int, machineIDs []string, timestamps []int64) (int64, error) {
	cols := []string{
		"machine_id", "bucket_ts", "sample_count",
		"cpu_pct", "cpu_max_pct", "load_1", "load_5", "load_15",
		"mem_used_bytes", "mem_total_bytes",
		"swap_used_bytes", "swap_total_bytes",
		"disk_used_bytes", "disk_total_bytes",
		"disk_read_bps", "disk_write_bps",
		"net_rx_bps", "net_rx_max_bps",
		"net_tx_bps", "net_tx_max_bps",
		"tcp_conns", "udp_conns", "process_count",
	}
	multiSQL := buildMultiRowInsertSQL(table, cols, seedMultiRowBatch)
	singleSQL := buildMultiRowInsertSQL(table, cols, 1)

	const (
		memTotal  int64 = 4 * 1024 * 1024 * 1024
		swapTotal int64 = 1 * 1024 * 1024 * 1024
		diskTotal int64 = 64 * 1024 * 1024 * 1024
	)

	args := make([]any, 0, seedMultiRowBatch*len(cols))
	var totalInserted int64
	var tx *sql.Tx
	var multiStmt, singleStmt *sql.Stmt
	rowsInTx := 0

	commitBatch := func() error {
		if tx == nil {
			return nil
		}
		if multiStmt != nil {
			_ = multiStmt.Close()
			multiStmt = nil
		}
		if singleStmt != nil {
			_ = singleStmt.Close()
			singleStmt = nil
		}
		err := tx.Commit()
		tx = nil
		rowsInTx = 0
		return err
	}
	defer func() {
		if tx != nil {
			if multiStmt != nil {
				_ = multiStmt.Close()
			}
			if singleStmt != nil {
				_ = singleStmt.Close()
			}
			_ = tx.Rollback()
		}
	}()

	ensureTx := func() error {
		if tx != nil {
			return nil
		}
		var err error
		tx, err = writer.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		multiStmt, err = tx.PrepareContext(ctx, multiSQL)
		if err != nil {
			return err
		}
		singleStmt, err = tx.PrepareContext(ctx, singleSQL)
		return err
	}

	rng := uint64(0x517CC1B727220A95)
	buffered := 0

	flushArgs := func() error {
		if buffered == 0 {
			return nil
		}
		if err := ensureTx(); err != nil {
			return err
		}
		if buffered == seedMultiRowBatch {
			if _, err := multiStmt.ExecContext(ctx, args...); err != nil {
				return err
			}
		} else {
			width := len(cols)
			for i := 0; i < buffered; i++ {
				if _, err := singleStmt.ExecContext(ctx, args[i*width:(i+1)*width]...); err != nil {
					return err
				}
			}
		}
		totalInserted += int64(buffered)
		rowsInTx += buffered
		args = args[:0]
		buffered = 0
		if rowsInTx >= seedTxRowBudget {
			return commitBatch()
		}
		return nil
	}

	for mIdx, mid := range machineIDs {
		baseCPU := 14.0 + float64(mIdx%25)
		for _, ts := range timestamps {
			if err := ctx.Err(); err != nil {
				return totalInserted, err
			}
			rng = fastPRNG(rng ^ uint64(ts))
			r := float64(rng&0xFFFF) / 65535.0
			dayPhase := float64((ts%86400)/3600) / 24.0

			cpu := baseCPU + 22.0*dayPhase + 8.0*r
			cpuMax := min(100.0, cpu*1.45+5.0)
			l1 := cpu / 25.0
			l5 := l1 * 0.94
			l15 := l1 * 0.88
			memUsed := int64(float64(memTotal) * (0.44 + 0.12*r))
			swapUsed := int64(float64(swapTotal) * 0.04 * r)
			diskUsed := int64(float64(diskTotal) * (0.31 + 0.04*dayPhase))
			diskRead := int64(40960 + (rng % 196608))
			diskWrite := int64(81920 + ((rng >> 8) % 393216))
			netRx := int64(300000 + ((rng >> 16) % 1800000))
			netRxMax := netRx + netRx/2
			netTx := int64(180000 + ((rng >> 24) % 1000000))
			netTxMax := netTx + netTx/2
			tcpC := 85 + int((rng>>32)%80)
			udpC := 11 + int((rng>>40)%10)
			procC := 132 + int((rng>>48)%20)

			args = append(args,
				mid, ts, sampleCount,
				cpu, cpuMax, l1, l5, l15,
				memUsed, memTotal,
				swapUsed, swapTotal,
				diskUsed, diskTotal,
				diskRead, diskWrite,
				netRx, netRxMax,
				netTx, netTxMax,
				tcpC, udpC, procC,
			)
			buffered++
			if buffered == seedMultiRowBatch {
				if err := flushArgs(); err != nil {
					return totalInserted, fmt.Errorf("insert %s batch: %w", table, err)
				}
			}
		}
	}

	if err := flushArgs(); err != nil {
		return totalInserted, fmt.Errorf("flush %s remainder: %w", table, err)
	}
	if err := commitBatch(); err != nil {
		return totalInserted, fmt.Errorf("commit %s: %w", table, err)
	}
	return totalInserted, nil
}

func bulkInsertPing(ctx context.Context, writer *sql.DB, table string, sentCount int, machineIDs, targetIDs []string, timestamps []int64) (int64, error) {
	cols := []string{
		"machine_id", "target_id", "bucket_ts",
		"sent_count", "loss_count", "loss_rate",
		"min_rtt_ms", "avg_rtt_ms", "max_rtt_ms", "jitter_ms",
	}
	multiSQL := buildMultiRowInsertSQL(table, cols, seedMultiRowBatch)
	singleSQL := buildMultiRowInsertSQL(table, cols, 1)

	args := make([]any, 0, seedMultiRowBatch*len(cols))
	var totalInserted int64
	var tx *sql.Tx
	var multiStmt, singleStmt *sql.Stmt
	rowsInTx := 0

	commitBatch := func() error {
		if tx == nil {
			return nil
		}
		if multiStmt != nil {
			_ = multiStmt.Close()
			multiStmt = nil
		}
		if singleStmt != nil {
			_ = singleStmt.Close()
			singleStmt = nil
		}
		err := tx.Commit()
		tx = nil
		rowsInTx = 0
		return err
	}
	defer func() {
		if tx != nil {
			if multiStmt != nil {
				_ = multiStmt.Close()
			}
			if singleStmt != nil {
				_ = singleStmt.Close()
			}
			_ = tx.Rollback()
		}
	}()

	ensureTx := func() error {
		if tx != nil {
			return nil
		}
		var err error
		tx, err = writer.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		multiStmt, err = tx.PrepareContext(ctx, multiSQL)
		if err != nil {
			return err
		}
		singleStmt, err = tx.PrepareContext(ctx, singleSQL)
		return err
	}

	rng := uint64(0x243F6A8885A308D3)
	buffered := 0

	flushArgs := func() error {
		if buffered == 0 {
			return nil
		}
		if err := ensureTx(); err != nil {
			return err
		}
		if buffered == seedMultiRowBatch {
			if _, err := multiStmt.ExecContext(ctx, args...); err != nil {
				return err
			}
		} else {
			width := len(cols)
			for i := 0; i < buffered; i++ {
				if _, err := singleStmt.ExecContext(ctx, args[i*width:(i+1)*width]...); err != nil {
					return err
				}
			}
		}
		totalInserted += int64(buffered)
		rowsInTx += buffered
		args = args[:0]
		buffered = 0
		if rowsInTx >= seedTxRowBudget {
			return commitBatch()
		}
		return nil
	}

	// Strictly iterate (machine_id ASC, target_id ASC, bucket_ts ASC) to append sequentially
	// to the WITHOUT ROWID clustered primary-key B-Tree.
	for mIdx, mid := range machineIDs {
		for tIdx, tid := range targetIDs {
			baseRTT := 22.0 + float64((mIdx%10)*4+tIdx*6)
			for _, ts := range timestamps {
				if err := ctx.Err(); err != nil {
					return totalInserted, err
				}
				rng = fastPRNG(rng ^ uint64(ts))
				bucketRoll := rng % 1000

				if bucketRoll == 999 {
					// 0.1% of buckets represent 100% packet loss with NULL RTT columns (AC-36).
					args = append(args,
						mid, tid, ts,
						sentCount, sentCount, 100.0,
						nil, nil, nil, nil,
					)
				} else {
					lossCount := 0
					lossRate := 0.0
					if bucketRoll >= 970 {
						lossCount = 1 + int(rng%uint64(max(1, sentCount/5)))
						if lossCount >= sentCount {
							lossCount = sentCount - 1
						}
						lossRate = float64(int(float64(lossCount)*10000.0/float64(sentCount)+0.5)) / 100.0
					}
					jitterNoise := float64((rng>>16)&0x3FF) / 1024.0
					avgRTT := baseRTT + 6.0*jitterNoise
					minRTT := max(1.0, avgRTT-2.5)
					maxRTT := avgRTT + 9.0*jitterNoise + 1.5
					jitter := 0.6 + 2.2*jitterNoise

					args = append(args,
						mid, tid, ts,
						sentCount, lossCount, lossRate,
						minRTT, avgRTT, maxRTT, jitter,
					)
				}

				buffered++
				if buffered == seedMultiRowBatch {
					if err := flushArgs(); err != nil {
						return totalInserted, fmt.Errorf("insert %s batch: %w", table, err)
					}
				}
			}
		}
	}

	if err := flushArgs(); err != nil {
		return totalInserted, fmt.Errorf("flush %s remainder: %w", table, err)
	}
	if err := commitBatch(); err != nil {
		return totalInserted, fmt.Errorf("commit %s: %w", table, err)
	}
	return totalInserted, nil
}

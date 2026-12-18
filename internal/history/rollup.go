package history

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// CatchUpRollup advances 5m and 1h metric and ping aggregations from their persisted system_meta watermarks
// up through the latest closed buckets at now (docs/contracts/data-model.md §3.2, ADR-0002 §3, AC-26, AC-27).
//
// 5m catch-up always executes before 1h catch-up so newly closed 5m buckets are populated in metrics_5m
// before metrics_1h aggregates from metrics_5m.
func (s *Service) CatchUpRollup(ctx context.Context, now time.Time) error {
	s.rollupMu.Lock()
	defer s.rollupMu.Unlock()

	nowUnix := now.UTC().Unix()
	if err := s.catchUpTier5mLocked(ctx, nowUnix); err != nil {
		return err
	}
	if err := s.catchUpTier1hLocked(ctx, nowUnix); err != nil {
		return err
	}
	return nil
}

func (s *Service) catchUpTier5mLocked(ctx context.Context, nowUnix int64) error {
	latestClosed := LatestClosedBucket(nowUnix, Step5m)
	if latestClosed <= 0 {
		return nil
	}

	wm, exists, err := s.readMetaInt64(ctx, MetaKeyRollup5m)
	if err != nil {
		return err
	}

	var startBucket int64
	if exists {
		s.watermark5m.Store(wm)
		startBucket = AlignBucket(wm, Step5m) + Step5m
	} else {
		minTS, hasRows, minErr := s.findMinBucketTS(ctx, "metrics_30s", "ping_1m")
		if minErr != nil {
			return minErr
		}
		if hasRows && AlignBucket(minTS, Step5m) <= latestClosed {
			startBucket = AlignBucket(minTS, Step5m)
		} else {
			startBucket = latestClosed
		}
	}

	if startBucket > latestClosed {
		return nil
	}

	nonEmpty, err := s.findNonEmptyAlignedBuckets(ctx, Step5m, startBucket, latestClosed+Step5m, "metrics_30s", "ping_1m")
	if err != nil {
		return err
	}

	for _, b := range nonEmpty {
		if err := s.rollupSingle5mBucketTx(ctx, b, nowUnix); err != nil {
			return err
		}
		s.watermark5m.Store(b)
	}

	// Ensure watermark advances to latestClosed even if the trailing bucket(s) had zero samples.
	if len(nonEmpty) == 0 || nonEmpty[len(nonEmpty)-1] < latestClosed {
		if err := s.writeMetaInt64(ctx, MetaKeyRollup5m, latestClosed, nowUnix); err != nil {
			return err
		}
		s.watermark5m.Store(latestClosed)
	}
	return nil
}

func (s *Service) catchUpTier1hLocked(ctx context.Context, nowUnix int64) error {
	latestClosed := LatestClosedBucket(nowUnix, Step1h)
	if latestClosed <= 0 {
		return nil
	}

	wm, exists, err := s.readMetaInt64(ctx, MetaKeyRollup1h)
	if err != nil {
		return err
	}

	var startBucket int64
	if exists {
		s.watermark1h.Store(wm)
		startBucket = AlignBucket(wm, Step1h) + Step1h
	} else {
		minTS, hasRows, minErr := s.findMinBucketTS(ctx, "metrics_5m", "ping_5m")
		if minErr != nil {
			return minErr
		}
		if hasRows && AlignBucket(minTS, Step1h) <= latestClosed {
			startBucket = AlignBucket(minTS, Step1h)
		} else {
			startBucket = latestClosed
		}
	}

	if startBucket > latestClosed {
		return nil
	}

	nonEmpty, err := s.findNonEmptyAlignedBuckets(ctx, Step1h, startBucket, latestClosed+Step1h, "metrics_5m", "ping_5m")
	if err != nil {
		return err
	}

	for _, b := range nonEmpty {
		if err := s.rollupSingle1hBucketTx(ctx, b, nowUnix); err != nil {
			return err
		}
		s.watermark1h.Store(b)
	}

	if len(nonEmpty) == 0 || nonEmpty[len(nonEmpty)-1] < latestClosed {
		if err := s.writeMetaInt64(ctx, MetaKeyRollup1h, latestClosed, nowUnix); err != nil {
			return err
		}
		s.watermark1h.Store(latestClosed)
	}
	return nil
}

// findMinBucketTS finds the minimum bucket_ts in the given tables across all non-deleting machines using
// leftmost B-Tree leaf lookups on the primary-key prefix.
func (s *Service) findMinBucketTS(ctx context.Context, tables ...string) (int64, bool, error) {
	machineIDs, err := s.listActiveMachineIDs(ctx)
	if err != nil {
		return 0, false, err
	}
	var globalMin int64
	found := false
	for _, table := range tables {
		query := fmt.Sprintf("SELECT MIN(bucket_ts) FROM %s WHERE machine_id = ?", table)
		if isPingTable(table) {
			query = fmt.Sprintf(
				`SELECT MIN((SELECT MIN(p.bucket_ts) FROM %s p WHERE p.machine_id = ? AND p.target_id = pt.id))
				 FROM ping_targets pt`, table)
		}
		for _, mid := range machineIDs {
			var v sql.NullInt64
			if err := s.store.Reader.QueryRowContext(ctx, query, mid).Scan(&v); err != nil {
				return 0, false, fmt.Errorf("query min bucket_ts from %s: %w", table, err)
			}
			if v.Valid && (!found || v.Int64 < globalMin) {
				globalMin = v.Int64
				found = true
			}
		}
	}
	return globalMin, found, nil
}

func isPingTable(table string) bool { return strings.HasPrefix(table, "ping_") }

// findNonEmptyAlignedBuckets returns sorted distinct aligned bucket starts in [fromTS, toTSExclusive) that
// have rows in any of the given tables, using primary-key prefix range scans per non-deleting machine.
func (s *Service) findNonEmptyAlignedBuckets(ctx context.Context, stepSec, fromTS, toTSExclusive int64, tables ...string) ([]int64, error) {
	machineIDs, err := s.listActiveMachineIDs(ctx)
	if err != nil {
		return nil, err
	}

	bucketSet := make(map[int64]struct{})
	for _, table := range tables {
		from := table + " t WHERE"
		if isPingTable(table) {
			from = "ping_targets pt CROSS JOIN " + table + " t WHERE t.target_id = pt.id AND"
		}
		query := fmt.Sprintf(
			"SELECT DISTINCT (t.bucket_ts / %d) * %d FROM %s t.machine_id = ? AND t.bucket_ts >= ? AND t.bucket_ts < ?",
			stepSec, stepSec, from,
		)
		for _, mid := range machineIDs {
			rows, qErr := s.store.Reader.QueryContext(ctx, query, mid, fromTS, toTSExclusive)
			if qErr != nil {
				return nil, fmt.Errorf("scan non-empty buckets in %s: %w", table, qErr)
			}
			for rows.Next() {
				var b int64
				if sErr := rows.Scan(&b); sErr != nil {
					_ = rows.Close()
					return nil, fmt.Errorf("scan aligned bucket in %s: %w", table, sErr)
				}
				bucketSet[b] = struct{}{}
			}
			if rErr := rows.Err(); rErr != nil {
				_ = rows.Close()
				return nil, rErr
			}
			_ = rows.Close()
		}
	}

	if len(bucketSet) == 0 {
		return nil, nil
	}
	sorted := make([]int64, 0, len(bucketSet))
	for b := range bucketSet {
		sorted = append(sorted, b)
	}
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	return sorted, nil
}

func (s *Service) listActiveMachineIDs(ctx context.Context) ([]string, error) {
	rows, err := s.store.Reader.QueryContext(ctx, "SELECT id FROM machines WHERE deleting = 0")
	if err != nil {
		return nil, fmt.Errorf("list active machine ids: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan machine id: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

const upsertMetrics5mColumnsAndConflict = `
	ON CONFLICT(machine_id, bucket_ts) DO UPDATE SET
		sample_count     = excluded.sample_count,
		cpu_pct          = excluded.cpu_pct,
		cpu_max_pct      = excluded.cpu_max_pct,
		load_1           = excluded.load_1,
		load_5           = excluded.load_5,
		load_15          = excluded.load_15,
		mem_used_bytes   = excluded.mem_used_bytes,
		mem_total_bytes  = excluded.mem_total_bytes,
		swap_used_bytes  = excluded.swap_used_bytes,
		swap_total_bytes = excluded.swap_total_bytes,
		disk_used_bytes  = excluded.disk_used_bytes,
		disk_total_bytes = excluded.disk_total_bytes,
		disk_read_bps    = excluded.disk_read_bps,
		disk_write_bps   = excluded.disk_write_bps,
		net_rx_bps       = excluded.net_rx_bps,
		net_rx_max_bps   = excluded.net_rx_max_bps,
		net_tx_bps       = excluded.net_tx_bps,
		net_tx_max_bps   = excluded.net_tx_max_bps,
		tcp_conns        = excluded.tcp_conns,
		udp_conns        = excluded.udp_conns,
		process_count    = excluded.process_count
`

// rollupSingle5mBucketTx aggregates [bucketTS, bucketTS+300) from metrics_30s into metrics_5m
// (and ping_1m into ping_5m) across all non-deleting machines and atomically advances
// rollup_5m_last_bucket_ts in one write transaction.
func (s *Service) rollupSingle5mBucketTx(ctx context.Context, bucketTS, updatedAt int64) error {
	tx, err := s.store.Writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin 5m rollup tx (%d): %w", bucketTS, err)
	}

	// CROSS JOIN drives from machines (<= ~100 rows) into metrics_30s PRIMARY KEY (machine_id, bucket_ts).
	query := `
		INSERT INTO metrics_5m (
			machine_id, bucket_ts, sample_count,
			cpu_pct, cpu_max_pct, load_1, load_5, load_15,
			mem_used_bytes, mem_total_bytes,
			swap_used_bytes, swap_total_bytes,
			disk_used_bytes, disk_total_bytes,
			disk_read_bps, disk_write_bps,
			net_rx_bps, net_rx_max_bps,
			net_tx_bps, net_tx_max_bps,
			tcp_conns, udp_conns, process_count
		)
		SELECT
			m.id,
			?,
			COUNT(*),
			AVG(s.cpu_pct),
			MAX(s.cpu_pct),
			AVG(s.load_1),
			AVG(s.load_5),
			AVG(s.load_15),
			CAST(ROUND(AVG(s.mem_used_bytes)) AS INTEGER),
			MAX(s.mem_total_bytes),
			CAST(ROUND(AVG(s.swap_used_bytes)) AS INTEGER),
			MAX(s.swap_total_bytes),
			CAST(ROUND(AVG(s.disk_used_bytes)) AS INTEGER),
			MAX(s.disk_total_bytes),
			CAST(ROUND(AVG(s.disk_read_bps)) AS INTEGER),
			CAST(ROUND(AVG(s.disk_write_bps)) AS INTEGER),
			CAST(ROUND(AVG(s.net_rx_bps)) AS INTEGER),
			MAX(s.net_rx_bps),
			CAST(ROUND(AVG(s.net_tx_bps)) AS INTEGER),
			MAX(s.net_tx_bps),
			CAST(ROUND(AVG(s.tcp_conns)) AS INTEGER),
			CAST(ROUND(AVG(s.udp_conns)) AS INTEGER),
			CAST(ROUND(AVG(s.process_count)) AS INTEGER)
		FROM machines m
		CROSS JOIN metrics_30s s
		WHERE m.deleting = 0
		  AND s.machine_id = m.id
		  AND s.bucket_ts >= ?
		  AND s.bucket_ts < ?
		GROUP BY m.id
	` + upsertMetrics5mColumnsAndConflict

	if _, err := tx.ExecContext(ctx, query, bucketTS, bucketTS, bucketTS+Step5m); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("rollup metrics_5m bucket %d: %w", bucketTS, err)
	}

	if err := rollupPing(ctx, tx, "ping_1m", "ping_5m", Step5m, "", bucketTS, bucketTS+Step5m); err != nil {
		_ = tx.Rollback()
		return err
	}

	if err := upsertMetaTx(ctx, tx, MetaKeyRollup5m, strconv.FormatInt(bucketTS, 10), updatedAt); err != nil {
		_ = tx.Rollback()
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit metrics_5m bucket %d: %w", bucketTS, err)
	}
	return nil
}

// rollupSingle1hBucketTx aggregates [bucketTS, bucketTS+3600) from metrics_5m into metrics_1h
// weighted by sample_count (data-model.md §3.2 item 2), and ping_5m into ping_1h, and atomically advances
// rollup_1h_last_bucket_ts.
func (s *Service) rollupSingle1hBucketTx(ctx context.Context, bucketTS, updatedAt int64) error {
	tx, err := s.store.Writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin 1h rollup tx (%d): %w", bucketTS, err)
	}

	query := `
		INSERT INTO metrics_1h (
			machine_id, bucket_ts, sample_count,
			cpu_pct, cpu_max_pct, load_1, load_5, load_15,
			mem_used_bytes, mem_total_bytes,
			swap_used_bytes, swap_total_bytes,
			disk_used_bytes, disk_total_bytes,
			disk_read_bps, disk_write_bps,
			net_rx_bps, net_rx_max_bps,
			net_tx_bps, net_tx_max_bps,
			tcp_conns, udp_conns, process_count
		)
		SELECT
			m.id,
			?,
			SUM(s.sample_count),
			SUM(s.cpu_pct * s.sample_count) / SUM(s.sample_count),
			MAX(s.cpu_max_pct),
			SUM(s.load_1 * s.sample_count) / SUM(s.sample_count),
			SUM(s.load_5 * s.sample_count) / SUM(s.sample_count),
			SUM(s.load_15 * s.sample_count) / SUM(s.sample_count),
			CAST(ROUND(SUM(CAST(s.mem_used_bytes AS REAL) * s.sample_count) / SUM(s.sample_count)) AS INTEGER),
			MAX(s.mem_total_bytes),
			CAST(ROUND(SUM(CAST(s.swap_used_bytes AS REAL) * s.sample_count) / SUM(s.sample_count)) AS INTEGER),
			MAX(s.swap_total_bytes),
			CAST(ROUND(SUM(CAST(s.disk_used_bytes AS REAL) * s.sample_count) / SUM(s.sample_count)) AS INTEGER),
			MAX(s.disk_total_bytes),
			CAST(ROUND(SUM(CAST(s.disk_read_bps AS REAL) * s.sample_count) / SUM(s.sample_count)) AS INTEGER),
			CAST(ROUND(SUM(CAST(s.disk_write_bps AS REAL) * s.sample_count) / SUM(s.sample_count)) AS INTEGER),
			CAST(ROUND(SUM(CAST(s.net_rx_bps AS REAL) * s.sample_count) / SUM(s.sample_count)) AS INTEGER),
			MAX(s.net_rx_max_bps),
			CAST(ROUND(SUM(CAST(s.net_tx_bps AS REAL) * s.sample_count) / SUM(s.sample_count)) AS INTEGER),
			MAX(s.net_tx_max_bps),
			CAST(ROUND(SUM(CAST(s.tcp_conns AS REAL) * s.sample_count) / SUM(s.sample_count)) AS INTEGER),
			CAST(ROUND(SUM(CAST(s.udp_conns AS REAL) * s.sample_count) / SUM(s.sample_count)) AS INTEGER),
			CAST(ROUND(SUM(CAST(s.process_count AS REAL) * s.sample_count) / SUM(s.sample_count)) AS INTEGER)
		FROM machines m
		CROSS JOIN metrics_5m s
		WHERE m.deleting = 0
		  AND s.machine_id = m.id
		  AND s.bucket_ts >= ?
		  AND s.bucket_ts < ?
		  AND s.sample_count > 0
		GROUP BY m.id
	` + upsertMetrics5mColumnsAndConflict

	if _, err := tx.ExecContext(ctx, query, bucketTS, bucketTS, bucketTS+Step1h); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("rollup metrics_1h bucket %d: %w", bucketTS, err)
	}

	if err := rollupPing(ctx, tx, "ping_5m", "ping_1h", Step1h, "", bucketTS, bucketTS+Step1h); err != nil {
		_ = tx.Rollback()
		return err
	}

	if err := upsertMetaTx(ctx, tx, MetaKeyRollup1h, strconv.FormatInt(bucketTS, 10), updatedAt); err != nil {
		_ = tx.Rollback()
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit metrics_1h bucket %d: %w", bucketTS, err)
	}
	return nil
}

// maybeEnqueueBackfillRecalc checks whether backfilled [minTS, maxTS] points fall into or before
// the persisted rollup_5m_last_bucket_ts / rollup_1h_last_bucket_ts watermarks and queues
// deduplicated bucket ranges for recalculation (data-model.md §3.2 item 4, ADR-0002 §3, AC-26).
func (s *Service) maybeEnqueueBackfillRecalc(ctx context.Context, machineID string, minTS, maxTS int64) {
	wm5m := s.getOrLoadWatermark(ctx, MetaKeyRollup5m, &s.watermark5m)
	wm1h := s.getOrLoadWatermark(ctx, MetaKeyRollup1h, &s.watermark1h)

	minB5m := AlignBucket(minTS, Step5m)
	maxB5m := AlignBucket(maxTS, Step5m)
	need5m := wm5m > 0 && minB5m <= wm5m

	minB1h := AlignBucket(minTS, Step1h)
	maxB1h := AlignBucket(maxTS, Step1h)
	need1h := wm1h > 0 && minB1h <= wm1h

	if !need5m && !need1h {
		return
	}

	s.dirtyMu.Lock()
	if need5m {
		end5m := min(maxB5m, wm5m)
		mergeBucketRange(s.dirty5m, machineID, minB5m, end5m)
	}
	if need1h {
		end1h := min(maxB1h, wm1h)
		mergeBucketRange(s.dirty1h, machineID, minB1h, end1h)
	}
	s.dirtyMu.Unlock()

	if s.isStarted() {
		select {
		case s.dirtyNotifyCh <- struct{}{}:
		default:
		}
		return
	}

	// When used in standalone unit tests without Start(ctx), flush synchronously so callers observe
	// updated 5m/1h rollups immediately.
	_ = s.FlushBackfillRollups(ctx)
}

func mergeBucketRange(m map[string]bucketRange, machineID string, minB, maxB int64) {
	if existing, ok := m[machineID]; ok {
		if minB < existing.minBucket {
			existing.minBucket = minB
		}
		if maxB > existing.maxBucket {
			existing.maxBucket = maxB
		}
		m[machineID] = existing
		return
	}
	m[machineID] = bucketRange{minBucket: minB, maxBucket: maxB}
}

func (s *Service) getOrLoadWatermark(ctx context.Context, key string, slot *atomic.Int64) int64 {
	if v := slot.Load(); v >= 0 {
		return v
	}
	wm, exists, err := s.readMetaInt64(ctx, key)
	if err != nil {
		return 0
	}
	if !exists {
		slot.Store(0)
		return 0
	}
	slot.Store(wm)
	return wm
}

// FlushBackfillRollups drains all queued dirty 5m and 1h bucket ranges and idempotently recalculates
// metrics_5m/ping_5m followed by metrics_1h/ping_1h (data-model.md §3.2 item 4).
func (s *Service) FlushBackfillRollups(ctx context.Context) error {
	s.recalcExecMu.Lock()
	defer s.recalcExecMu.Unlock()

	for {
		s.dirtyMu.Lock()
		if len(s.dirty5m) == 0 && len(s.dirty1h) == 0 {
			s.dirtyMu.Unlock()
			return nil
		}
		batch5m := make(map[string]bucketRange, len(s.dirty5m))
		for k, v := range s.dirty5m {
			batch5m[k] = v
		}
		clear(s.dirty5m)

		batch1h := make(map[string]bucketRange, len(s.dirty1h))
		for k, v := range s.dirty1h {
			batch1h[k] = v
		}
		clear(s.dirty1h)
		s.dirtyMu.Unlock()

		// Step 1: Recalculate affected 5m buckets first so 1h recalculation sees fresh 5m values.
		for mid, r := range batch5m {
			if err := s.recalcMachine5mRange(ctx, mid, r.minBucket, r.maxBucket); err != nil {
				s.requeueDirty(batch5m, batch1h)
				return err
			}
			delete(batch5m, mid)
		}

		// Step 2: Recalculate affected 1h buckets from metrics_5m.
		for mid, r := range batch1h {
			if err := s.recalcMachine1hRange(ctx, mid, r.minBucket, r.maxBucket); err != nil {
				s.requeueDirty(nil, batch1h)
				return err
			}
			delete(batch1h, mid)
		}
	}
}

func (s *Service) requeueDirty(rem5m, rem1h map[string]bucketRange) {
	s.dirtyMu.Lock()
	for mid, r := range rem5m {
		mergeBucketRange(s.dirty5m, mid, r.minBucket, r.maxBucket)
	}
	for mid, r := range rem1h {
		mergeBucketRange(s.dirty1h, mid, r.minBucket, r.maxBucket)
	}
	s.dirtyMu.Unlock()
}

func (s *Service) recalcMachine5mRange(ctx context.Context, machineID string, minBucket5m, maxBucket5m int64) error {
	query := `
		INSERT INTO metrics_5m (
			machine_id, bucket_ts, sample_count,
			cpu_pct, cpu_max_pct, load_1, load_5, load_15,
			mem_used_bytes, mem_total_bytes,
			swap_used_bytes, swap_total_bytes,
			disk_used_bytes, disk_total_bytes,
			disk_read_bps, disk_write_bps,
			net_rx_bps, net_rx_max_bps,
			net_tx_bps, net_tx_max_bps,
			tcp_conns, udp_conns, process_count
		)
		SELECT
			s.machine_id,
			(s.bucket_ts / 300) * 300,
			COUNT(*),
			AVG(s.cpu_pct),
			MAX(s.cpu_pct),
			AVG(s.load_1),
			AVG(s.load_5),
			AVG(s.load_15),
			CAST(ROUND(AVG(s.mem_used_bytes)) AS INTEGER),
			MAX(s.mem_total_bytes),
			CAST(ROUND(AVG(s.swap_used_bytes)) AS INTEGER),
			MAX(s.swap_total_bytes),
			CAST(ROUND(AVG(s.disk_used_bytes)) AS INTEGER),
			MAX(s.disk_total_bytes),
			CAST(ROUND(AVG(s.disk_read_bps)) AS INTEGER),
			CAST(ROUND(AVG(s.disk_write_bps)) AS INTEGER),
			CAST(ROUND(AVG(s.net_rx_bps)) AS INTEGER),
			MAX(s.net_rx_bps),
			CAST(ROUND(AVG(s.net_tx_bps)) AS INTEGER),
			MAX(s.net_tx_bps),
			CAST(ROUND(AVG(s.tcp_conns)) AS INTEGER),
			CAST(ROUND(AVG(s.udp_conns)) AS INTEGER),
			CAST(ROUND(AVG(s.process_count)) AS INTEGER)
		FROM machines m
		CROSS JOIN metrics_30s s
		WHERE m.id = ?
		  AND m.deleting = 0
		  AND s.machine_id = m.id
		  AND s.bucket_ts >= ?
		  AND s.bucket_ts < ?
		GROUP BY s.machine_id, (s.bucket_ts / 300) * 300
	` + upsertMetrics5mColumnsAndConflict

	_, err := s.store.Writer.ExecContext(ctx, query, machineID, minBucket5m, maxBucket5m+Step5m)
	if err != nil {
		return fmt.Errorf("recalculate metrics_5m [%d..%d] for %s: %w", minBucket5m, maxBucket5m, machineID, err)
	}
	return rollupPing(ctx, s.store.Writer, "ping_1m", "ping_5m", Step5m, machineID, minBucket5m, maxBucket5m+Step5m)
}

func (s *Service) recalcMachine1hRange(ctx context.Context, machineID string, minBucket1h, maxBucket1h int64) error {
	query := `
		INSERT INTO metrics_1h (
			machine_id, bucket_ts, sample_count,
			cpu_pct, cpu_max_pct, load_1, load_5, load_15,
			mem_used_bytes, mem_total_bytes,
			swap_used_bytes, swap_total_bytes,
			disk_used_bytes, disk_total_bytes,
			disk_read_bps, disk_write_bps,
			net_rx_bps, net_rx_max_bps,
			net_tx_bps, net_tx_max_bps,
			tcp_conns, udp_conns, process_count
		)
		SELECT
			s.machine_id,
			(s.bucket_ts / 3600) * 3600,
			SUM(s.sample_count),
			SUM(s.cpu_pct * s.sample_count) / SUM(s.sample_count),
			MAX(s.cpu_max_pct),
			SUM(s.load_1 * s.sample_count) / SUM(s.sample_count),
			SUM(s.load_5 * s.sample_count) / SUM(s.sample_count),
			SUM(s.load_15 * s.sample_count) / SUM(s.sample_count),
			CAST(ROUND(SUM(CAST(s.mem_used_bytes AS REAL) * s.sample_count) / SUM(s.sample_count)) AS INTEGER),
			MAX(s.mem_total_bytes),
			CAST(ROUND(SUM(CAST(s.swap_used_bytes AS REAL) * s.sample_count) / SUM(s.sample_count)) AS INTEGER),
			MAX(s.swap_total_bytes),
			CAST(ROUND(SUM(CAST(s.disk_used_bytes AS REAL) * s.sample_count) / SUM(s.sample_count)) AS INTEGER),
			MAX(s.disk_total_bytes),
			CAST(ROUND(SUM(CAST(s.disk_read_bps AS REAL) * s.sample_count) / SUM(s.sample_count)) AS INTEGER),
			CAST(ROUND(SUM(CAST(s.disk_write_bps AS REAL) * s.sample_count) / SUM(s.sample_count)) AS INTEGER),
			CAST(ROUND(SUM(CAST(s.net_rx_bps AS REAL) * s.sample_count) / SUM(s.sample_count)) AS INTEGER),
			MAX(s.net_rx_max_bps),
			CAST(ROUND(SUM(CAST(s.net_tx_bps AS REAL) * s.sample_count) / SUM(s.sample_count)) AS INTEGER),
			MAX(s.net_tx_max_bps),
			CAST(ROUND(SUM(CAST(s.tcp_conns AS REAL) * s.sample_count) / SUM(s.sample_count)) AS INTEGER),
			CAST(ROUND(SUM(CAST(s.udp_conns AS REAL) * s.sample_count) / SUM(s.sample_count)) AS INTEGER),
			CAST(ROUND(SUM(CAST(s.process_count AS REAL) * s.sample_count) / SUM(s.sample_count)) AS INTEGER)
		FROM machines m
		CROSS JOIN metrics_5m s
		WHERE m.id = ?
		  AND m.deleting = 0
		  AND s.machine_id = m.id
		  AND s.bucket_ts >= ?
		  AND s.bucket_ts < ?
		  AND s.sample_count > 0
		GROUP BY s.machine_id, (s.bucket_ts / 3600) * 3600
	` + upsertMetrics5mColumnsAndConflict

	_, err := s.store.Writer.ExecContext(ctx, query, machineID, minBucket1h, maxBucket1h+Step1h)
	if err != nil {
		return fmt.Errorf("recalculate metrics_1h [%d..%d] for %s: %w", minBucket1h, maxBucket1h, machineID, err)
	}
	return rollupPing(ctx, s.store.Writer, "ping_5m", "ping_1h", Step1h, machineID, minBucket1h, maxBucket1h+Step1h)
}

func (s *Service) readMetaInt64(ctx context.Context, key string) (int64, bool, error) {
	var raw string
	err := s.store.Reader.QueryRowContext(ctx, "SELECT value FROM system_meta WHERE key = ?", key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read system_meta %q: %w", key, err)
	}
	val, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("parse system_meta %q=%q: %w", key, raw, err)
	}
	return val, true, nil
}

func (s *Service) writeMetaInt64(ctx context.Context, key string, val, updatedAt int64) error {
	_, err := s.store.Writer.ExecContext(
		ctx,
		`INSERT INTO system_meta (key, value, updated_at)
		 VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, strconv.FormatInt(val, 10), updatedAt,
	)
	if err != nil {
		return fmt.Errorf("write system_meta %q: %w", key, err)
	}
	return nil
}

func upsertMetaTx(ctx context.Context, tx *sql.Tx, key, value string, updatedAt int64) error {
	_, err := tx.ExecContext(
		ctx,
		`INSERT INTO system_meta (key, value, updated_at)
		 VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, updatedAt,
	)
	if err != nil {
		return fmt.Errorf("upsert system_meta %q: %w", key, err)
	}
	return nil
}

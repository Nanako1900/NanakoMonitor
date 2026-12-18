package history

import (
	"context"
	"fmt"
	"runtime"
	"time"
)

// RetentionCleanupStats summarizes the row counts purged across all time-series and session tables.
type RetentionCleanupStats struct {
	Metrics30s int64
	Metrics5m  int64
	Metrics1h  int64
	Ping1m     int64
	Ping5m     int64
	Ping1h     int64
	Sessions   int64
}

// TotalDeleted returns the total number of expired rows deleted across all tables.
func (r RetentionCleanupStats) TotalDeleted() int64 {
	return r.Metrics30s + r.Metrics5m + r.Metrics1h + r.Ping1m + r.Ping5m + r.Ping1h + r.Sessions
}

// RunRetentionCleanup deletes expired time-series rows across all 6 WITHOUT ROWID tables
// (7d for 30s/1m, 90d for 5m, 730d for 1h) using primary-key-prefix batched transactions
// (<= DeleteBatchSize rows per write transaction), plus expired sessions
// (docs/contracts/data-model.md §3.3, ADR-0002 §4, AC-28).
func (s *Service) RunRetentionCleanup(ctx context.Context, now time.Time) (RetentionCleanupStats, error) {
	nowUnix := now.UTC().Unix()
	cutoff7d := nowUnix - Retention30sSec
	cutoff90d := nowUnix - Retention5mSec
	cutoff2y := nowUnix - Retention1hSec

	batchSize := s.cfg.DeleteBatchSize
	if batchSize <= 0 {
		batchSize = defaultDeleteBatchSize
	}

	machineIDs, err := s.listAllMachineIDs(ctx)
	if err != nil {
		return RetentionCleanupStats{}, err
	}
	targetIDs, err := s.listAllTargetIDs(ctx)
	if err != nil {
		return RetentionCleanupStats{}, err
	}

	var stats RetentionCleanupStats

	// 1. Clean metrics_30s (7d), metrics_5m (90d), metrics_1h (730d) by PK prefix (machine_id, bucket_ts).
	type tierSpec struct {
		table  string
		cutoff int64
		dst    *int64
	}
	metricsTiers := []tierSpec{
		{table: "metrics_30s", cutoff: cutoff7d, dst: &stats.Metrics30s},
		{table: "metrics_5m", cutoff: cutoff90d, dst: &stats.Metrics5m},
		{table: "metrics_1h", cutoff: cutoff2y, dst: &stats.Metrics1h},
	}
	for _, tier := range metricsTiers {
		n, cErr := s.cleanMetricsTableByMachine(ctx, tier.table, machineIDs, tier.cutoff, batchSize)
		if cErr != nil {
			return stats, cErr
		}
		*tier.dst = n
	}

	// 2. Clean ping_1m (7d), ping_5m (90d), ping_1h (730d) by PK prefix (machine_id, target_id, bucket_ts).
	pingTiers := []tierSpec{
		{table: "ping_1m", cutoff: cutoff7d, dst: &stats.Ping1m},
		{table: "ping_5m", cutoff: cutoff90d, dst: &stats.Ping5m},
		{table: "ping_1h", cutoff: cutoff2y, dst: &stats.Ping1h},
	}
	for _, tier := range pingTiers {
		n, cErr := s.cleanPingTableByMachineTarget(ctx, tier.table, machineIDs, targetIDs, tier.cutoff, batchSize)
		if cErr != nil {
			return stats, cErr
		}
		*tier.dst = n
	}

	// 3. Clean expired admin sessions (expires_at < nowUnix, hits idx_sessions_expires_at).
	res, err := s.store.Writer.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at < ?", nowUnix)
	if err != nil {
		return stats, fmt.Errorf("clean expired sessions: %w", err)
	}
	if affected, aErr := res.RowsAffected(); aErr == nil {
		stats.Sessions = affected
	}

	return stats, nil
}

func (s *Service) cleanMetricsTableByMachine(ctx context.Context, table string, machineIDs []string, cutoff int64, batchSize int) (int64, error) {
	if len(machineIDs) == 0 {
		return 0, nil
	}
	query := fmt.Sprintf(
		`DELETE FROM %s
		 WHERE machine_id = ?
		   AND bucket_ts IN (
		       SELECT bucket_ts FROM %s
		       WHERE machine_id = ? AND bucket_ts < ?
		       ORDER BY bucket_ts ASC
		       LIMIT ?
		   )`,
		table, table,
	)

	var total int64
	for _, mid := range machineIDs {
		for {
			if err := ctx.Err(); err != nil {
				return total, err
			}
			res, err := s.store.Writer.ExecContext(ctx, query, mid, mid, cutoff, batchSize)
			if err != nil {
				return total, fmt.Errorf("retention cleanup %s for machine %s: %w", table, mid, err)
			}
			affected, _ := res.RowsAffected()
			total += affected
			if affected < int64(batchSize) {
				break
			}
			// Briefly yield between batches so concurrent real-time writes are never starved (ADR-0002 §4).
			runtime.Gosched()
		}
	}
	return total, nil
}

func (s *Service) cleanPingTableByMachineTarget(ctx context.Context, table string, machineIDs, targetIDs []string, cutoff int64, batchSize int) (int64, error) {
	if len(machineIDs) == 0 || len(targetIDs) == 0 {
		return 0, nil
	}
	query := fmt.Sprintf(
		`DELETE FROM %s
		 WHERE machine_id = ? AND target_id = ?
		   AND bucket_ts IN (
		       SELECT bucket_ts FROM %s
		       WHERE machine_id = ? AND target_id = ? AND bucket_ts < ?
		       ORDER BY bucket_ts ASC
		       LIMIT ?
		   )`,
		table, table,
	)

	var total int64
	for _, mid := range machineIDs {
		for _, tid := range targetIDs {
			for {
				if err := ctx.Err(); err != nil {
					return total, err
				}
				res, err := s.store.Writer.ExecContext(ctx, query, mid, tid, mid, tid, cutoff, batchSize)
				if err != nil {
					return total, fmt.Errorf("retention cleanup %s for (%s, %s): %w", table, mid, tid, err)
				}
				affected, _ := res.RowsAffected()
				total += affected
				if affected < int64(batchSize) {
					break
				}
				runtime.Gosched()
			}
		}
	}
	return total, nil
}

func (s *Service) listAllMachineIDs(ctx context.Context) ([]string, error) {
	rows, err := s.store.Reader.QueryContext(ctx, "SELECT id FROM machines")
	if err != nil {
		return nil, fmt.Errorf("query all machine ids: %w", err)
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

func (s *Service) listAllTargetIDs(ctx context.Context) ([]string, error) {
	rows, err := s.store.Reader.QueryContext(ctx, "SELECT id FROM ping_targets")
	if err != nil {
		return nil, fmt.Errorf("query all ping_target ids: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan ping_target id: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

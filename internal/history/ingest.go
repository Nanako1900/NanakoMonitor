package history

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"

	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

// IngestMetricsBatch validates, deduplicates, and persists an inbound Agent metrics_batch frame
// into metrics_30s, returning the count of newly inserted points for the ack payload
// (docs/contracts/agent-ws-protocol.md §3.3, §4.3, §5; AC-26, AC-27).
//
// When a database write error occurs, IngestMetricsBatch returns a non-nil error so the caller
// closes the Agent WebSocket connection without sending ack, prompting the Agent to retransmit
// from its 60-minute ring buffer after reconnecting.
func (s *Service) IngestMetricsBatch(ctx context.Context, machineID string, batch protocol.MetricsBatchPayload) (int, error) {
	if machineID == "" {
		return 0, errors.New("history: machineID must not be empty")
	}

	if faultFn := s.getTestFaultInjectIngest(); faultFn != nil {
		if err := faultFn(machineID, batch); err != nil {
			return 0, err
		}
	}

	if len(batch.Points) == 0 {
		return 0, nil
	}

	nowUnix := s.cfg.Now().UTC().Unix()
	minAllowedTS := nowUnix - Retention30sSec
	maxAllowedTS := nowUnix + MaxFutureSkewSec

	valid := make([]protocol.MetricsPoint, 0, len(batch.Points))
	var minValidTS, maxValidTS int64
	for _, pt := range batch.Points {
		// Per agent-ws-protocol.md §3.3 & §5 item 3:
		// Reject points that violate 30s bucket alignment, are >120s ahead of server time,
		// or are older than the 7-day raw retention window; skip them in ack without blocking valid points.
		if pt.BucketTS <= 0 || pt.BucketTS%Step30s != 0 || pt.BucketTS < minAllowedTS || pt.BucketTS > maxAllowedTS {
			s.logger.DebugContext(ctx, "skipping out-of-window or unaligned metrics_batch point",
				slog.String("machine_id", machineID),
				slog.String("batch_id", batch.BatchID),
				slog.Int64("bucket_ts", pt.BucketTS),
				slog.Int64("server_now", nowUnix),
			)
			continue
		}
		if !isFiniteMetricsPoint(pt) {
			s.logger.DebugContext(ctx, "skipping non-finite metrics_batch point",
				slog.String("machine_id", machineID),
				slog.Int64("bucket_ts", pt.BucketTS),
			)
			continue
		}

		clean := clampMetricsPoint(pt)
		if len(valid) == 0 || clean.BucketTS < minValidTS {
			minValidTS = clean.BucketTS
		}
		if len(valid) == 0 || clean.BucketTS > maxValidTS {
			maxValidTS = clean.BucketTS
		}
		valid = append(valid, clean)
	}

	if len(valid) == 0 {
		return 0, nil
	}

	tx, err := s.store.Writer.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin metrics_batch tx: %w", err)
	}

	// Verify the machine still exists and is not tombstoned (deleting = 0) inside the writer tx
	// so concurrent machine deletion can never hit foreign-key races or leave orphan rows.
	var deletingInt int
	if err := tx.QueryRowContext(ctx, "SELECT deleting FROM machines WHERE id = ?", machineID).Scan(&deletingInt); err != nil {
		_ = tx.Rollback()
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrMachineNotFound
		}
		return 0, fmt.Errorf("verify machine %s for metrics_batch: %w", machineID, err)
	}
	if deletingInt != 0 {
		_ = tx.Rollback()
		return 0, ErrMachineNotFound
	}

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO metrics_30s (
			machine_id, bucket_ts,
			cpu_pct, load_1, load_5, load_15,
			mem_used_bytes, mem_total_bytes,
			swap_used_bytes, swap_total_bytes,
			disk_used_bytes, disk_total_bytes,
			disk_read_bps, disk_write_bps,
			net_rx_bps, net_tx_bps,
			tcp_conns, udp_conns, process_count
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(machine_id, bucket_ts) DO NOTHING
	`)
	if err != nil {
		_ = tx.Rollback()
		return 0, fmt.Errorf("prepare metrics_30s insert: %w", err)
	}
	defer func() { _ = stmt.Close() }()

	accepted := 0
	for _, pt := range valid {
		res, execErr := stmt.ExecContext(
			ctx,
			machineID, pt.BucketTS,
			pt.CPUPct, pt.Load1, pt.Load5, pt.Load15,
			pt.MemUsedBytes, pt.MemTotalBytes,
			pt.SwapUsedBytes, pt.SwapTotalBytes,
			pt.DiskUsedBytes, pt.DiskTotalBytes,
			pt.DiskReadBPS, pt.DiskWriteBPS,
			pt.NetRxBPS, pt.NetTxBPS,
			pt.TCPConns, pt.UDPConns, pt.ProcessCount,
		)
		if execErr != nil {
			_ = stmt.Close()
			_ = tx.Rollback()
			return 0, fmt.Errorf("insert metrics_30s point %d: %w", pt.BucketTS, execErr)
		}
		if rows, rErr := res.RowsAffected(); rErr == nil && rows > 0 {
			accepted += int(rows)
		}
	}

	if err := stmt.Close(); err != nil {
		_ = tx.Rollback()
		return 0, fmt.Errorf("close metrics_30s stmt: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit metrics_batch: %w", err)
	}

	// Outside the write transaction: check if backfilled points touch already-rolled-up 5m/1h buckets
	// and schedule idempotent recalculation (data-model.md §3.2 item 4).
	s.maybeEnqueueBackfillRecalc(ctx, machineID, minValidTS, maxValidTS)

	return accepted, nil
}

func isFiniteMetricsPoint(pt protocol.MetricsPoint) bool {
	return !math.IsNaN(pt.CPUPct) && !math.IsInf(pt.CPUPct, 0) &&
		!math.IsNaN(pt.Load1) && !math.IsInf(pt.Load1, 0) &&
		!math.IsNaN(pt.Load5) && !math.IsInf(pt.Load5, 0) &&
		!math.IsNaN(pt.Load15) && !math.IsInf(pt.Load15, 0)
}

func clampMetricsPoint(pt protocol.MetricsPoint) protocol.MetricsPoint {
	if pt.CPUPct < 0 {
		pt.CPUPct = 0
	} else if pt.CPUPct > 100 {
		pt.CPUPct = 100
	}
	pt.Load1 = max(0, pt.Load1)
	pt.Load5 = max(0, pt.Load5)
	pt.Load15 = max(0, pt.Load15)
	pt.MemUsedBytes = max(0, pt.MemUsedBytes)
	pt.MemTotalBytes = max(0, pt.MemTotalBytes)
	pt.SwapUsedBytes = max(0, pt.SwapUsedBytes)
	pt.SwapTotalBytes = max(0, pt.SwapTotalBytes)
	pt.DiskUsedBytes = max(0, pt.DiskUsedBytes)
	pt.DiskTotalBytes = max(0, pt.DiskTotalBytes)
	pt.DiskReadBPS = max(0, pt.DiskReadBPS)
	pt.DiskWriteBPS = max(0, pt.DiskWriteBPS)
	pt.NetRxBPS = max(0, pt.NetRxBPS)
	pt.NetTxBPS = max(0, pt.NetTxBPS)
	pt.TCPConns = max(0, pt.TCPConns)
	pt.UDPConns = max(0, pt.UDPConns)
	pt.ProcessCount = max(0, pt.ProcessCount)
	return pt
}

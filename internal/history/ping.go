package history

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"

	"github.com/Nanako1900/NanakoMonitor/internal/machines"
	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

const (
	// Bounds on Agent-supplied ping records. An Agent sends 60 probes a minute with a 1 s timeout; anything
	// far outside that is bogus, and unbounded values could overflow the SUMs shared by every machine's rollup.
	maxPingSentCount = 600
	maxPingRTTMs     = 60_000
)

// IngestPingBatch persists an inbound ping_batch into ping_1m and returns the number of new rows for the
// ack (agent-ws-protocol.md §3.4, §5). Invalid records and records of deleted targets are skipped so they
// cannot block the Agent's backfill queue. On error the caller must close the connection without acking.
func (s *Service) IngestPingBatch(ctx context.Context, machineID string, batch protocol.PingBatchPayload) (int, error) {
	nowUnix := s.cfg.Now().UTC().Unix()
	valid := make([]protocol.PingRecord, 0, len(batch.Records))
	for _, rec := range batch.Records {
		if rec.BucketTS < nowUnix-Retention30sSec || rec.BucketTS > nowUnix+MaxFutureSkewSec || !normalizePingRecord(&rec) {
			s.logger.DebugContext(ctx, "skipping invalid ping record",
				slog.String("machine_id", machineID),
				slog.String("target_id", rec.TargetID),
				slog.Int64("bucket_ts", rec.BucketTS),
			)
			continue
		}
		valid = append(valid, rec)
	}
	if len(valid) == 0 {
		return 0, nil
	}

	tx, err := s.store.Writer.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin ping_batch tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var one int
	err = tx.QueryRowContext(ctx, "SELECT 1 FROM machines WHERE id = ? AND deleting = 0", machineID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrMachineNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("verify machine %s for ping_batch: %w", machineID, err)
	}

	// Selecting from ping_targets drops records whose target was deleted while the Agent was offline.
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO ping_1m (
			machine_id, target_id, bucket_ts, sent_count, loss_count, loss_rate,
			min_rtt_ms, avg_rtt_ms, max_rtt_ms, jitter_ms
		)
		SELECT ?, id, ?, ?, ?, ?, ?, ?, ?, ? FROM ping_targets WHERE id = ? AND deleting = 0
		ON CONFLICT(machine_id, target_id, bucket_ts) DO NOTHING
	`)
	if err != nil {
		return 0, fmt.Errorf("prepare ping_1m insert: %w", err)
	}
	defer func() { _ = stmt.Close() }()

	accepted := 0
	minTS, maxTS := valid[0].BucketTS, valid[0].BucketTS
	for _, rec := range valid {
		res, err := stmt.ExecContext(ctx,
			machineID, rec.BucketTS, rec.SentCount, rec.LossCount, rec.LossRate,
			rec.MinRTTMs, rec.AvgRTTMs, rec.MaxRTTMs, rec.JitterMs, rec.TargetID,
		)
		if err != nil {
			return 0, fmt.Errorf("insert ping_1m record %d: %w", rec.BucketTS, err)
		}
		if n, err := res.RowsAffected(); err == nil {
			accepted += int(n)
		}
		minTS, maxTS = min(minTS, rec.BucketTS), max(maxTS, rec.BucketTS)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit ping_batch: %w", err)
	}

	s.maybeEnqueueBackfillRecalc(ctx, machineID, minTS, maxTS)
	return accepted, nil
}

// normalizePingRecord checks one record and derives the fields that follow from its counts: loss_rate, and
// NULL latencies at 100% loss (AC-36).
func normalizePingRecord(rec *protocol.PingRecord) bool {
	if rec.BucketTS <= 0 || rec.BucketTS%Step1m != 0 ||
		rec.SentCount < 1 || rec.SentCount > maxPingSentCount ||
		rec.LossCount < 0 || rec.LossCount > rec.SentCount {
		return false
	}
	rec.LossRate = round2(float64(rec.LossCount) * 100 / float64(rec.SentCount))
	if rec.LossCount == rec.SentCount {
		rec.MinRTTMs, rec.AvgRTTMs, rec.MaxRTTMs, rec.JitterMs = nil, nil, nil, nil
		return true
	}
	for _, v := range []*float64{rec.MinRTTMs, rec.AvgRTTMs, rec.MaxRTTMs, rec.JitterMs} {
		if v == nil || !(*v >= 0 && *v <= maxPingRTTMs) { // the negated form also rejects NaN
			return false
		}
	}
	return true
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// rollupPing aggregates src rows in [from, toExclusive) into stepSec buckets of dst, for one machine or for
// all of them when machineID is empty (data-model.md §3.2 item 3). Latencies are weighted by received
// packets and stay NULL when nothing was received.
func rollupPing(ctx context.Context, db execer, src, dst string, stepSec int64, machineID string, from, toExclusive int64) error {
	// CROSS JOIN fixes the join order so each lookup hits the (machine_id, target_id, bucket_ts) key prefix.
	query := fmt.Sprintf(`
		INSERT INTO %[2]s (
			machine_id, target_id, bucket_ts, sent_count, loss_count, loss_rate,
			min_rtt_ms, avg_rtt_ms, max_rtt_ms, jitter_ms
		)
		SELECT
			m.id, pt.id, (p.bucket_ts / %[3]d) * %[3]d,
			SUM(p.sent_count),
			SUM(p.loss_count),
			ROUND(SUM(p.loss_count) * 100.0 / SUM(p.sent_count), 2),
			MIN(p.min_rtt_ms),
			SUM(p.avg_rtt_ms * (p.sent_count - p.loss_count)) / NULLIF(SUM(p.sent_count - p.loss_count), 0),
			MAX(p.max_rtt_ms),
			SUM(p.jitter_ms * (p.sent_count - p.loss_count)) / NULLIF(SUM(p.sent_count - p.loss_count), 0)
		FROM machines m
		CROSS JOIN ping_targets pt
		CROSS JOIN %[1]s p
		WHERE m.deleting = 0 AND (? = '' OR m.id = ?)
		  AND pt.deleting = 0
		  AND p.machine_id = m.id AND p.target_id = pt.id
		  AND p.bucket_ts >= ? AND p.bucket_ts < ?
		GROUP BY m.id, pt.id, (p.bucket_ts / %[3]d) * %[3]d
		ON CONFLICT(machine_id, target_id, bucket_ts) DO UPDATE SET
			sent_count = excluded.sent_count,
			loss_count = excluded.loss_count,
			loss_rate  = excluded.loss_rate,
			min_rtt_ms = excluded.min_rtt_ms,
			avg_rtt_ms = excluded.avg_rtt_ms,
			max_rtt_ms = excluded.max_rtt_ms,
			jitter_ms  = excluded.jitter_ms
	`, src, dst, stepSec)
	if _, err := db.ExecContext(ctx, query, machineID, machineID, from, toExclusive); err != nil {
		return fmt.Errorf("rollup %s [%d..%d): %w", dst, from, toExclusive, err)
	}
	return nil
}

// PingColumnarSeries matches components.schemas.PingColumnarSeries in openapi.yaml. Empty arrays serialize
// as [] and latencies are null at 100% loss.
type PingColumnarSeries struct {
	Timestamps []int64    `json:"timestamps"`
	SentCount  []int      `json:"sent_count"`
	LossCount  []int      `json:"loss_count"`
	LossRate   []float64  `json:"loss_rate"`
	MinRTTMs   []*float64 `json:"min_rtt_ms"`
	AvgRTTMs   []*float64 `json:"avg_rtt_ms"`
	MaxRTTMs   []*float64 `json:"max_rtt_ms"`
	JitterMs   []*float64 `json:"jitter_ms"`
}

// TargetPingHistory matches components.schemas.TargetPingHistory; it carries no target address (AC-40).
type TargetPingHistory struct {
	TargetID  string             `json:"target_id"`
	Name      string             `json:"name"`
	Type      string             `json:"type"`
	SortOrder int                `json:"sort_order"`
	Series    PingColumnarSeries `json:"series"`
}

// PingHistoryResponse matches components.schemas.PingHistoryResponse in openapi.yaml.
type PingHistoryResponse struct {
	MachineID   string              `json:"machine_id"`
	Range       string              `json:"range"`
	StepSeconds int64               `json:"step_seconds"`
	FromTS      int64               `json:"from_ts"`
	ToTS        int64               `json:"to_ts"`
	Targets     []TargetPingHistory `json:"targets"`
}

// QueryPingHistory returns the series of every target that applies to the machine, or only targetID when it
// is set. Targets without data keep an empty series. Like metrics, the interval is (from_ts, to_ts].
func (s *Service) QueryPingHistory(ctx context.Context, machineID, rawRange, targetID string, publicOnly bool) (PingHistoryResponse, error) {
	spec, err := ParseRange(rawRange)
	if err != nil {
		return PingHistoryResponse{}, err
	}
	if err := s.verifyMachineVisible(ctx, machineID, publicOnly); err != nil {
		return PingHistoryResponse{}, err
	}
	targets, err := machines.QueryEffectivePublicPingTargets(ctx, s.store.Reader, machineID)
	if err != nil {
		return PingHistoryResponse{}, err
	}

	toTS := AlignBucket(s.cfg.Now().UTC().Unix(), spec.PingStepSec)
	resp := PingHistoryResponse{
		MachineID:   machineID,
		Range:       spec.Range,
		StepSeconds: spec.PingStepSec,
		FromTS:      toTS - spec.SpanSec,
		ToTS:        toTS,
		Targets:     []TargetPingHistory{},
	}
	for _, t := range targets {
		if targetID != "" && t.ID != targetID {
			continue
		}
		series, err := s.queryPingSeries(ctx, spec.PingTable, machineID, t.ID, resp.FromTS, resp.ToTS)
		if err != nil {
			return PingHistoryResponse{}, err
		}
		resp.Targets = append(resp.Targets, TargetPingHistory{
			TargetID: t.ID, Name: t.Name, Type: t.Type, SortOrder: t.SortOrder, Series: series,
		})
	}
	return resp, nil
}

func (s *Service) queryPingSeries(ctx context.Context, table, machineID, targetID string, fromTS, toTS int64) (PingColumnarSeries, error) {
	out := PingColumnarSeries{
		Timestamps: []int64{}, SentCount: []int{}, LossCount: []int{}, LossRate: []float64{},
		MinRTTMs: []*float64{}, AvgRTTMs: []*float64{}, MaxRTTMs: []*float64{}, JitterMs: []*float64{},
	}
	rows, err := s.store.Reader.QueryContext(ctx, fmt.Sprintf(
		`SELECT bucket_ts, sent_count, loss_count, loss_rate, min_rtt_ms, avg_rtt_ms, max_rtt_ms, jitter_ms
		 FROM %s
		 WHERE machine_id = ? AND target_id = ? AND bucket_ts > ? AND bucket_ts <= ?
		 ORDER BY bucket_ts ASC`, table),
		machineID, targetID, fromTS, toTS,
	)
	if err != nil {
		return out, fmt.Errorf("query %s history: %w", table, err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var ts int64
		var sent, loss int
		var rate float64
		var minMs, avgMs, maxMs, jitterMs *float64
		if err := rows.Scan(&ts, &sent, &loss, &rate, &minMs, &avgMs, &maxMs, &jitterMs); err != nil {
			return out, fmt.Errorf("scan %s row: %w", table, err)
		}
		// Weighted averages have long decimals; 2 digits match the raw data and keep long ranges small.
		for _, v := range []*float64{minMs, avgMs, maxMs, jitterMs} {
			if v != nil {
				*v = round2(*v)
			}
		}
		out.Timestamps = append(out.Timestamps, ts)
		out.SentCount = append(out.SentCount, sent)
		out.LossCount = append(out.LossCount, loss)
		out.LossRate = append(out.LossRate, rate)
		out.MinRTTMs = append(out.MinRTTMs, minMs)
		out.AvgRTTMs = append(out.AvgRTTMs, avgMs)
		out.MaxRTTMs = append(out.MaxRTTMs, maxMs)
		out.JitterMs = append(out.JitterMs, jitterMs)
	}
	return out, rows.Err()
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

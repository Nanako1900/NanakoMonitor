package history_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nanako1900/NanakoMonitor/internal/agent"
	"github.com/Nanako1900/NanakoMonitor/internal/auth"
	"github.com/Nanako1900/NanakoMonitor/internal/db"
	"github.com/Nanako1900/NanakoMonitor/internal/history"
	"github.com/Nanako1900/NanakoMonitor/internal/machines"
	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
	"github.com/Nanako1900/NanakoMonitor/internal/server"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func openTestStore(t *testing.T) (*db.Store, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := db.Open(context.Background(), dir)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() {
		_ = store.Close()
	})
	return store, dir
}

func insertTestMachine(t *testing.T, store *db.Store, id, name string, isPublic, deleting bool, nowUnix int64) {
	t.Helper()
	sum := sha256.Sum256([]byte("key-" + id))
	keyHash := hex.EncodeToString(sum[:])
	pubInt := 0
	if isPublic {
		pubInt = 1
	}
	delInt := 0
	if deleting {
		delInt = 1
	}
	_, err := store.Writer.ExecContext(
		context.Background(),
		`INSERT INTO machines (
			id, name, key_hash, is_public, deleting, sort_order,
			key_rotated_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, 1, ?, ?, ?)`,
		id, name, keyHash, pubInt, delInt, nowUnix, nowUnix, nowUnix,
	)
	if err != nil {
		t.Fatalf("insertTestMachine %s: %v", id, err)
	}
}

func samplePoint(bucketTS int64, cpu float64, netRx, netTx int64) protocol.MetricsPoint {
	return protocol.MetricsPoint{
		BucketTS:       bucketTS,
		CPUPct:         cpu,
		Load1:          1.25,
		Load5:          1.10,
		Load15:         0.95,
		MemUsedBytes:   2 * 1024 * 1024 * 1024,
		MemTotalBytes:  4 * 1024 * 1024 * 1024,
		SwapUsedBytes:  64 * 1024 * 1024,
		SwapTotalBytes: 1024 * 1024 * 1024,
		DiskUsedBytes:  16 * 1024 * 1024 * 1024,
		DiskTotalBytes: 64 * 1024 * 1024 * 1024,
		DiskReadBPS:    40960,
		DiskWriteBPS:   81920,
		NetRxBPS:       netRx,
		NetTxBPS:       netTx,
		TCPConns:       120,
		UDPConns:       15,
		ProcessCount:   140,
	}
}

func TestIngestMetricsBatch_IdempotencyValidationAndTombstone(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()

	baseTime := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC) // 1797584400 (% 3600 == 0)
	baseUnix := baseTime.Unix()

	insertTestMachine(t, store, "m-active", "东京-01", true, false, baseUnix)
	insertTestMachine(t, store, "m-deleting", "删除中-02", true, true, baseUnix)

	svc, err := history.NewService(history.Config{
		Now: func() time.Time { return baseTime },
	}, store, discardLogger())
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	// Mix valid points with invalid points (> now+120, < now-7d, and unaligned bucket_ts % 30 != 0).
	batch := protocol.MetricsBatchPayload{
		BatchID: "m-1",
		Points: []protocol.MetricsPoint{
			samplePoint(baseUnix-60, 25.5, 1000, 500),                     // valid
			samplePoint(baseUnix-30, 40.0, 2000, 900),                     // valid
			samplePoint(baseUnix-17, 50.0, 3000, 1000),                    // unaligned (% 30 != 0) -> skipped
			samplePoint(baseUnix+150, 50.0, 3000, 1000),                   // > now + 120 -> skipped
			samplePoint(baseUnix-history.Retention30sSec-30, 10, 100, 50), // < now - 7d -> skipped
		},
	}

	accepted, err := svc.IngestMetricsBatch(ctx, "m-active", batch)
	if err != nil {
		t.Fatalf("IngestMetricsBatch: %v", err)
	}
	if accepted != 2 {
		t.Fatalf("accepted = %d, want 2", accepted)
	}

	// Re-sending the same bucket_ts with modified values must be idempotently ignored (ON CONFLICT DO NOTHING).
	dupBatch := protocol.MetricsBatchPayload{
		BatchID: "m-1-retry",
		Points: []protocol.MetricsPoint{
			samplePoint(baseUnix-60, 99.9, 999999, 999999),
			samplePoint(baseUnix, 30.0, 1500, 700),
		},
	}
	accepted2, err := svc.IngestMetricsBatch(ctx, "m-active", dupBatch)
	if err != nil {
		t.Fatalf("IngestMetricsBatch retry: %v", err)
	}
	if accepted2 != 1 {
		t.Fatalf("accepted on partial duplicate retry = %d, want 1", accepted2)
	}

	var storedCPU float64
	if err := store.Reader.QueryRowContext(ctx,
		"SELECT cpu_pct FROM metrics_30s WHERE machine_id = ? AND bucket_ts = ?",
		"m-active", baseUnix-60,
	).Scan(&storedCPU); err != nil {
		t.Fatalf("query stored point: %v", err)
	}
	if math.Abs(storedCPU-25.5) > 0.001 {
		t.Fatalf("stored cpu_pct = %v, want original 25.5 (must not overwrite on conflict)", storedCPU)
	}

	// Tombstoned (deleting = 1) or unknown machine must be rejected without writing orphan rows.
	if _, err := svc.IngestMetricsBatch(ctx, "m-deleting", dupBatch); !errors.Is(err, history.ErrMachineNotFound) {
		t.Fatalf("tombstoned machine error = %v, want ErrMachineNotFound", err)
	}
	if _, err := svc.IngestMetricsBatch(ctx, "m-unknown", dupBatch); !errors.Is(err, history.ErrMachineNotFound) {
		t.Fatalf("unknown machine error = %v, want ErrMachineNotFound", err)
	}
}

func TestRollup_5mAnd1h_QueryPlanStartupCatchUpAndBackfillRecalc(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()

	// Choose T0 = 2026-12-18 08:00:00 UTC (aligned to 3600s).
	t0 := time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)
	t0Unix := t0.Unix()
	nowMu := sync.Mutex{}
	currNow := t0.Add(1*time.Hour + 10*time.Minute) // 09:10:00 UTC

	insertTestMachine(t, store, "m-rollup", "法兰克福-01", true, false, t0Unix)

	// Verify EXPLAIN QUERY PLAN uses PRIMARY KEY search on metrics_30s (never full-table SCAN metrics_30s).
	planRows, err := store.Reader.QueryContext(ctx, `
		EXPLAIN QUERY PLAN
		SELECT m.id, COUNT(*)
		FROM machines m
		CROSS JOIN metrics_30s s
		WHERE m.deleting = 0
		  AND s.machine_id = m.id
		  AND s.bucket_ts >= ?
		  AND s.bucket_ts < ?
		GROUP BY m.id
	`, t0Unix, t0Unix+300)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN: %v", err)
	}
	var planDetails []string
	for planRows.Next() {
		var id, parent, notused int
		var detail string
		if err := planRows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatalf("scan plan: %v", err)
		}
		planDetails = append(planDetails, detail)
	}
	_ = planRows.Close()
	joinedPlan := strings.Join(planDetails, " | ")
	if !strings.Contains(joinedPlan, "SEARCH s USING PRIMARY KEY") {
		t.Fatalf("expected rollup query to use PRIMARY KEY search on metrics_30s, got plan: %s", joinedPlan)
	}

	svc, err := history.NewService(history.Config{
		Now: func() time.Time {
			nowMu.Lock()
			defer nowMu.Unlock()
			return currNow
		},
		RecalcDebounce: 15 * time.Millisecond,
	}, store, discardLogger())
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	// Populate two 5m buckets inside [08:00, 09:00):
	// Bucket 08:00 (2 points: cpu 20 & 40 -> avg 30, max 40; net_rx 1000 & 3000 -> avg 2000, max 3000)
	// Bucket 08:05 (4 points: cpu 60 each -> avg 60, max 60; net_rx 5000 each -> avg 5000, max 5000)
	// Weighted 1h [08:00, 09:00) across 6 samples:
	// cpu_pct = (30*2 + 60*4) / 6 = 300 / 6 = 50.0, cpu_max_pct = 60.0
	// net_rx_bps = (2000*2 + 5000*4) / 6 = 24000 / 6 = 4000, net_rx_max_bps = 5000
	initPoints := []protocol.MetricsPoint{
		samplePoint(t0Unix+0, 20.0, 1000, 500),
		samplePoint(t0Unix+30, 40.0, 3000, 700),
		samplePoint(t0Unix+300, 60.0, 5000, 900),
		samplePoint(t0Unix+330, 60.0, 5000, 900),
		samplePoint(t0Unix+360, 60.0, 5000, 900),
		samplePoint(t0Unix+390, 60.0, 5000, 900),
	}
	if _, err := svc.IngestMetricsBatch(ctx, "m-rollup", protocol.MetricsBatchPayload{
		BatchID: "init",
		Points:  initPoints,
	}); err != nil {
		t.Fatalf("IngestMetricsBatch init: %v", err)
	}

	// Start service (runs startup rollup catch-up synchronously).
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := svc.Start(runCtx); err != nil {
		t.Fatalf("svc.Start: %v", err)
	}
	defer svc.Close()

	// Verify system_meta watermarks advanced to latest closed buckets at 09:10:00 (5m -> 09:05:00, 1h -> 08:00:00).
	var wm5mStr, wm1hStr string
	if err := store.Reader.QueryRowContext(ctx, "SELECT value FROM system_meta WHERE key = ?", history.MetaKeyRollup5m).Scan(&wm5mStr); err != nil {
		t.Fatalf("read rollup_5m watermark: %v", err)
	}
	if err := store.Reader.QueryRowContext(ctx, "SELECT value FROM system_meta WHERE key = ?", history.MetaKeyRollup1h).Scan(&wm1hStr); err != nil {
		t.Fatalf("read rollup_1h watermark: %v", err)
	}
	if wm5mStr != fmt.Sprintf("%d", t0Unix+3600+300) {
		t.Fatalf("rollup_5m_last_bucket_ts = %s, want %d", wm5mStr, t0Unix+3900)
	}
	if wm1hStr != fmt.Sprintf("%d", t0Unix) {
		t.Fatalf("rollup_1h_last_bucket_ts = %s, want %d", wm1hStr, t0Unix)
	}

	// Verify weighted 1h aggregation values.
	var sc1h int
	var cpu1h, cpuMax1h float64
	var rx1h, rxMax1h int64
	if err := store.Reader.QueryRowContext(ctx,
		"SELECT sample_count, cpu_pct, cpu_max_pct, net_rx_bps, net_rx_max_bps FROM metrics_1h WHERE machine_id = ? AND bucket_ts = ?",
		"m-rollup", t0Unix,
	).Scan(&sc1h, &cpu1h, &cpuMax1h, &rx1h, &rxMax1h); err != nil {
		t.Fatalf("query metrics_1h: %v", err)
	}
	if sc1h != 6 || math.Abs(cpu1h-50.0) > 0.001 || math.Abs(cpuMax1h-60.0) > 0.001 || rx1h != 4000 || rxMax1h != 5000 {
		t.Fatalf("1h row = (sc=%d cpu=%.2f max=%.2f rx=%d rxMax=%d), want (6, 50, 60, 4000, 5000)",
			sc1h, cpu1h, cpuMax1h, rx1h, rxMax1h)
	}

	// Now simulate late backfill arriving at 08:58:00 (t0Unix + 3480), which falls inside the ALREADY closed
	// 5m bucket 08:55:00 AND inside the ALREADY closed 1h bucket 08:00:00 (testing floor(min_ts/3600)*3600 <= wm1h!).
	backfillBatch := protocol.MetricsBatchPayload{
		BatchID: "backfill-0858",
		Points: []protocol.MetricsPoint{
			samplePoint(t0Unix+3480, 92.0, 10000, 2000),
			samplePoint(t0Unix+3510, 92.0, 10000, 2000),
		},
	}
	if _, err := svc.IngestMetricsBatch(ctx, "m-rollup", backfillBatch); err != nil {
		t.Fatalf("IngestMetricsBatch backfill: %v", err)
	}

	// Wait for background async recalculation worker (debounce 15ms).
	deadline := time.Now().Add(2 * time.Second)
	for {
		_ = store.Reader.QueryRowContext(ctx,
			"SELECT sample_count, cpu_max_pct, net_rx_max_bps FROM metrics_1h WHERE machine_id = ? AND bucket_ts = ?",
			"m-rollup", t0Unix,
		).Scan(&sc1h, &cpuMax1h, &rxMax1h)
		if sc1h == 8 && math.Abs(cpuMax1h-92.0) < 0.001 && rxMax1h == 10000 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for async backfill rollup recalculation: got sc=%d cpuMax=%.2f rxMax=%d",
				sc1h, cpuMax1h, rxMax1h)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestRetentionCleanup_AC28(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "monitor.db")
	ctx := context.Background()

	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	nowUnix := now.Unix()

	// Use RunSeed with IncludeExpired=true to write both active and expired rows into all 6 time-series tables.
	seedRes, err := history.RunSeed(ctx, history.SeedOptions{
		DBPath:         dbPath,
		Machines:       2,
		Targets:        2,
		Days:           3,
		IncludeExpired: true,
		Now:            now,
	}, io.Discard)
	if err != nil {
		t.Fatalf("RunSeed: %v", err)
	}
	if seedRes.MachinesCreated != 2 || seedRes.TargetsTotal != 2 {
		t.Fatalf("unexpected seed result: %+v", seedRes)
	}

	store, err := db.Open(ctx, dir)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	// Also insert 1 expired session and 1 active session.
	expiredHash := strings.Repeat("a", 64)
	activeHash := strings.Repeat("b", 64)
	for _, s := range []struct {
		hash string
		exp  int64
	}{
		{expiredHash, nowUnix - 10},
		{activeHash, nowUnix + 3600},
	} {
		if _, err := store.Writer.ExecContext(ctx,
			"INSERT INTO sessions (token_hash, sub, name, picture, created_at, expires_at) VALUES (?, 'sub1', 'admin', '', ?, ?)",
			s.hash, nowUnix-7200, s.exp,
		); err != nil {
			t.Fatalf("insert session: %v", err)
		}
	}

	// Set a small DeleteBatchSize (7) to exercise multi-batch PK-prefix deletion loops across every table.
	svc, err := history.NewService(history.Config{
		Now:             func() time.Time { return now },
		DeleteBatchSize: 7,
	}, store, discardLogger())
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	type checkSpec struct {
		table  string
		cutoff int64
	}
	checks := []checkSpec{
		{"metrics_30s", nowUnix - history.Retention30sSec},
		{"metrics_5m", nowUnix - history.Retention5mSec},
		{"metrics_1h", nowUnix - history.Retention1hSec},
		{"ping_1m", nowUnix - history.Retention30sSec},
		{"ping_5m", nowUnix - history.Retention5mSec},
		{"ping_1h", nowUnix - history.Retention1hSec},
	}

	activeBefore := make(map[string]int64)
	for _, c := range checks {
		var expiredCnt, activeCnt int64
		_ = store.Reader.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE bucket_ts < ?", c.table), c.cutoff).Scan(&expiredCnt)
		_ = store.Reader.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE bucket_ts >= ?", c.table), c.cutoff).Scan(&activeCnt)
		if expiredCnt == 0 {
			t.Fatalf("expected >0 expired rows before cleanup in %s", c.table)
		}
		if activeCnt == 0 {
			t.Fatalf("expected >0 active rows before cleanup in %s", c.table)
		}
		activeBefore[c.table] = activeCnt
	}

	stats, err := svc.RunRetentionCleanup(ctx, now)
	if err != nil {
		t.Fatalf("RunRetentionCleanup: %v", err)
	}
	if stats.Metrics30s == 0 || stats.Metrics5m == 0 || stats.Metrics1h == 0 ||
		stats.Ping1m == 0 || stats.Ping5m == 0 || stats.Ping1h == 0 || stats.Sessions != 1 {
		t.Fatalf("unexpected cleanup stats: %+v", stats)
	}

	for _, c := range checks {
		var expiredCnt, activeCnt int64
		_ = store.Reader.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE bucket_ts < ?", c.table), c.cutoff).Scan(&expiredCnt)
		_ = store.Reader.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE bucket_ts >= ?", c.table), c.cutoff).Scan(&activeCnt)
		if expiredCnt != 0 {
			t.Fatalf("after cleanup: %s still has %d expired rows", c.table, expiredCnt)
		}
		if activeCnt != activeBefore[c.table] {
			t.Fatalf("after cleanup: %s active rows changed from %d to %d", c.table, activeBefore[c.table], activeCnt)
		}
	}
}

func TestMetricsHistoryHTTP_PublicAndAdmin_AC27_AC40_AC41(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()

	now := time.Now().UTC().Truncate(time.Hour)
	nowUnix := now.Unix()

	authSvc, err := auth.NewService(auth.Config{
		PublicURL:    "https://monitor.example.com",
		OAuthBaseURL: "https://api.nanako.org",
		ClientID:     "cid",
		ClientSecret: "csecret",
		AdminSubs:    []string{"admin-sub-1"},
		PanelVersion: "v0.1.0",
	}, store, discardLogger())
	if err != nil {
		t.Fatalf("auth.NewService: %v", err)
	}

	histSvc, err := history.NewService(history.Config{
		Now: func() time.Time { return now },
	}, store, discardLogger())
	if err != nil {
		t.Fatalf("history.NewService: %v", err)
	}

	machSvc, err := machines.NewService(machines.Config{
		PublicURL:        "https://monitor.example.com",
		SessionValidator: authSvc.IsSessionValid,
		Now:              func() time.Time { return now },
		OnMetricsBatch:   histSvc.IngestMetricsBatch,
	}, store, discardLogger())
	if err != nil {
		t.Fatalf("machines.NewService: %v", err)
	}
	defer machSvc.Close()

	pubCreated, err := machSvc.CreateMachine(ctx, machines.CreateMachineParams{Name: "公开节点", IsPublic: true})
	if err != nil {
		t.Fatalf("CreateMachine public: %v", err)
	}
	privCreated, err := machSvc.CreateMachine(ctx, machines.CreateMachineParams{Name: "私有节点", IsPublic: false})
	if err != nil {
		t.Fatalf("CreateMachine private: %v", err)
	}

	// Insert points in 30s, 5m, and 1h for both machines.
	for _, mid := range []string{pubCreated.Machine.ID, privCreated.Machine.ID} {
		if _, err := histSvc.IngestMetricsBatch(ctx, mid, protocol.MetricsBatchPayload{
			BatchID: "b1",
			Points:  []protocol.MetricsPoint{samplePoint(nowUnix-3660, 42.5, 12000, 6000), samplePoint(nowUnix-30, 38.0, 9000, 4500)},
		}); err != nil {
			t.Fatalf("ingest for %s: %v", mid, err)
		}
	}
	if err := histSvc.CatchUpRollup(ctx, now); err != nil {
		t.Fatalf("CatchUpRollup: %v", err)
	}

	handler := server.NewHandler(
		store,
		nil,
		discardLogger(),
		server.WithAuth(authSvc),
		server.WithPublicRoutes(machSvc.RegisterPublicRoutes),
		server.WithPublicRoutes(histSvc.RegisterPublicRoutes),
		server.WithAdminRoutes(machSvc.RegisterAdminRoutes),
		server.WithAdminRoutes(histSvc.RegisterAdminRoutes),
	)

	// Mint a valid admin session cookie in sessions table.
	rawToken := "s_valid_admin_cookie_token_0123456789abcdef"
	tokenSum := sha256.Sum256([]byte(rawToken))
	tokenHash := hex.EncodeToString(tokenSum[:])
	if _, err := store.Writer.ExecContext(ctx,
		"INSERT INTO sessions (token_hash, sub, name, picture, created_at, expires_at) VALUES (?, 'admin-sub-1', 'nanako', '', ?, ?)",
		tokenHash, nowUnix, nowUnix+604800,
	); err != nil {
		t.Fatalf("insert admin session: %v", err)
	}

	// 1. All 6 ranges on public machine must return 200 with expected step_seconds and non-null arrays (AC-27).
	expectedSteps := map[string]int64{
		"1h": 30, "6h": 30, "24h": 30,
		"7d": 300, "30d": 300, "1y": 3600,
	}
	for rng, wantStep := range expectedSteps {
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/public/machines/%s/metrics?range=%s", pubCreated.Machine.ID, rng), nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("public GET metrics range=%s: status=%d body=%s", rng, rec.Code, rec.Body.String())
		}
		// Ensure no ":null" appears anywhere in JSON (empty arrays must serialize as []) and no IP/key leaks (AC-40).
		bodyStr := rec.Body.String()
		if strings.Contains(bodyStr, ":null") || strings.Contains(bodyStr, "ipv4") || strings.Contains(bodyStr, "agent_key") {
			t.Fatalf("unexpected null or sensitive field in public metrics response: %s", bodyStr)
		}
		var parsed history.MetricsHistoryResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		if parsed.StepSeconds != wantStep || len(parsed.Series.Timestamps) == 0 {
			t.Fatalf("range=%s got step=%d len=%d, want step=%d len>0", rng, parsed.StepSeconds, len(parsed.Series.Timestamps), wantStep)
		}
		if len(parsed.Series.CPUPct) != len(parsed.Series.Timestamps) || len(parsed.Series.ProcessCount) != len(parsed.Series.Timestamps) {
			t.Fatalf("range=%s columnar series lengths mismatch", rng)
		}
	}

	// 2. Invalid or missing range must return 400 INVALID_RANGE.
	for _, bad := range []string{"", "5m", "90d", "all"} {
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/public/machines/%s/metrics?range=%s", pubCreated.Machine.ID, bad), nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "INVALID_RANGE") {
			t.Fatalf("bad range %q: status=%d body=%s, want 400 INVALID_RANGE", bad, rec.Code, rec.Body.String())
		}
	}

	// 3. Private machine on public endpoint must return 404 MACHINE_NOT_FOUND (AC-40, AC-41).
	reqPrivPub := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/public/machines/%s/metrics?range=1h", privCreated.Machine.ID), nil)
	recPrivPub := httptest.NewRecorder()
	handler.ServeHTTP(recPrivPub, reqPrivPub)
	if recPrivPub.Code != http.StatusNotFound || !strings.Contains(recPrivPub.Body.String(), "MACHINE_NOT_FOUND") {
		t.Fatalf("private machine on public metrics = %d %s, want 404 MACHINE_NOT_FOUND", recPrivPub.Code, recPrivPub.Body.String())
	}

	// 4. Unauthenticated request to admin metrics endpoint must return 401 UNAUTHORIZED (AC-1).
	reqAdminNoAuth := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/admin/machines/%s/metrics?range=1h", privCreated.Machine.ID), nil)
	recAdminNoAuth := httptest.NewRecorder()
	handler.ServeHTTP(recAdminNoAuth, reqAdminNoAuth)
	if recAdminNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("admin metrics without cookie = %d, want 401", recAdminNoAuth.Code)
	}

	// 5. Authenticated admin can view private machine metrics (AC-41).
	reqAdminAuth := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/admin/machines/%s/metrics?range=1h", privCreated.Machine.ID), nil)
	reqAdminAuth.AddCookie(&http.Cookie{Name: "nanako_session", Value: rawToken})
	recAdminAuth := httptest.NewRecorder()
	handler.ServeHTTP(recAdminAuth, reqAdminAuth)
	if recAdminAuth.Code != http.StatusOK {
		t.Fatalf("admin metrics with valid cookie = %d %s, want 200", recAdminAuth.Code, recAdminAuth.Body.String())
	}
}

func TestBackup_DailySnapshotPrune7AndStartupCatchUp_AC49(t *testing.T) {
	store, dir := openTestStore(t)
	ctx := context.Background()

	base := time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)
	insertTestMachine(t, store, "m-backup", "备份测试节点", true, false, base.Unix())

	nowMu := sync.Mutex{}
	currNow := base
	svc, err := history.NewService(history.Config{
		Now: func() time.Time {
			nowMu.Lock()
			defer nowMu.Unlock()
			return currNow
		},
		BackupKeepCount:         7,
		StartupBackupCheckDelay: 30 * time.Millisecond,
	}, store, discardLogger())
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	// Initially empty -> NeedsStartupBackup must be true.
	needed, err := svc.NeedsStartupBackup(base)
	if err != nil || !needed {
		t.Fatalf("NeedsStartupBackup on empty backups dir = (%v, %v), want (true, nil)", needed, err)
	}

	// Generate 9 daily backups -> only newest 7 must remain, no .tmp files left behind.
	for day := 0; day < 9; day++ {
		snapTime := base.AddDate(0, 0, day)
		nowMu.Lock()
		currNow = snapTime
		nowMu.Unlock()

		accepted, err := svc.IngestMetricsBatch(ctx, "m-backup", protocol.MetricsBatchPayload{
			BatchID: fmt.Sprintf("b-%d", day),
			Points:  []protocol.MetricsPoint{samplePoint(snapTime.Unix()-30, float64(10+day), 1000, 500)},
		})
		if err != nil || accepted != 1 {
			t.Fatalf("ingest day %d: accepted=%d err=%v", day, accepted, err)
		}

		snapPath, bErr := svc.RunBackup(ctx, snapTime)
		if bErr != nil {
			t.Fatalf("RunBackup day %d: %v", day, bErr)
		}
		if _, statErr := os.Stat(snapPath); statErr != nil {
			t.Fatalf("snapshot missing at %s: %v", snapPath, statErr)
		}
	}

	backups, err := svc.ListBackups()
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	if len(backups) != 7 {
		t.Fatalf("kept backups = %d, want 7", len(backups))
	}
	// Newest must be day 8 (2026-12-18), oldest kept must be day 2 (2026-12-12).
	if backups[0].Name != "monitor-20261218-030000.db" || backups[6].Name != "monitor-20261212-030000.db" {
		t.Fatalf("unexpected retained range: newest=%s oldest=%s", backups[0].Name, backups[6].Name)
	}
	for _, b := range backups {
		info, statErr := os.Stat(b.Path)
		if statErr != nil {
			t.Fatalf("stat backup %s: %v", b.Path, statErr)
		}
		if gotPerm := info.Mode().Perm(); gotPerm != 0o600 {
			t.Fatalf("backup %s mode = %04o, want 0600", b.Name, gotPerm)
		}
	}

	entries, _ := os.ReadDir(filepath.Join(dir, "backups"))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("unexpected leftover .tmp file: %s", e.Name())
		}
	}

	// Within 24h of newest backup -> NeedsStartupBackup is false; >24h -> true.
	if needed, _ := svc.NeedsStartupBackup(base.AddDate(0, 0, 8).Add(12 * time.Hour)); needed {
		t.Fatalf("expected NeedsStartupBackup=false 12h after backup")
	}
	if needed, _ := svc.NeedsStartupBackup(base.AddDate(0, 0, 8).Add(25 * time.Hour)); !needed {
		t.Fatalf("expected NeedsStartupBackup=true 25h after backup")
	}

	// Verify restoring a snapshot file into a fresh directory recovers machines & metrics_30s cleanly (AC-49).
	restoreDir := t.TempDir()
	snapshotBytes, err := os.ReadFile(backups[0].Path)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	if err := os.WriteFile(filepath.Join(restoreDir, "monitor.db"), snapshotBytes, 0o640); err != nil {
		t.Fatalf("write restored monitor.db: %v", err)
	}
	restoredStore, err := db.Open(ctx, restoreDir)
	if err != nil {
		t.Fatalf("open restored store: %v", err)
	}
	defer func() { _ = restoredStore.Close() }()

	var restoredPoints int
	if err := restoredStore.Reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM metrics_30s WHERE machine_id = 'm-backup'").Scan(&restoredPoints); err != nil {
		t.Fatalf("query restored metrics_30s: %v", err)
	}
	if restoredPoints != 9 {
		t.Fatalf("restored metrics_30s count = %d, want 9", restoredPoints)
	}
}

func TestMetricsHistory_FullRangePointCaps_HalfOpenInterval(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "monitor.db")
	ctx := context.Background()

	// Align now to 3600s so to_ts is identical to nowUnix across 30s / 300s / 3600s steps,
	// and seed 370 days (> 365d) with 0 ping targets so every tier is densely populated
	// including the exact left boundary bucket_ts == from_ts.
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	if _, err := history.RunSeed(ctx, history.SeedOptions{
		DBPath:   dbPath,
		Machines: 1,
		Targets:  0,
		Days:     370,
		Now:      now,
	}, io.Discard); err != nil {
		t.Fatalf("RunSeed: %v", err)
	}

	store, err := db.Open(ctx, dir)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	var machineID string
	if err := store.Reader.QueryRowContext(ctx, "SELECT id FROM machines LIMIT 1").Scan(&machineID); err != nil {
		t.Fatalf("query seeded machine id: %v", err)
	}

	histSvc, err := history.NewService(history.Config{
		Now: func() time.Time { return now },
	}, store, discardLogger())
	if err != nil {
		t.Fatalf("history.NewService: %v", err)
	}

	handler := server.NewHandler(
		store,
		nil,
		discardLogger(),
		server.WithPublicRoutes(histSvc.RegisterPublicRoutes),
	)

	cases := []struct {
		rng      string
		wantStep int64
		wantSpan int64
		wantPts  int
	}{
		{rng: "1h", wantStep: 30, wantSpan: 3600, wantPts: 120},
		{rng: "6h", wantStep: 30, wantSpan: 21600, wantPts: 720},
		{rng: "24h", wantStep: 30, wantSpan: 86400, wantPts: 2880},
		{rng: "7d", wantStep: 300, wantSpan: 604800, wantPts: 2016},
		{rng: "30d", wantStep: 300, wantSpan: 2592000, wantPts: 8640},
		{rng: "1y", wantStep: 3600, wantSpan: 31536000, wantPts: 8760},
	}

	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/public/machines/%s/metrics?range=%s", machineID, tc.rng), nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("range=%s status=%d body=%s", tc.rng, rec.Code, rec.Body.String())
		}

		var got history.MetricsHistoryResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("range=%s decode: %v", tc.rng, err)
		}

		t.Logf("range=%s from_ts=%d to_ts=%d step=%ds points=%d",
			tc.rng, got.FromTS, got.ToTS, got.StepSeconds, len(got.Series.Timestamps))

		if got.ToTS-got.FromTS != tc.wantSpan {
			t.Fatalf("range=%s to_ts - from_ts = %d, want %d", tc.rng, got.ToTS-got.FromTS, tc.wantSpan)
		}
		if got.StepSeconds != tc.wantStep {
			t.Fatalf("range=%s step_seconds = %d, want %d", tc.rng, got.StepSeconds, tc.wantStep)
		}
		if len(got.Series.Timestamps) != tc.wantPts {
			t.Fatalf("range=%s points = %d, want %d", tc.rng, len(got.Series.Timestamps), tc.wantPts)
		}
		if got.Series.Timestamps[0] != got.FromTS+tc.wantStep {
			t.Fatalf("range=%s first timestamp = %d, want from_ts+step = %d (left-open)",
				tc.rng, got.Series.Timestamps[0], got.FromTS+tc.wantStep)
		}
		if got.Series.Timestamps[len(got.Series.Timestamps)-1] != got.ToTS {
			t.Fatalf("range=%s last timestamp = %d, want to_ts = %d (right-closed)",
				tc.rng, got.Series.Timestamps[len(got.Series.Timestamps)-1], got.ToTS)
		}
	}
}

func setupFakeLinuxRoots(t *testing.T) (procDir, sysDir, etcDir string) {
	t.Helper()
	root := t.TempDir()
	procDir = filepath.Join(root, "proc")
	sysDir = filepath.Join(root, "sys")
	etcDir = filepath.Join(root, "etc")
	for _, d := range []string{filepath.Join(procDir, "1"), filepath.Join(sysDir, "block", "sda"), etcDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	write := func(path, content string) {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	write(filepath.Join(etcDir, "os-release"), "PRETTY_NAME=\"Debian GNU/Linux 12 (bookworm)\"\n")
	write(filepath.Join(procDir, "stat"), "cpu  1000 0 500 8500 0 0 0 0 0 0\n")
	write(filepath.Join(procDir, "loadavg"), "0.85 0.70 0.55 1/128 999\n")
	write(filepath.Join(procDir, "meminfo"), "MemTotal:        4194304 kB\nMemAvailable:    2097152 kB\nSwapTotal:       1048576 kB\nSwapFree:        1048576 kB\n")
	write(filepath.Join(procDir, "mounts"), "/dev/sda1 / ext4 rw,relatime 0 0\n")
	write(filepath.Join(procDir, "diskstats"), "   8       0 sda 100 0 2048 10 200 0 4096 20 0 15 30\n")
	write(filepath.Join(procDir, "net"), "")
	_ = os.Remove(filepath.Join(procDir, "net"))
	if err := os.MkdirAll(filepath.Join(procDir, "net"), 0o755); err != nil {
		t.Fatalf("mkdir proc/net: %v", err)
	}
	write(filepath.Join(procDir, "net", "dev"), "Inter-|   Receive                                                |  Transmit\n face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n  eth0: 1000000     100    0    0    0     0          0         0   500000      80    0    0    0     0       0          0\n")
	write(filepath.Join(procDir, "net", "tcp"), "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n   0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 12345 1 0000000000000000 100 0 0 10 0\n")
	write(filepath.Join(procDir, "net", "udp"), "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode ref pointer drops\n")
	write(filepath.Join(procDir, "uptime"), "86400.00 172800.00\n")
	return procDir, sysDir, etcDir
}

func TestE2E_RealAgent_PanelRestart_NetworkOutage_AndPersistFailure_AC26(t *testing.T) {
	dataDir := t.TempDir()
	ctx := context.Background()

	// Synthetic synchronized clock advancing by +15s on every real-agent sample tick (~12ms),
	// so every 2 ticks completes one 30-second bucket deterministically and rapidly!
	var clockUnix atomic.Int64
	startTime := time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC) // 14:00:00 UTC (% 3600 == 0)
	clockUnix.Store(startTime.Unix())
	nowFn := func() time.Time {
		return time.Unix(clockUnix.Load(), 0).UTC()
	}

	// Listen on a fixed TCP port so panel shutdown & restart rebinds the exact same URL,
	// matching Coolify container redeploy / network outage recovery in AC-26!
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	publicURL := "http://" + addr

	type runningPanel struct {
		store   *db.Store
		histSvc *history.Service
		machSvc *machines.Service
		httpSrv *http.Server
		stop    func()
	}

	startPanel := func() *runningPanel {
		pStore, err := db.Open(ctx, dataDir)
		if err != nil {
			t.Fatalf("db.Open: %v", err)
		}
		pHist, err := history.NewService(history.Config{
			Now:            nowFn,
			RecalcDebounce: 15 * time.Millisecond,
		}, pStore, discardLogger())
		if err != nil {
			t.Fatalf("history.NewService: %v", err)
		}
		pMach, err := machines.NewService(machines.Config{
			PublicURL:      publicURL,
			Now:            nowFn,
			OnMetricsBatch: pHist.IngestMetricsBatch,
		}, pStore, discardLogger())
		if err != nil {
			t.Fatalf("machines.NewService: %v", err)
		}
		pCtx, pCancel := context.WithCancel(ctx)
		if err := pHist.Start(pCtx); err != nil {
			t.Fatalf("pHist.Start: %v", err)
		}

		h := server.NewHandler(
			pStore,
			nil,
			discardLogger(),
			server.WithPublicRoutes(pMach.RegisterPublicRoutes),
			server.WithPublicRoutes(pHist.RegisterPublicRoutes),
		)
		pLn, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatalf("rebind %s: %v", addr, err)
		}
		httpSrv := &http.Server{Handler: h}
		go func() { _ = httpSrv.Serve(pLn) }()

		var once sync.Once
		stopFn := func() {
			once.Do(func() {
				pCancel()
				pMach.Close()
				shCtx, shCancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer shCancel()
				_ = httpSrv.Shutdown(shCtx)
				pHist.Close()
				_ = pStore.Close()
			})
		}
		return &runningPanel{
			store:   pStore,
			histSvc: pHist,
			machSvc: pMach,
			httpSrv: httpSrv,
			stop:    stopFn,
		}
	}

	panel1 := startPanel()
	defer func() {
		if panel1 != nil {
			panel1.stop()
		}
	}()

	issued, err := panel1.machSvc.CreateMachine(ctx, machines.CreateMachineParams{
		Name:     "真实Agent测试机",
		IsPublic: true,
	})
	if err != nil {
		t.Fatalf("CreateMachine: %v", err)
	}
	machineID := issued.Machine.ID

	procDir, sysDir, etcDir := setupFakeLinuxRoots(t)
	var collectorPrimed atomic.Bool
	collector := agent.NewCollector(agent.CollectorOptions{
		ProcRoot: procDir,
		SysRoot:  sysDir,
		EtcRoot:  etcDir,
		Now: func() time.Time {
			// Advance the shared synthetic clock by +15s strictly once per sampleOnce() -> CollectRealtime()
			// tick (skipping the one-time Prime() baseline at Agent.Run startup). Agent.Options.Now must
			// remain a pure read (nowFn) because connectionLoop also reads Now() on hello and welcome.
			if !collectorPrimed.Swap(true) {
				return nowFn()
			}
			next := clockUnix.Add(15)
			return time.Unix(next, 0).UTC()
		},
		Statfs: func(string) (agent.MountStat, error) {
			return agent.MountStat{DevID: 1, IsDir: true, Blocks: 1000000, Bfree: 600000, BlockSize: 4096}, nil
		},
		Interfaces: func() ([]agent.InterfaceAddr, error) { return nil, nil },
	})

	agentCfg, err := agent.LoadConfig(agent.LoadOptions{
		SkipDefaultEnvFile: true,
		LookupEnv: func(k string) (string, bool) {
			switch k {
			case "NANAKO_SERVER_URL":
				return publicURL, true
			case "NANAKO_AGENT_KEY":
				return issued.AgentKey, true
			case "NANAKO_INSECURE_HTTP":
				return "true", true
			default:
				return "", false
			}
		},
	})
	if err != nil {
		t.Fatalf("agent.LoadConfig: %v", err)
	}

	realAgent := agent.New(agentCfg, collector, discardLogger(), agent.Options{
		RealtimeInterval: 15 * time.Millisecond,
		Now:              nowFn,
		Backoff: &agent.Backoff{
			Initial:    25 * time.Millisecond,
			Max:        80 * time.Millisecond,
			AuthMin:    80 * time.Millisecond,
			JitterFrac: 0,
		},
	})

	agentCtx, stopAgent := context.WithCancel(ctx)
	agentDone := make(chan error, 1)
	go func() {
		agentDone <- realAgent.Run(agentCtx)
	}()
	defer func() {
		stopAgent()
		<-agentDone
	}()

	// Phase 1 (NNK-12 reminder): Verify real agent connects and persists points into metrics_30s!
	waitForRows := func(st *db.Store, minCount int) []int64 {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for {
			rows, qErr := st.Reader.QueryContext(ctx,
				"SELECT bucket_ts FROM metrics_30s WHERE machine_id = ? ORDER BY bucket_ts ASC",
				machineID,
			)
			var tsList []int64
			if qErr == nil {
				for rows.Next() {
					var ts int64
					_ = rows.Scan(&ts)
					tsList = append(tsList, ts)
				}
				_ = rows.Close()
			}
			if len(tsList) >= minCount {
				return tsList
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for >=%d rows in metrics_30s (got %d)", minCount, len(tsList))
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	initialTS := waitForRows(panel1.store, 4)

	// Phase 2 (NNK-14 reminder): Inject a persistence failure on metrics_batch!
	// Verify panel closes connection WITHOUT ack, real agent keeps points in buffer, and upon recovery
	// reconnects and backfills with ZERO gaps!
	var failRemaining atomic.Int32
	var failedCalls atomic.Int32
	failRemaining.Store(2)
	panel1.histSvc.SetTestFaultInjectIngest(func(_ string, _ protocol.MetricsBatchPayload) error {
		if failRemaining.Add(-1) >= 0 {
			failedCalls.Add(1)
			return errors.New("simulated sqlite disk I/O write error")
		}
		return nil
	})

	deadline := time.Now().Add(3 * time.Second)
	for failedCalls.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for injected persistence failures (got %d)", failedCalls.Load())
		}
		time.Sleep(15 * time.Millisecond)
	}
	panel1.histSvc.SetTestFaultInjectIngest(nil)

	afterFaultTS := waitForRows(panel1.store, len(initialTS)+6)

	// Phase 3 (AC-26): Stop panel completely (simulating Coolify restart + <= 30-minute outage),
	// let real agent accumulate ~20 minutes (40 thirty-second buckets!) in its ring buffer while offline,
	// then restart panel on the same dataDir and verify 100% contiguous 30s AND 5m series!
	beforeOutageClock := clockUnix.Load()
	panel1.stop()
	panel1 = nil

	// Wait until synthetic clock advances by >= 20 minutes (1200 seconds = 40 thirty-second buckets, <= 30m AC-26).
	targetOutageClock := beforeOutageClock + 20*60
	deadline = time.Now().Add(5 * time.Second)
	for clockUnix.Load() < targetOutageClock {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for 20m synthetic outage accumulation")
		}
		time.Sleep(15 * time.Millisecond)
	}
	if realAgent.BufferLen() < 25 {
		t.Fatalf("expected real agent ring buffer to hold unacked outage points, got BufferLen=%d", realAgent.BufferLen())
	}

	// Restart panel on the same SQLite directory!
	panel2 := startPanel()
	defer panel2.stop()

	// Wait until real agent reconnects, drains its ring buffer, and persists post-outage points too!
	_ = waitForRows(panel2.store, len(afterFaultTS)+35)
	deadline = time.Now().Add(3 * time.Second)
	for realAgent.BufferLen() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for real agent ring buffer to drain after panel2 restart (BufferLen=%d)", realAgent.BufferLen())
		}
		time.Sleep(5 * time.Millisecond)
	}
	finalTS := waitForRows(panel2.store, len(afterFaultTS)+35)

	// Trigger rollup up to current synthetic clock and flush any async backfill recalculation.
	if err := panel2.histSvc.CatchUpRollup(ctx, nowFn()); err != nil {
		t.Fatalf("panel2 CatchUpRollup: %v", err)
	}
	if err := panel2.histSvc.FlushBackfillRollups(ctx); err != nil {
		t.Fatalf("panel2 FlushBackfillRollups: %v", err)
	}

	// Verify strict 30-second contiguity (ZERO missing 30s buckets across fault + 20-minute panel outage!).
	if finalTS[0] != startTime.Unix() {
		t.Fatalf("expected first metrics_30s bucket_ts=%d, got %d", startTime.Unix(), finalTS[0])
	}
	for i := 1; i < len(finalTS); i++ {
		gap := finalTS[i] - finalTS[i-1]
		if gap != 30 {
			t.Fatalf("AC-26 gap detected in metrics_30s between %d and %d (delta=%ds, want 30s)! total_points=%d",
				finalTS[i-1], finalTS[i], gap, len(finalTS))
		}
	}

	// Also verify HTTP GET /api/v1/public/machines/{id}/metrics?range=7d returns contiguous 5m buckets!
	resp, err := http.Get(fmt.Sprintf("%s/api/v1/public/machines/%s/metrics?range=7d", publicURL, machineID))
	if err != nil {
		t.Fatalf("GET 7d metrics: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	rawBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET 7d metrics status=%d body=%s", resp.StatusCode, string(rawBody))
	}
	var hist7d history.MetricsHistoryResponse
	if err := json.NewDecoder(bytes.NewReader(rawBody)).Decode(&hist7d); err != nil {
		t.Fatalf("decode 7d metrics: %v", err)
	}
	if len(hist7d.Series.Timestamps) < 4 {
		t.Fatalf("expected >=4 rolled-up 5m buckets across 20m+ run, got %d", len(hist7d.Series.Timestamps))
	}
	for i := 1; i < len(hist7d.Series.Timestamps); i++ {
		if delta := hist7d.Series.Timestamps[i] - hist7d.Series.Timestamps[i-1]; delta != 300 {
			t.Fatalf("AC-26 gap detected in metrics_5m between %d and %d (delta=%ds, want 300s)",
				hist7d.Series.Timestamps[i-1], hist7d.Series.Timestamps[i], delta)
		}
	}
}

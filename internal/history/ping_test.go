package history_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nanako1900/NanakoMonitor/internal/db"
	"github.com/Nanako1900/NanakoMonitor/internal/history"
	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
	"github.com/Nanako1900/NanakoMonitor/internal/server"
)

func insertTestTarget(t *testing.T, store *db.Store, id, scope string, sortOrder int, deleting bool) {
	t.Helper()
	if _, err := store.Writer.Exec(
		`INSERT INTO ping_targets (id, name, type, address, port, enabled, deleting, scope, sort_order, created_at, updated_at)
		 VALUES (?1, 'name-' || ?1, 'tcp', 'secret.example', 8443, 1, ?2, ?3, ?4, 1, 1)`,
		id, deleting, scope, sortOrder,
	); err != nil {
		t.Fatal(err)
	}
}

// pingRecord builds a record with min/avg/max/jitter of rtt-1/rtt/rtt+1/1, or null latencies at 100% loss.
func pingRecord(target string, ts int64, sent, loss int, rtt float64) protocol.PingRecord {
	rec := protocol.PingRecord{TargetID: target, BucketTS: ts, SentCount: sent, LossCount: loss, LossRate: float64(loss) * 100 / float64(sent)}
	if loss < sent {
		lo, hi, jitter := rtt-1, rtt+1, 1.0
		rec.MinRTTMs, rec.AvgRTTMs, rec.MaxRTTMs, rec.JitterMs = &lo, &rtt, &hi, &jitter
	}
	return rec
}

type pingRow struct {
	sent, loss            int
	rate                  float64
	min, avg, max, jitter *float64
}

func (r pingRow) String() string {
	f := func(v *float64) string {
		if v == nil {
			return "null"
		}
		return fmt.Sprintf("%.2f", *v)
	}
	return fmt.Sprintf("%d/%d %.2f%% %s %s %s %s", r.loss, r.sent, r.rate, f(r.min), f(r.avg), f(r.max), f(r.jitter))
}

func readPingRow(t *testing.T, store *db.Store, table, machineID, targetID string, ts int64) string {
	t.Helper()
	var r pingRow
	err := store.Reader.QueryRow(
		"SELECT sent_count, loss_count, loss_rate, min_rtt_ms, avg_rtt_ms, max_rtt_ms, jitter_ms FROM "+table+
			" WHERE machine_id = ? AND target_id = ? AND bucket_ts = ?", machineID, targetID, ts,
	).Scan(&r.sent, &r.loss, &r.rate, &r.min, &r.avg, &r.max, &r.jitter)
	if err != nil {
		return err.Error()
	}
	return r.String()
}

func TestIngestPingBatch_ValidationAndIdempotency_AC36(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	nowUnix := now.Unix()
	insertTestMachine(t, store, "m", "m", true, false, nowUnix)
	insertTestMachine(t, store, "m-deleting", "m-deleting", true, true, nowUnix)
	insertTestTarget(t, store, "t", "all", 1, false)
	insertTestTarget(t, store, "t-deleting", "all", 2, true)
	svc, err := history.NewService(history.Config{Now: func() time.Time { return now }}, store, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	ingest := func(recs ...protocol.PingRecord) int {
		t.Helper()
		n, err := svc.IngestPingBatch(ctx, "m", protocol.PingBatchPayload{BatchID: "p", Records: recs})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	// A bogus loss_rate and latencies next to 100% loss are derived again from the counts.
	lying := pingRecord("t", nowUnix-60, 60, 12, 30)
	lying.LossRate = 0
	unreachable := pingRecord("t", nowUnix-120, 60, 60, 0)
	zero := 0.0
	unreachable.AvgRTTMs = &zero

	negative, huge, missing := pingRecord("t", nowUnix, 60, 0, -5), pingRecord("t", nowUnix, 60, 0, 1e300), pingRecord("t", nowUnix, 60, 0, 5)
	missing.JitterMs = nil
	nan := pingRecord("t", nowUnix, 60, 0, math.NaN())

	if n := ingest(
		lying, unreachable,
		pingRecord("t", nowUnix-30, 60, 0, 5),                         // not on a minute
		pingRecord("t", nowUnix+180, 60, 0, 5),                        // > now + 120
		pingRecord("t", nowUnix-history.Retention30sSec-60, 60, 0, 5), // < now - 7d
		pingRecord("t", nowUnix, 60, 61, 5),
		pingRecord("t", nowUnix, 1_000_000, 0, 5),
		protocol.PingRecord{TargetID: "t", BucketTS: nowUnix},
		negative, huge, missing, nan,
		pingRecord("t-deleting", nowUnix, 60, 0, 5),
		pingRecord("t-unknown", nowUnix, 60, 0, 5),
	); n != 2 {
		t.Fatalf("accepted = %d, want 2", n)
	}
	if got := readPingRow(t, store, "ping_1m", "m", "t", nowUnix-60); got != "12/60 20.00% 29.00 30.00 31.00 1.00" {
		t.Fatalf("stored row = %s", got)
	}
	if got := readPingRow(t, store, "ping_1m", "m", "t", nowUnix-120); got != "60/60 100.00% null null null null" {
		t.Fatalf("unreachable row = %s", got)
	}

	// Retransmitting is harmless, and only new rows count.
	if n := ingest(pingRecord("t", nowUnix-60, 60, 0, 99), pingRecord("t", nowUnix, 60, 0, 10)); n != 1 {
		t.Fatalf("accepted on retransmit = %d, want 1", n)
	}
	if got := readPingRow(t, store, "ping_1m", "m", "t", nowUnix-60); got != "12/60 20.00% 29.00 30.00 31.00 1.00" {
		t.Fatalf("a retransmit overwrote the row: %s", got)
	}
	for _, id := range []string{"m-deleting", "m-unknown"} {
		_, err := svc.IngestPingBatch(ctx, id, protocol.PingBatchPayload{Records: []protocol.PingRecord{pingRecord("t", nowUnix, 60, 0, 5)}})
		if !errors.Is(err, history.ErrMachineNotFound) {
			t.Fatalf("%s: err = %v, want ErrMachineNotFound", id, err)
		}
	}
}

func TestPingRollup_WeightedCatchUpAndBackfill(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := t.Context()
	t0 := time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)
	ts := t0.Unix()
	insertTestMachine(t, store, "m", "m", true, false, ts)
	insertTestTarget(t, store, "t", "all", 1, false)
	insertTestTarget(t, store, "dead", "all", 2, false)
	svc, err := history.NewService(history.Config{
		Now:            func() time.Time { return t0.Add(70 * time.Minute) },
		RecalcDebounce: 10 * time.Millisecond,
	}, store, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	ingest := func(recs ...protocol.PingRecord) {
		t.Helper()
		if n, err := svc.IngestPingBatch(ctx, "m", protocol.PingBatchPayload{Records: recs}); err != nil || n != len(recs) {
			t.Fatalf("ingest = %d, %v, want %d", n, err, len(recs))
		}
	}

	// The machine has no metrics at all, so ping rows alone must drive the catch-up.
	ingest(
		pingRecord("t", ts, 60, 0, 10),
		pingRecord("t", ts+60, 60, 30, 40),
		pingRecord("t", ts+120, 60, 60, 0), // unreachable: counts as loss, must not pull latency to 0
		pingRecord("t", ts+300, 60, 0, 100),
		pingRecord("dead", ts, 60, 60, 0),
	)
	if err := svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	for _, c := range []struct {
		table, target string
		ts            int64
		want          string
	}{
		// avg = (10*60 + 40*30) / 90 = 20
		{"ping_5m", "t", ts, "90/180 50.00% 9.00 20.00 41.00 1.00"},
		{"ping_5m", "t", ts + 300, "0/60 0.00% 99.00 100.00 101.00 1.00"},
		// avg = (20*90 + 100*60) / 150 = 52
		{"ping_1h", "t", ts, "90/240 37.50% 9.00 52.00 101.00 1.00"},
		{"ping_5m", "dead", ts, "60/60 100.00% null null null null"},
		{"ping_1h", "dead", ts, "60/60 100.00% null null null null"},
	} {
		if got := readPingRow(t, store, c.table, "m", c.target, c.ts); got != c.want {
			t.Errorf("%s %s = %s, want %s", c.table, c.target, got, c.want)
		}
	}

	// Minutes that arrive late, after their 5m and 1h buckets closed, are folded in (AC-26).
	ingest(pingRecord("t", ts+3480, 60, 0, 150))
	want := "90/300 30.00% 9.00 80.00 151.00 1.00" // (52*150 + 150*60) / 210
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		got := readPingRow(t, store, "ping_1h", "m", "t", ts)
		if got == want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("ping_1h after backfill = %s, want %s", got, want)
		}
	}
}

func TestPingHistoryHTTP_AC37_AC40_AC41(t *testing.T) {
	store, _ := openTestStore(t)
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	nowUnix := now.Unix()
	for _, m := range []struct {
		id     string
		public bool
	}{{"pub", true}, {"priv", false}} {
		insertTestMachine(t, store, m.id, m.id, m.public, false, nowUnix)
	}
	insertTestTarget(t, store, "t2", "all", 2, false)
	insertTestTarget(t, store, "t1", "selected", 1, false)
	insertTestTarget(t, store, "t-off", "all", 3, false)
	insertTestTarget(t, store, "t-deleting", "all", 4, true)
	if _, err := store.Writer.Exec(`
		INSERT INTO ping_target_machines VALUES ('t1', 'pub');
		UPDATE ping_targets SET enabled = 0 WHERE id = 't-off'`); err != nil {
		t.Fatal(err)
	}
	svc, err := history.NewService(history.Config{Now: func() time.Time { return now }}, store, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.IngestPingBatch(t.Context(), "pub", protocol.PingBatchPayload{Records: []protocol.PingRecord{
		pingRecord("t2", nowUnix-120, 60, 12, 30.5), pingRecord("t2", nowUnix-60, 60, 60, 0),
	}}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	svc.RegisterPublicRoutes(mux)
	svc.RegisterAdminRoutes(mux, nil) // authentication is covered by server.WithAdminRoutes tests
	get := func(path string) (int, string, history.PingHistoryResponse) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		var out history.PingHistoryResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, rec.Body.String(), out
	}

	code, body, got := get("/api/v1/public/machines/pub/ping?range=1h")
	if code != http.StatusOK || got.StepSeconds != 60 || len(got.Targets) != 2 || got.Targets[0].TargetID != "t1" || got.Targets[1].TargetID != "t2" {
		t.Fatalf("GET ping = %d %s", code, body)
	}
	if strings.Contains(body, "secret.example") || strings.Contains(body, "8443") || strings.Contains(body, "address") || strings.Contains(body, "port") {
		t.Fatalf("the public response leaks the target address: %s", body)
	}
	wantSeries := fmt.Sprintf(`{"timestamps":[%d,%d],"sent_count":[60,60],"loss_count":[12,60],"loss_rate":[20,100],`+
		`"min_rtt_ms":[29.5,null],"avg_rtt_ms":[30.5,null],"max_rtt_ms":[31.5,null],"jitter_ms":[1,null]}`, nowUnix-120, nowUnix-60)
	emptySeries := `{"timestamps":[],"sent_count":[],"loss_count":[],"loss_rate":[],"min_rtt_ms":[],"avg_rtt_ms":[],"max_rtt_ms":[],"jitter_ms":[]}`
	if !strings.Contains(body, wantSeries) || !strings.Contains(body, emptySeries) {
		t.Fatalf("body = %s\nwant %s\nand  %s", body, wantSeries, emptySeries)
	}

	if _, _, got := get("/api/v1/public/machines/pub/ping?range=1h&target_id=t2"); len(got.Targets) != 1 || got.Targets[0].TargetID != "t2" {
		t.Fatalf("target_id filter = %+v", got.Targets)
	}
	if code, body, _ := get("/api/v1/public/machines/pub/ping?range=1h&target_id=t-off"); code != http.StatusOK || !strings.Contains(body, `"targets":[]`) {
		t.Fatalf("filter on a target that does not apply = %d %s", code, body)
	}
	for path, want := range map[string]int{
		"/api/v1/public/machines/pub/ping":              http.StatusBadRequest,
		"/api/v1/public/machines/pub/ping?range=90d":    http.StatusBadRequest,
		"/api/v1/public/machines/priv/ping?range=1h":    http.StatusNotFound,
		"/api/v1/public/machines/unknown/ping?range=1h": http.StatusNotFound,
		"/api/v1/admin/machines/priv/ping?range=1h":     http.StatusOK,
	} {
		if code, body, _ := get(path); code != want {
			t.Errorf("GET %s = %d %s, want %d", path, code, body, want)
		}
	}
}

func TestPingHistory_FullRangePointCaps_HalfOpenInterval(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	// 370 days, so that every tier also holds the excluded left boundary bucket_ts == from_ts.
	if _, err := history.RunSeed(t.Context(), history.SeedOptions{
		DBPath: filepath.Join(dir, "monitor.db"), Machines: 1, Targets: 1, Days: 370, Now: now,
	}, io.Discard); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	var machineID, targetID string
	if err := store.Reader.QueryRow("SELECT m.id, t.id FROM machines m, ping_targets t").Scan(&machineID, &targetID); err != nil {
		t.Fatal(err)
	}
	svc, err := history.NewService(history.Config{Now: func() time.Time { return now }}, store, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	handler := server.NewHandler(store, nil, discardLogger(), server.WithPublicRoutes(svc.RegisterPublicRoutes))

	for _, tc := range []struct {
		rng, table string
		step, span int64
		points     int
	}{
		{"1h", "ping_1m", 60, 3600, 60},
		{"6h", "ping_1m", 60, 21600, 360},
		{"24h", "ping_1m", 60, 86400, 1440},
		{"7d", "ping_5m", 300, 604800, 2016},
		{"30d", "ping_5m", 300, 2592000, 8640},
		{"1y", "ping_1h", 3600, 31536000, 8760},
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/public/machines/"+machineID+"/ping?range="+tc.rng, nil))
		var got history.PingHistoryResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK || len(got.Targets) != 1 {
			t.Fatalf("range=%s: %d %v %.200s", tc.rng, rec.Code, err, rec.Body)
		}
		ts := got.Targets[0].Series.Timestamps
		if got.StepSeconds != tc.step || got.ToTS-got.FromTS != tc.span || len(ts) != tc.points {
			t.Fatalf("range=%s step=%d span=%d points=%d, want %d %d %d", tc.rng, got.StepSeconds, got.ToTS-got.FromTS, len(ts), tc.step, tc.span, tc.points)
		}
		if ts[0] != got.FromTS+tc.step || ts[len(ts)-1] != got.ToTS {
			t.Fatalf("range=%s covers [%d, %d], want (%d, %d]", tc.rng, ts[0], ts[len(ts)-1], got.FromTS, got.ToTS)
		}
		var boundary int
		if err := store.Reader.QueryRow("SELECT COUNT(*) FROM "+tc.table+" WHERE machine_id = ? AND target_id = ? AND bucket_ts = ?",
			machineID, targetID, got.FromTS).Scan(&boundary); err != nil || boundary != 1 {
			t.Fatalf("range=%s: no row at from_ts (%d, %v), so the test does not prove it is excluded", tc.rng, boundary, err)
		}
	}
}

package agent

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

func TestBackoffSequenceJitterAndAuthFloor(t *testing.T) {
	t.Parallel()

	// Midpoint u=0.5 yields factor 1.0 (exact base progression: 1s -> 2s -> 4s -> 8s -> 16s -> 30s -> 30s).
	b := NewBackoff()
	b.RandFloat = func() float64 { return 0.5 }

	wantSeq := []time.Duration{
		1 * time.Second,
		2 * time.Second,
		4 * time.Second,
		8 * time.Second,
		16 * time.Second,
		30 * time.Second,
		30 * time.Second,
	}
	for i, want := range wantSeq {
		got := b.Next(false)
		if got != want {
			t.Fatalf("attempt %d: got %v, want %v", i, got, want)
		}
	}

	b.Reset()
	if got := b.Next(false); got != 1*time.Second {
		t.Fatalf("after Reset: got %v, want 1s", got)
	}

	// HTTP 401 / Close 4001 raises base lower bound to 30s even on early attempt (§1.3).
	b.Reset()
	if got := b.Next(true); got != 30*time.Second {
		t.Fatalf("authRejected on attempt 0: got %v, want 30s", got)
	}

	// Verify ±20% jitter bounds (u=0 -> 0.8x, u=1 -> 1.2x).
	b.Reset()
	b.RandFloat = func() float64 { return 0.0 }
	if got := b.Next(false); got != 800*time.Millisecond {
		t.Fatalf("min jitter 1s*0.8: got %v, want 800ms", got)
	}
	b.Reset()
	b.RandFloat = func() float64 { return 1.0 }
	if got := b.Next(false); got != 1200*time.Millisecond {
		t.Fatalf("max jitter 1s*1.2: got %v, want 1200ms", got)
	}
}

func TestBucketAggregatorAnd60MinRingBuffer(t *testing.T) {
	t.Parallel()

	var agg BucketAggregator
	// Two samples in [1797504480, 1797504510):
	if _, emitted := agg.Add(1797504482, protocol.RealtimeMetrics{
		CPUPct:        20.0,
		Load1:         1.0,
		MemUsedBytes:  1000,
		MemTotalBytes: 4000,
		NetRxBPS:      100,
		TCPConns:      10,
		ProcessCount:  100,
	}); emitted {
		t.Fatal("should not emit before 30s boundary")
	}
	if _, emitted := agg.Add(1797504508, protocol.RealtimeMetrics{
		CPUPct:        40.0,
		Load1:         2.0,
		MemUsedBytes:  3000,
		MemTotalBytes: 4000,
		NetRxBPS:      300,
		TCPConns:      20,
		ProcessCount:  102,
	}); emitted {
		t.Fatal("should not emit before 30s boundary")
	}

	// Sample at 1797504510 closes bucket 1797504480 with arithmetic mean.
	pt, emitted := agg.Add(1797504510, protocol.RealtimeMetrics{CPUPct: 10.0})
	if !emitted {
		t.Fatal("expected bucket 1797504480 to emit at 1797504510")
	}
	if pt.BucketTS != 1797504480 || pt.BucketTS%30 != 0 {
		t.Fatalf("unexpected BucketTS: %d", pt.BucketTS)
	}
	if pt.CPUPct != 30.0 || pt.Load1 != 1.5 || pt.MemUsedBytes != 2000 || pt.MemTotalBytes != 4000 || pt.NetRxBPS != 200 || pt.TCPConns != 15 || pt.ProcessCount != 101 {
		t.Fatalf("unexpected aggregated point: %+v", pt)
	}

	// Ring buffer capacity = 120 (60 minutes). Push 130 points -> oldest 10 evicted, newest 120 retained in ascending order.
	buf := NewMetricsRingBuffer(DefaultMetricsBufferCapacity)
	baseTS := int64(1797504000)
	for i := 0; i < 130; i++ {
		buf.Push(protocol.MetricsPoint{
			BucketTS: baseTS + int64(i)*30,
			CPUPct:   float64(i),
		})
	}
	if buf.Len() != 120 {
		t.Fatalf("buffer Len = %d, want 120", buf.Len())
	}

	connGen := buf.BeginConn()
	batch, ok := buf.NextBatch(connGen, baseTS+130*30)
	if !ok || len(batch.Points) != 120 {
		t.Fatalf("expected NextBatch of 120 points, got ok=%v len=%d", ok, len(batch.Points))
	}
	// First retained point must be index 10 (oldest 0..9 evicted).
	if batch.Points[0].BucketTS != baseTS+10*30 || batch.Points[119].BucketTS != baseTS+129*30 {
		t.Fatalf("unexpected retention window: first=%d last=%d", batch.Points[0].BucketTS, batch.Points[119].BucketTS)
	}
	for i := 1; i < len(batch.Points); i++ {
		if batch.Points[i].BucketTS <= batch.Points[i-1].BucketTS || batch.Points[i].BucketTS%30 != 0 {
			t.Fatalf("points not strictly ascending 30s-aligned at %d", i)
		}
	}

	// While in-flight on same connection, NextBatch returns false until new points arrive or ResetInFlight() on disconnect.
	if _, ok := buf.NextBatch(connGen, baseTS+130*30); ok {
		t.Fatal("expected no duplicate NextBatch while already in-flight on same connection")
	}
	// Points are NOT removed from ring buffer before Ack!
	if buf.Len() != 120 {
		t.Fatalf("points must remain buffered before Ack, got Len=%d", buf.Len())
	}

	// Simulate disconnect before Ack arrives -> ResetInFlight makes all 120 points retransmittable on new generation.
	reconnectGen := buf.ResetInFlight()
	retryBatch, ok := buf.NextBatch(reconnectGen, baseTS+131*30)
	if !ok || len(retryBatch.Points) != 120 {
		t.Fatalf("expected all 120 points retransmitted after unacked disconnect, got ok=%v len=%d", ok, len(retryBatch.Points))
	}

	// Ack removes all 120 points.
	removed := buf.Ack(retryBatch.BatchID)
	if removed != 120 || buf.Len() != 0 {
		t.Fatalf("after Ack: removed=%d Len=%d, want 120 and 0", removed, buf.Len())
	}
}

func TestRingBufferEvictionCleansInFlightBatches(t *testing.T) {
	t.Parallel()

	buf := NewMetricsRingBuffer(DefaultMetricsBufferCapacity)
	connGen := buf.BeginConn()
	baseTS := int64(1797600000)

	// 1. Multi-point batch partially then fully evicted without Ack:
	// Push 3 points, send them as a single batch, then push 120 more single-point batches without Ack.
	for i := 0; i < 3; i++ {
		buf.Push(protocol.MetricsPoint{BucketTS: baseTS + int64(i)*30, CPUPct: float64(i)})
	}
	multiBatch, ok := buf.NextBatch(connGen, baseTS+90)
	if !ok || len(multiBatch.Points) != 3 {
		t.Fatalf("expected 3-point initial batch, got ok=%v len=%d", ok, len(multiBatch.Points))
	}

	// Push 500 more 30s points (over 4 hours without any Ack from panel), calling NextBatch on each tick.
	var evictedSingleBatchID string
	var latestBatchID string
	for i := 3; i < 503; i++ {
		ts := baseTS + int64(i)*30
		buf.Push(protocol.MetricsPoint{BucketTS: ts, CPUPct: float64(i % 100)})
		mb, sent := buf.NextBatch(connGen, ts+30)
		if !sent || len(mb.Points) != 1 {
			t.Fatalf("step %d: expected 1-point batch, got sent=%v len=%d", i, sent, len(mb.Points))
		}
		if i == 10 {
			evictedSingleBatchID = mb.BatchID
		}
		latestBatchID = mb.BatchID

		if buf.InFlightBatchCount() > DefaultMetricsBufferCapacity {
			t.Fatalf("step %d: inFlight leaked beyond capacity (%d > %d)",
				i, buf.InFlightBatchCount(), DefaultMetricsBufferCapacity)
		}
	}

	if buf.Len() != DefaultMetricsBufferCapacity {
		t.Fatalf("Len = %d, want %d", buf.Len(), DefaultMetricsBufferCapacity)
	}
	if buf.InFlightBatchCount() != DefaultMetricsBufferCapacity {
		t.Fatalf("InFlightBatchCount = %d, want %d", buf.InFlightBatchCount(), DefaultMetricsBufferCapacity)
	}

	// Evicted batches must already be purged from inFlight (Ack returns 0), while resident batches still Ack cleanly.
	if removed := buf.Ack(multiBatch.BatchID); removed != 0 {
		t.Fatalf("expected 0 removed for fully evicted multi-point batch, got %d", removed)
	}
	if removed := buf.Ack(evictedSingleBatchID); removed != 0 {
		t.Fatalf("expected 0 removed for evicted single-point batch, got %d", removed)
	}
	if removed := buf.Ack(latestBatchID); removed != 1 {
		t.Fatalf("expected 1 removed for resident latest batch, got %d", removed)
	}
	if buf.Len() != DefaultMetricsBufferCapacity-1 || buf.InFlightBatchCount() != DefaultMetricsBufferCapacity-1 {
		t.Fatalf("unexpected counts after resident Ack: Len=%d InFlight=%d", buf.Len(), buf.InFlightBatchCount())
	}
}

func TestRingBufferRejectsStaleConnGenNextBatch(t *testing.T) {
	t.Parallel()

	buf := NewMetricsRingBuffer(DefaultMetricsBufferCapacity)
	oldConnGen := buf.BeginConn()

	baseTS := AlignBucket30s(1797700000)
	buf.Push(protocol.MetricsPoint{BucketTS: baseTS, CPUPct: 25.0})
	buf.Push(protocol.MetricsPoint{BucketTS: baseTS + 30, CPUPct: 35.0})

	// Connection 1 disconnects and runs ResetInFlight() before a racing sampling goroutine
	// holding oldConnGen reaches NextBatch.
	afterResetGen := buf.ResetInFlight()
	if afterResetGen == oldConnGen {
		t.Fatalf("expected ResetInFlight to advance connGen, stayed %d", afterResetGen)
	}

	// Racing NextBatch call from the old connection generation (and zero generation) MUST be rejected
	// without marking any buffered points as in-flight.
	if _, ok := buf.NextBatch(oldConnGen, baseTS+60); ok {
		t.Fatal("expected NextBatch with stale connGen to be rejected")
	}
	if _, ok := buf.NextBatch(0, baseTS+60); ok {
		t.Fatal("expected NextBatch with zero connGen to be rejected")
	}
	if buf.InFlightBatchCount() != 0 {
		t.Fatalf("stale NextBatch polluted inFlight: count=%d", buf.InFlightBatchCount())
	}

	// Connection 2 starts via BeginConn(); even an afterResetGen token from before BeginConn is rejected,
	// and the active newConnGen receives all buffered points with zero gaps.
	newConnGen := buf.BeginConn()
	if _, ok := buf.NextBatch(afterResetGen, baseTS+60); ok {
		t.Fatal("expected pre-BeginConn generation to be rejected once new connection begins")
	}

	batch, ok := buf.NextBatch(newConnGen, baseTS+60)
	if !ok || len(batch.Points) != 2 {
		t.Fatalf("expected new connection to receive all 2 points without gap, got ok=%v len=%d", ok, len(batch.Points))
	}
	if batch.Points[0].BucketTS != baseTS || batch.Points[1].BucketTS != baseTS+30 {
		t.Fatalf("unexpected points on new connection: %+v", batch.Points)
	}
}

func newTestFixtureCollector(t *testing.T, nowFn func() time.Time) *Collector {
	t.Helper()
	root := t.TempDir()
	procRoot := filepath.Join(root, "proc")
	sysRoot := filepath.Join(root, "sys")
	etcRoot := filepath.Join(root, "etc")

	writeFixtureFile(t, filepath.Join(etcRoot, "os-release"), `PRETTY_NAME="Ubuntu 24.04.1 LTS"`)
	writeFixtureFile(t, filepath.Join(procRoot, "sys", "kernel", "osrelease"), "6.8.0-45-generic\n")
	writeFixtureFile(t, filepath.Join(procRoot, "cpuinfo"), "processor : 0\nmodel name : Test CPU\n")
	writeFixtureFile(t, filepath.Join(procRoot, "stat"), "cpu  1000 0 200 8800 0 0 0 0 0 0\n")
	writeFixtureFile(t, filepath.Join(procRoot, "loadavg"), "0.50 0.40 0.30 1/100 100\n")
	writeFixtureFile(t, filepath.Join(procRoot, "meminfo"), "MemTotal: 2097152 kB\nMemAvailable: 1048576 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n")
	writeFixtureFile(t, filepath.Join(procRoot, "mounts"), "/dev/sda1 / ext4 rw 0 0\n")
	writeFixtureFile(t, filepath.Join(procRoot, "diskstats"), "   8 0 sda 10 0 100 1 10 0 100 1 0 1 1\n")
	writeFixtureFile(t, filepath.Join(sysRoot, "block", "sda", "slaves", ".keep"), "")
	_ = exec.Command("rm", "-f", filepath.Join(sysRoot, "block", "sda", "slaves", ".keep")).Run()
	writeFixtureFile(t, filepath.Join(procRoot, "net", "dev"), "Inter-|\n face |\n  eth0: 50000 100 0 0 0 0 0 0 25000 80 0 0 0 0 0 0\n")
	writeFixtureFile(t, filepath.Join(procRoot, "net", "tcp"), "sl local rem st\n0: 0100007F:0050 00000000:0000 0A\n")
	writeFixtureFile(t, filepath.Join(procRoot, "net", "udp"), "sl local rem st\n")
	writeFixtureFile(t, filepath.Join(procRoot, "uptime"), "3600.00 7200.00\n")

	return NewCollector(CollectorOptions{
		ProcRoot:     procRoot,
		SysRoot:      sysRoot,
		EtcRoot:      etcRoot,
		RunRoot:      filepath.Join(root, "run"),
		RootDir:      root,
		AgentVersion: "v0.1.0",
		Arch:         "amd64",
		Now:          nowFn,
		Statfs: func(string) (MountStat, error) {
			return MountStat{DevID: 1, IsDir: true, Blocks: 1000000, Bfree: 600000, BlockSize: 4096}, nil
		},
		Interfaces: func() ([]InterfaceAddr, error) { return nil, nil },
	})
}

func TestAgentWSSHandshakeRealtimeDisconnectAnd30MinBackfill(t *testing.T) {
	t.Parallel()

	const validKey = "nm_TestKeyForWSSAndBackfillVerification12345"
	var simUnix atomic.Int64
	simUnix.Store(1797504000) // Aligned to 30s
	nowFn := func() time.Time {
		return time.Unix(simUnix.Load(), 0).UTC()
	}

	collector := newTestFixtureCollector(t, nowFn)

	upgrader := websocket.Upgrader{
		CheckOrigin: func(*http.Request) bool { return true },
	}

	var (
		mu             sync.Mutex
		acceptConns    = true
		dropBeforeAck  = true
		connCount      int
		hellos         []protocol.HelloPayload
		realtimes      []protocol.RealtimeMetrics
		batches        []protocol.MetricsBatchPayload
		ackedBatches   []string
		pongReceived   atomic.Bool
		unknownIgnored atomic.Bool
	)

	batchAckedCh := make(chan protocol.MetricsBatchPayload, 4)
	firstConnReadyCh := make(chan struct{})
	var firstConnOnce sync.Once

	var activeServerConnsMu sync.Mutex
	var activeServerConns []*websocket.Conn

	closeAllServerConns := func() {
		activeServerConnsMu.Lock()
		conns := activeServerConns
		activeServerConns = nil
		activeServerConnsMu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	}

	// Use httptest.NewTLSServer to test real WSS (TLS) transport (AC-45)!
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != protocol.AgentWSPath {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+validKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"INVALID_AGENT_KEY","message":"agent key 无效或已吊销"}}`))
			return
		}
		if r.Header.Get(protocol.HeaderProtocolVersion) != "1" {
			w.WriteHeader(http.StatusUpgradeRequired)
			return
		}

		mu.Lock()
		allowed := acceptConns
		if allowed {
			connCount++
		}
		currConnNum := connCount
		mu.Unlock()

		if !allowed {
			http.Error(w, "panel restarting", http.StatusBadGateway)
			return
		}

		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		activeServerConnsMu.Lock()
		activeServerConns = append(activeServerConns, ws)
		activeServerConnsMu.Unlock()
		defer ws.Close()

		ws.SetPongHandler(func(string) error {
			pongReceived.Store(true)
			return nil
		})

		for {
			_, raw, err := ws.ReadMessage()
			if err != nil {
				return
			}
			env, err := protocol.UnmarshalEnvelope(raw)
			if err != nil {
				t.Errorf("server UnmarshalEnvelope error: %v", err)
				return
			}

			switch env.Type {
			case protocol.TypeHello:
				var h protocol.HelloPayload
				if err := env.DecodePayload(&h); err != nil {
					t.Errorf("decode hello: %v", err)
					return
				}
				mu.Lock()
				hellos = append(hellos, h)
				mu.Unlock()

				// Send welcome with adversarial interval values (9999s) + clock skew (120s)
				// to verify Agent ignores remote interval overrides (AC-44) and logs clock skew warning.
				welcomeRaw, _ := protocol.MarshalEnvelope(protocol.TypeWelcome, simUnix.Load()-120, protocol.WelcomePayload{
					MachineID:           "0198c4a1-1111-7000-8000-000000000001",
					ServerTime:          simUnix.Load() - 120,
					RealtimeIntervalSec: 9999,
					MetricsIntervalSec:  9999,
					PingIntervalSec:     9999,
				})
				_ = ws.WriteMessage(websocket.TextMessage, welcomeRaw)

				// Send Ping control frame and an unknown message type ("exec_shell") to verify
				// Pong response and AC-44 safe ignore without disconnect.
				_ = ws.WriteControl(websocket.PingMessage, []byte("hb"), time.Now().Add(2*time.Second))
				unknownRaw := []byte(`{"v":1,"type":"exec_shell","ts":1797504000,"payload":{"cmd":"whoami"}}`)
				_ = ws.WriteMessage(websocket.TextMessage, unknownRaw)

			case protocol.TypeRealtime:
				var rt protocol.RealtimeMetrics
				if err := env.DecodePayload(&rt); err != nil {
					t.Errorf("decode realtime: %v", err)
					return
				}
				mu.Lock()
				realtimes = append(realtimes, rt)
				rtCount := len(realtimes)
				mu.Unlock()
				if currConnNum == 1 && rtCount >= 2 {
					unknownIgnored.Store(true)
					firstConnOnce.Do(func() { close(firstConnReadyCh) })
				}

			case protocol.TypeMetricsBatch:
				var mb protocol.MetricsBatchPayload
				if err := env.DecodePayload(&mb); err != nil {
					t.Errorf("decode metrics_batch: %v", err)
					return
				}
				mu.Lock()
				shouldDrop := dropBeforeAck
				if shouldDrop {
					dropBeforeAck = false
				}
				batches = append(batches, mb)
				mu.Unlock()

				if shouldDrop {
					// Simulate network drop right after panel received batch BEFORE ack reached agent (§5)!
					_ = ws.Close()
					return
				}

				ackRaw, _ := protocol.MarshalEnvelope(protocol.TypeAck, simUnix.Load(), protocol.AckPayload{
					BatchID:       mb.BatchID,
					AcceptedCount: len(mb.Points),
				})
				_ = ws.WriteMessage(websocket.TextMessage, ackRaw)
				mu.Lock()
				ackedBatches = append(ackedBatches, mb.BatchID)
				mu.Unlock()
				select {
				case batchAckedCh <- mb:
				default:
				}
			}
		}
	}))
	defer srv.Close()

	cfg, err := LoadConfig(LoadOptions{
		LookupEnv: func(k string) (string, bool) {
			switch k {
			case "NANAKO_SERVER_URL":
				return srv.URL, true // https://127.0.0.1:<port> -> wss://127.0.0.1:<port>/api/v1/agent/ws
			case "NANAKO_AGENT_KEY":
				return validKey, true
			default:
				return "", false
			}
		},
		SkipDefaultEnvFile: true,
	})
	if err != nil {
		t.Fatalf("LoadConfig TLS URL: %v", err)
	}
	if !strings.HasPrefix(cfg.WebSocketURL, "wss://") {
		t.Fatalf("expected wss:// URL, got %q", cfg.WebSocketURL)
	}

	var logBuf syncBuffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	fastBackoff := &Backoff{
		Initial:    20 * time.Millisecond,
		Max:        60 * time.Millisecond,
		AuthMin:    200 * time.Millisecond,
		JitterFrac: 0,
		RandFloat:  func() float64 { return 0.5 },
	}
	tlsClientConfig := srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	if tlsClientConfig == nil {
		tlsClientConfig = &tls.Config{InsecureSkipVerify: true}
	}

	ag := New(cfg, collector, logger, Options{
		RealtimeInterval: 25 * time.Millisecond,
		Dialer: &websocket.Dialer{
			TLSClientConfig:  tlsClientConfig,
			HandshakeTimeout: 2 * time.Second,
		},
		Backoff: fastBackoff,
		Now:     nowFn,
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- ag.Run(ctx)
	}()

	// 1. Wait for initial WSS connection, hello, immediate realtime, Ping->Pong, and unknown type ignore.
	select {
	case <-firstConnReadyCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for initial WSS hello + realtime frames")
	}
	if !pongReceived.Load() {
		t.Fatal("expected Agent to answer WebSocket Ping with Pong")
	}
	if !unknownIgnored.Load() {
		t.Fatal("expected Agent to stay connected after receiving unknown message type")
	}

	// 2. Simulate 32-minute panel outage (64 buckets of 30s > AC-26 30-minute requirement!).
	mu.Lock()
	acceptConns = false
	mu.Unlock()
	closeAllServerConns()

	// Advance simulated time across 64 distinct 30-second buckets while panel is offline.
	baseDisconnectTS := AlignBucket30s(simUnix.Load())
	for step := 1; step <= 64; step++ {
		simUnix.Store(baseDisconnectTS + int64(step)*30 + 2)
		ag.sampleOnce()
	}
	// Advance one more bucket boundary so bucket #64 is finalized into the ring buffer.
	simUnix.Store(baseDisconnectTS + 65*30 + 2)
	ag.sampleOnce()

	if ag.BufferLen() < 64 {
		t.Fatalf("expected >= 64 buffered 30s points during 32-minute outage, got %d", ag.BufferLen())
	}

	// 3. Bring fake panel back online:
	// - First reconnect drops right after receiving metrics_batch BEFORE ack (testing at-least-once retry).
	// - Second reconnect receives the retransmitted metrics_batch and returns ack.
	mu.Lock()
	acceptConns = true
	mu.Unlock()

	var ackedBatch protocol.MetricsBatchPayload
	select {
	case ackedBatch = <-batchAckedCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for reconnected metrics_batch backfill & ack")
	}

	// Verify at-least-once retry happened (server saw batch twice: 1st dropped before ack, 2nd acked).
	mu.Lock()
	totalBatchesReceived := len(batches)
	firstHello := hellos[0]
	mu.Unlock()
	if totalBatchesReceived < 2 {
		t.Fatalf("expected batch retransmission after unacked disconnect, got %d batches", totalBatchesReceived)
	}
	if firstHello.SystemInfo.OSName != "Ubuntu 24.04.1 LTS" {
		t.Fatalf("unexpected hello OSName: %q", firstHello.SystemInfo.OSName)
	}

	// Verify backfilled points cover all 64 continuous 30-second buckets with zero gaps!
	if len(ackedBatch.Points) < 64 {
		t.Fatalf("expected >= 64 backfilled points, got %d", len(ackedBatch.Points))
	}
	for i := 0; i < len(ackedBatch.Points); i++ {
		pt := ackedBatch.Points[i]
		if pt.BucketTS%30 != 0 {
			t.Fatalf("point %d bucket_ts %d not 30s-aligned", i, pt.BucketTS)
		}
		if i > 0 && pt.BucketTS != ackedBatch.Points[i-1].BucketTS+30 {
			t.Fatalf("gap detected in backfilled 30s series between %d and %d",
				ackedBatch.Points[i-1].BucketTS, pt.BucketTS)
		}
	}

	// Wait briefly for Agent to process the ack frame and verify ring buffer was drained.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && ag.BufferLen() != 0 {
		time.Sleep(15 * time.Millisecond)
	}
	if ag.BufferLen() != 0 {
		t.Fatalf("expected ring buffer drained to 0 after ack, got %d", ag.BufferLen())
	}

	cancel()
	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("Agent.Run returned unexpected error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Agent.Run graceful shutdown")
	}

	// Security & observability assertions on logs:
	logs := logBuf.String()
	if strings.Contains(logs, validKey) {
		t.Fatalf("agent key leaked into logs (AC-46)!\n%s", logs)
	}
	if !strings.Contains(logs, "clock skew exceeds 60s threshold") {
		t.Fatalf("expected clock skew warning in logs, got:\n%s", logs)
	}
}

func TestAgentHTTP401TriggersAuthRejectionBackoff(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"code":    "INVALID_AGENT_KEY",
				"message": "agent key 无效或已吊销",
			},
		})
	}))
	defer srv.Close()

	cfg, err := LoadConfig(LoadOptions{
		LookupEnv: func(k string) (string, bool) {
			switch k {
			case "NANAKO_SERVER_URL":
				return srv.URL, true
			case "NANAKO_AGENT_KEY":
				return "nm_RevokedKey999999999999999999999999", true
			default:
				return "", false
			}
		},
		InsecureHTTPFlag:   true,
		SkipDefaultEnvFile: true,
	})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	collector := newTestFixtureCollector(t, time.Now)
	ag := New(cfg, collector, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	authRejected, runErr := ag.runSingleSession(ctx)
	if runErr == nil {
		t.Fatal("expected handshake error on HTTP 401")
	}
	if !authRejected {
		t.Fatalf("expected authRejected=true on HTTP 401, err=%v", runErr)
	}
}

func TestCloseSuperseded4000Triggers30sBackoffFloorAndPrimeSkipsZeroDeltaSample(t *testing.T) {
	t.Parallel()

	// 1. Verify CollectInstantRealtime (used right after Prime() for initial hello->realtime)
	// does not consume or overwrite Prime()'s cumulative CPU/network baseline.
	currTime := time.Unix(1797800000, 0).UTC()
	collector := newTestFixtureCollector(t, func() time.Time { return currTime })
	collector.Prime()

	// Advance /proc/stat right after Prime(), then call CollectInstantRealtime at +5ms:
	// CollectInstantRealtime must return gauges without resetting prevCPU/prevRateAt, so the
	// real 2s tick still computes the full delta from Prime().
	writeFixtureFile(t, filepath.Join(collector.opts.ProcRoot, "stat"), "cpu  1200 0 200 9000 0 0 0 0 0 0\n")
	currTime = currTime.Add(5 * time.Millisecond)
	instant := collector.CollectInstantRealtime()
	if instant.MemTotalBytes == 0 || instant.CPUPct != 0 {
		t.Fatalf("unexpected instant snapshot: %+v", instant)
	}

	currTime = time.Unix(1797800002, 0).UTC()
	firstTick := collector.CollectRealtime()
	// Prime had total=10000, idle=8800; now total=10400, idle=9000 -> delta_total=400, delta_idle=200 -> 50.0%.
	if firstTick.CPUPct != 50.0 {
		t.Fatalf("expected first 2s tick CPUPct=50.0 from Prime baseline, got %.2f", firstTick.CPUPct)
	}

	// 2. Verify Close 4000 (superseded) from panel returns authRejected=true so backoff applies 30s floor.
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		// Read hello, send welcome (which resets attempt=0), then close with 4000 superseded.
		_, _, _ = ws.ReadMessage()
		welcomeRaw, _ := protocol.MarshalEnvelope(protocol.TypeWelcome, 1797800002, protocol.WelcomePayload{
			MachineID:  "m-1",
			ServerTime: 1797800002,
		})
		_ = ws.WriteMessage(websocket.TextMessage, welcomeRaw)
		_ = ws.WriteControl(
			websocket.CloseMessage,
			websocket.FormatCloseMessage(protocol.CloseSuperseded, protocol.ReasonSuperseded),
			time.Now().Add(time.Second),
		)
	}))
	defer srv.Close()

	cfg, err := LoadConfig(LoadOptions{
		LookupEnv: func(k string) (string, bool) {
			switch k {
			case "NANAKO_SERVER_URL":
				return srv.URL, true
			case "NANAKO_AGENT_KEY":
				return "nm_DuplicateKeyAcrossTwoMachines12345678", true
			default:
				return "", false
			}
		},
		InsecureHTTPFlag:   true,
		SkipDefaultEnvFile: true,
	})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	bo := NewBackoff()
	bo.RandFloat = func() float64 { return 0.5 }
	ag := New(cfg, collector, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), Options{
		Backoff: bo,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	authRejected, runErr := ag.runSingleSession(ctx)
	if runErr == nil || !authRejected {
		t.Fatalf("expected Close 4000 superseded to return authRejected=true, got authRejected=%v err=%v", authRejected, runErr)
	}
	if wait := bo.Next(authRejected); wait != 30*time.Second {
		t.Fatalf("expected 30s backoff floor after Close 4000 superseded, got %v", wait)
	}
}

func TestAgentBinaryDoesNotImportOSExecAC44(t *testing.T) {
	t.Parallel()

	// Enforce AC-44 at test time: cmd/nanako-agent must not link os/exec on current OS or linux/amd64 or linux/arm64.
	targets := []struct {
		goos   string
		goarch string
	}{
		{"linux", "amd64"},
		{"linux", "arm64"},
	}

	for _, target := range targets {
		cmd := exec.Command("go", "list", "-deps", "github.com/Nanako1900/NanakoMonitor/cmd/nanako-agent")
		cmd.Env = append(cmd.Environ(), "CGO_ENABLED=0", "GOOS="+target.goos, "GOARCH="+target.goarch)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go list -deps (%s/%s): %v", target.goos, target.goarch, err)
		}
		for _, pkg := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if strings.TrimSpace(pkg) == "os/exec" {
				t.Fatalf("AC-44 violation: cmd/nanako-agent transitively imports os/exec on %s/%s", target.goos, target.goarch)
			}
		}
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

package agent

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

var errTestLoss = errors.New("no reply")

func icmpTarget(id string) protocol.PingTarget {
	return protocol.PingTarget{TargetID: id, Type: protocol.ProbeTypeICMP, Address: "192.0.2.1"}
}

type recordSink struct {
	mu   sync.Mutex
	recs []protocol.PingRecord
}

func (s *recordSink) add(r protocol.PingRecord) {
	s.mu.Lock()
	s.recs = append(s.recs, r)
	s.mu.Unlock()
}

func (s *recordSink) take() []protocol.PingRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.recs
	s.recs = nil
	return out
}

// newTestPinger runs against a controllable fake target. It must be used inside a synctest bubble, where
// minutes pass instantly.
func newTestPinger(probe probeFunc) (*Pinger, *recordSink) {
	sink := &recordSink{}
	p := NewPinger(sink.add, slog.New(slog.DiscardHandler))
	p.newProbe = func() probeFunc { return probe }
	return p, sink
}

// fullMinutes advances to just after a minute boundary, then collects n complete minutes.
func fullMinutes(sink *recordSink, n int) []protocol.PingRecord {
	now := time.Now()
	time.Sleep(now.Truncate(time.Minute).Add(time.Minute + 3*time.Second).Sub(now))
	sink.take()
	time.Sleep(time.Duration(n) * time.Minute)
	return sink.take()
}

// TestPinger_LossAndDelay_AC35 emulates `netem loss 20%` and `netem delay 100ms` for 10 minutes each.
func TestPinger_LossAndDelay_AC35(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		rng := rand.New(rand.NewPCG(1, 2))
		loss, delay := 0.0, time.Duration(0)
		p, sink := newTestPinger(func(ctx context.Context, _ protocol.PingTarget) (time.Duration, error) {
			mu.Lock()
			lost, rtt := rng.Float64() < loss, 30*time.Millisecond+delay+time.Duration(rng.Int64N(int64(4*time.Millisecond)))
			mu.Unlock()
			if lost {
				<-ctx.Done()
				return 0, ctx.Err()
			}
			time.Sleep(rtt)
			return rtt, nil
		})
		defer p.Close()
		p.SetTargets([]protocol.PingTarget{icmpTarget("t")})

		measure := func(l float64, d time.Duration) (avgLoss, avgRTT float64) {
			mu.Lock()
			loss, delay = l, d
			mu.Unlock()
			recs := fullMinutes(sink, 10)
			if len(recs) != 10 {
				t.Fatalf("got %d records in 10 minutes, want 10", len(recs))
			}
			for i, r := range recs {
				if r.SentCount != 60 || r.BucketTS%60 != 0 || (i > 0 && r.BucketTS != recs[i-1].BucketTS+60) {
					t.Fatalf("record %d is not a contiguous minute of 60 probes: %+v", i, r)
				}
				avgLoss += r.LossRate / 10
				avgRTT += *r.AvgRTTMs / 10
			}
			return avgLoss, avgRTT
		}

		baseLoss, baseRTT := measure(0, 0)
		lossPct, _ := measure(0.2, 0)
		_, delayedRTT := measure(0, 100*time.Millisecond)
		t.Logf("baseline loss=%.2f%% rtt=%.2fms; loss 20%% -> %.2f%%; delay 100ms -> +%.2fms", baseLoss, baseRTT, lossPct, delayedRTT-baseRTT)
		if baseLoss != 0 {
			t.Errorf("baseline loss = %.2f%%, want 0", baseLoss)
		}
		if lossPct < 15 || lossPct > 25 {
			t.Errorf("loss = %.2f%%, want 15..25", lossPct)
		}
		if d := delayedRTT - baseRTT; d < 90 || d > 110 {
			t.Errorf("added latency = %.2fms, want 90..110", d)
		}
	})
}

func TestPinger_UnreachableTargetReports100PercentLoss_AC36(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, sink := newTestPinger(func(context.Context, protocol.PingTarget) (time.Duration, error) { return 0, errTestLoss })
		defer p.Close()
		p.SetTargets([]protocol.PingTarget{icmpTarget("t")})

		recs := fullMinutes(sink, 1)
		if len(recs) != 1 {
			t.Fatalf("got %d records, want 1", len(recs))
		}
		raw, _ := json.Marshal(recs[0])
		for _, want := range []string{`"sent_count":60`, `"loss_count":60`, `"loss_rate":100`, `"min_rtt_ms":null`, `"avg_rtt_ms":null`, `"max_rtt_ms":null`, `"jitter_ms":null`} {
			if !strings.Contains(string(raw), want) {
				t.Errorf("record %s lacks %s", raw, want)
			}
		}
	})
}

func TestPinger_SetTargetsStartsRestartsAndStops_AC33(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		probes := map[string]int{} // by address
		p, sink := newTestPinger(func(_ context.Context, target protocol.PingTarget) (time.Duration, error) {
			mu.Lock()
			probes[target.Address]++
			mu.Unlock()
			return time.Millisecond, nil
		})
		defer p.Close()
		count := func(addr string) int {
			mu.Lock()
			defer mu.Unlock()
			return probes[addr]
		}

		keep, change, drop := icmpTarget("keep"), icmpTarget("change"), icmpTarget("drop")
		keep.Address, change.Address, drop.Address = "192.0.2.10", "192.0.2.11", "192.0.2.12"
		p.SetTargets([]protocol.PingTarget{keep, change, drop,
			{TargetID: "bad", Type: "exec", Address: "192.0.2.13"},
			{TargetID: "bad2", Type: protocol.ProbeTypeICMP, Address: "$(reboot)"},
		})
		fullMinutes(sink, 1)
		if count("192.0.2.12") == 0 || count("192.0.2.13") != 0 || count("$(reboot)") != 0 {
			t.Fatalf("unexpected probes: %v", probes)
		}

		time.Sleep(30 * time.Second)
		changed := change
		changed.Address = "192.0.2.21"
		p.SetTargets([]protocol.PingTarget{keep, changed})
		synctest.Wait()
		oldChange, oldDrop := count(change.Address), count(drop.Address)
		time.Sleep(2 * time.Second)
		if count(changed.Address) == 0 {
			t.Error("the changed target was not probed within 2s")
		}

		time.Sleep(time.Minute)
		if count(change.Address) != oldChange || count(drop.Address) != oldDrop {
			t.Error("stopped probes kept running")
		}
		sent := map[string]int{}
		for _, r := range sink.take() {
			sent[r.TargetID] = r.SentCount
		}
		// The change hit second 33 of the minute: "keep" is untouched, "change" only counts its new address,
		// and "drop" reports nothing for the minute it was removed in.
		if sent["keep"] != 60 || sent["change"] < 25 || sent["change"] > 28 || sent["drop"] != 0 {
			t.Errorf("sent counts = %v", sent)
		}

		p.SetTargets(nil)
		before := count(keep.Address)
		time.Sleep(time.Minute)
		if count(keep.Address) != before || len(sink.take()) != 0 {
			t.Error("probes or records after all targets were removed")
		}
	})
}

// A machine that may not open ICMP sockets must not look like a network outage.
func TestPinger_MissingPermissionIsNotLoss(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, sink := newTestPinger(func(context.Context, protocol.PingTarget) (time.Duration, error) { return 0, errProbeNotPermitted })
		defer p.Close()
		p.SetTargets([]protocol.PingTarget{icmpTarget("t")})
		if recs := fullMinutes(sink, 2); len(recs) != 0 {
			t.Fatalf("got records %+v, want none", recs)
		}
	})
}

func TestPingMinuteSummarize(t *testing.T) {
	m := &pingMinute{bucketTS: 120, results: []float64{10, 14, lostProbe, 11, unsentProbe, 11}}
	rec, ok := m.summarize("t")
	// Jitter is the mean of |14-10|, |11-14| and |11-11|.
	if !ok || rec.SentCount != 5 || rec.LossCount != 1 || rec.LossRate != 20 ||
		*rec.MinRTTMs != 10 || *rec.AvgRTTMs != 11.5 || *rec.MaxRTTMs != 14 || *rec.JitterMs != 2.33 {
		raw, _ := json.Marshal(rec)
		t.Fatalf("unexpected summary: %s", raw)
	}
	m = &pingMinute{results: []float64{lostProbe, 7}}
	if rec, _ := m.summarize("t"); *rec.JitterMs != 0 {
		t.Fatalf("jitter of a single reply = %v, want 0", *rec.JitterMs)
	}
}

func TestPingBuffer_RetentionBatchingAndRetransmit_AC26(t *testing.T) {
	b := &PingBuffer{}
	for m := range 70 {
		for _, id := range []string{"c", "a", "b", "e", "d", "f"} {
			b.Push(protocol.PingRecord{TargetID: id, BucketTS: int64(m) * 60, SentCount: 60})
		}
	}
	if b.Len() != 60*6 {
		t.Fatalf("buffer holds %d records, want the last 60 minutes of 6 targets", b.Len())
	}

	gen := b.BeginConn()
	first, ok1 := b.NextBatch(gen, 1000)
	second, ok2 := b.NextBatch(gen, 1000)
	_, ok3 := b.NextBatch(gen, 1000)
	if !ok1 || !ok2 || ok3 || len(first.Records) != 300 || len(second.Records) != 60 || first.BatchID == second.BatchID {
		t.Fatalf("batches = %d, %d (third: %v), want 300, 60 and no third", len(first.Records), len(second.Records), ok3)
	}
	if r := first.Records[0]; r.BucketTS != 600 || r.TargetID != "a" || second.Records[0].BucketTS <= first.Records[299].BucketTS {
		t.Fatalf("batches are not in ascending order, first record: %+v", r)
	}
	if n := b.Ack(first.BatchID); n != 300 || b.Len() != 60 {
		t.Fatalf("ack removed %d, left %d", n, b.Len())
	}
	if n := b.Ack(""); n != 0 {
		t.Fatalf("empty ack removed %d records", n)
	}

	// The second batch was never acknowledged, so the next connection sends it again.
	newGen := b.BeginConn()
	if _, ok := b.NextBatch(gen, 1001); ok {
		t.Fatal("a stale connection must not take records")
	}
	again, _ := b.NextBatch(newGen, 1001)
	if len(again.Records) != 60 || again.Records[0] != second.Records[0] {
		t.Fatalf("retransmitted %d records, want the same 60", len(again.Records))
	}
}

func TestNetProbe_TCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	got := make(chan int, 2)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			n, _ := conn.Read(make([]byte, 1))
			got <- n
			_ = conn.Close()
		}
	}()

	probe := newNetProbe()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, address := range []string{"127.0.0.1", "localhost"} {
		rtt, err := probe(ctx, protocol.PingTarget{TargetID: "t", Type: protocol.ProbeTypeTCP, Address: address, Port: &port})
		if err != nil || rtt <= 0 {
			if address == "localhost" { // may resolve to ::1 only, where nothing listens
				continue
			}
			t.Fatalf("probe %s: rtt=%v err=%v", address, rtt, err)
		}
		if n := <-got; n != 0 {
			t.Fatal("the probe sent data to the target")
		}
	}

	_ = ln.Close()
	if _, err := probe(ctx, protocol.PingTarget{TargetID: "t", Type: protocol.ProbeTypeTCP, Address: "127.0.0.1", Port: &port}); err == nil {
		t.Fatal("a refused connection must count as loss")
	}
	// The resolver rejects this name by itself, so the result does not depend on the local DNS server.
	if _, err := newNetProbe()(ctx, protocol.PingTarget{TargetID: "t", Type: protocol.ProbeTypeICMP, Address: "no..such.host"}); err == nil || errors.Is(err, errProbeNotPermitted) {
		t.Fatalf("a failed lookup must count as loss, got %v", err)
	}
}

func TestNetProbe_ICMPLoopback(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "::1"} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		rtt, err := probeICMP(ctx, netip.MustParseAddr(ip))
		if errors.Is(err, errProbeNotPermitted) {
			t.Skip("needs root or CAP_NET_RAW; covered by scripts/ci/test-agent-ping-netem.sh")
		}
		if err != nil {
			if ip == "::1" {
				t.Logf("IPv6 loopback unavailable: %v", err)
				continue
			}
			t.Fatalf("ping %s: %v", ip, err)
		}
		t.Logf("ping %s: %v", ip, rtt)
	}
}

func TestEchoRequestChecksum(t *testing.T) {
	b := echoRequest(icmpv4EchoRequest, 0x12345678, 0xdeadbeefcafef00d)
	if len(b) != 64 || b[0] != 8 || b[1] != 0 || binary.BigEndian.Uint32(b[4:]) != 0x12345678 {
		t.Fatalf("unexpected header % x", b[:8])
	}
	if internetChecksum(b) != 0 { // a packet including its own checksum sums to zero
		t.Fatalf("checksum does not verify: % x", b[:8])
	}
	if b := echoRequest(icmpv6EchoRequest, 1, 2); b[0] != 128 || b[2] != 0 || b[3] != 0 {
		t.Fatalf("unexpected ICMPv6 header % x", b[:8])
	}
}

// TestAgentRetransmitsPingBatchUntilAcked drives a real Agent against a fake panel that drops the first
// connection without acknowledging (AC-26).
func TestAgentRetransmitsPingBatchUntilAcked(t *testing.T) {
	batches := make(chan protocol.PingBatchPayload, 4)
	var conns atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		first := conns.Add(1) == 1
		for {
			_, data, err := c.ReadMessage()
			if err != nil {
				return
			}
			env, _ := protocol.UnmarshalEnvelope(data)
			switch env.Type {
			case protocol.TypeHello:
				raw, _ := protocol.MarshalEnvelope(protocol.TypeWelcome, time.Now().Unix(), protocol.WelcomePayload{ServerTime: time.Now().Unix()})
				_ = c.WriteMessage(websocket.TextMessage, raw)
			case protocol.TypePingBatch:
				var batch protocol.PingBatchPayload
				_ = env.DecodePayload(&batch)
				batches <- batch
				if first {
					return
				}
				raw, _ := protocol.MarshalEnvelope(protocol.TypeAck, time.Now().Unix(), protocol.AckPayload{BatchID: batch.BatchID, AcceptedCount: 1})
				_ = c.WriteMessage(websocket.TextMessage, raw)
			}
		}
	}))
	defer srv.Close()

	a := New(Config{WebSocketURL: "ws" + strings.TrimPrefix(srv.URL, "http"), AgentKey: "k"}, nil, slog.New(slog.DiscardHandler),
		Options{RealtimeInterval: 20 * time.Millisecond, Backoff: &Backoff{Initial: 10 * time.Millisecond, Max: 10 * time.Millisecond}})
	a.pingBuffer.Push(protocol.PingRecord{TargetID: "t", BucketTS: 1797504480, SentCount: 60, LossCount: 60, LossRate: 100})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); _ = a.Run(ctx) }()
	defer func() { cancel(); <-done }()

	for i := range 2 {
		select {
		case b := <-batches:
			if len(b.Records) != 1 || b.Records[0].BucketTS != 1797504480 {
				t.Fatalf("batch %d = %+v", i, b)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("batch %d not received", i)
		}
	}
	for deadline := time.Now().Add(5 * time.Second); a.pingBuffer.Len() != 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the acknowledged record stayed in the buffer")
		}
	}
}

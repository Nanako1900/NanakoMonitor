package agent

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

const (
	pingInterval     = time.Second
	pingTimeout      = time.Second
	pingBucketStep   = int64(protocol.DefaultPingIntervalSec)
	dnsRefreshPeriod = time.Minute

	// maxPingTargets bounds what a misbehaving panel can make this machine probe. The design size is 30.
	maxPingTargets = 200
)

// probeFunc sends one probe and returns its round-trip time. Any error counts as a lost probe, except
// errProbeNotPermitted, which means nothing was sent.
type probeFunc func(ctx context.Context, target protocol.PingTarget) (time.Duration, error)

var errProbeNotPermitted = errors.New("opening an ICMP socket requires root or CAP_NET_RAW")

// Pinger probes every effective target once per second and emits one PingRecord per target and minute
// (agent-ws-protocol.md §3.4). It keeps running on the last received target list while disconnected (AC-26).
type Pinger struct {
	newProbe func() probeFunc // one per target, so each has its own DNS cache
	emit     func(protocol.PingRecord)
	logger   *slog.Logger

	mu      sync.Mutex
	running map[string]*pingRunner
	closed  bool
	wg      sync.WaitGroup
}

// NewPinger creates a Pinger that passes finished records to emit.
func NewPinger(emit func(protocol.PingRecord), logger *slog.Logger) *Pinger {
	return &Pinger{
		newProbe: newNetProbe,
		emit:     emit,
		logger:   logger,
		running:  make(map[string]*pingRunner),
	}
}

// SetTargets makes the running probes match targets: new ones start, changed ones restart, and missing
// ones stop at once, dropping their unfinished minute (agent-ws-protocol.md §4.2, AC-33). The panel is not
// trusted blindly: anything that is not a plain ICMP/TCP target is ignored (AC-44).
func (p *Pinger) SetTargets(targets []protocol.PingTarget) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}

	wanted := make(map[string]protocol.PingTarget, len(targets))
	for _, t := range targets {
		if !t.Valid() || len(wanted) >= maxPingTargets {
			p.logger.Warn("ignoring invalid or excess ping target", slog.String("target_id", t.TargetID))
			continue
		}
		wanted[t.TargetID] = t
	}
	for id, r := range p.running {
		if t, ok := wanted[id]; !ok || !sameTarget(t, r.target) {
			close(r.stop)
			delete(p.running, id)
		}
	}
	for id, t := range wanted {
		if _, ok := p.running[id]; ok {
			continue
		}
		r := &pingRunner{pinger: p, target: t, probe: p.newProbe(), stop: make(chan struct{})}
		p.running[id] = r
		p.wg.Add(1)
		go r.run()
	}
}

// Close stops all probes and waits for the ones in flight, which takes at most pingTimeout.
func (p *Pinger) Close() {
	p.mu.Lock()
	p.closed = true
	for id, r := range p.running {
		close(r.stop)
		delete(p.running, id)
	}
	p.mu.Unlock()
	p.wg.Wait()
}

func sameTarget(a, b protocol.PingTarget) bool {
	return a.Type == b.Type && a.Address == b.Address &&
		(a.Port == nil) == (b.Port == nil) && (a.Port == nil || *a.Port == *b.Port)
}

// pingRunner probes a single target until stop is closed.
type pingRunner struct {
	pinger *Pinger
	target protocol.PingTarget
	probe  probeFunc
	stop   chan struct{}

	warnOnce sync.Once
}

func (r *pingRunner) run() {
	defer r.pinger.wg.Done()

	// Each target gets a fixed random offset within the second so that probes do not go out in bursts.
	// Probes follow the wall clock, which yields exactly 60 per full minute unless the clock is stepped.
	phase := rand.N(pingInterval)
	next := nextTick(time.Now(), phase)
	minute := newPingMinute(next)
	for {
		timer := time.NewTimer(time.Until(next))
		select {
		case <-r.stop:
			timer.Stop()
			return
		case <-timer.C:
		}

		if m := newPingMinute(next); m.bucketTS != minute.bucketTS {
			r.finish(minute)
			minute = m
		}
		r.send(minute)

		next = next.Add(pingInterval)
		// Resynchronize after a stall, a suspend, or a wall clock step.
		if now := time.Now().Round(0); next.Before(now) || next.After(now.Add(2*pingInterval)) {
			next = nextTick(now, phase)
		}
	}
}

// nextTick returns the first wall clock instant after now that lies phase into a second. Dropping the
// monotonic reading (Round(0)) keeps the schedule on the wall clock when NTP steps it.
func nextTick(now time.Time, phase time.Duration) time.Time {
	now = now.Round(0)
	t := now.Truncate(pingInterval).Add(phase)
	if !t.After(now) {
		t = t.Add(pingInterval)
	}
	return t
}

func (r *pingRunner) send(m *pingMinute) {
	slot := m.reserve()
	r.pinger.wg.Add(1)
	m.pending.Add(1)
	go func() {
		defer r.pinger.wg.Done()
		defer m.pending.Done()
		ctx, cancel := context.WithTimeout(context.Background(), pingTimeout)
		defer cancel()
		rtt, err := r.probe(ctx, r.target)
		switch {
		case errors.Is(err, errProbeNotPermitted):
			// Reporting this as packet loss would blame the network for a local setup problem.
			r.warnOnce.Do(func() {
				r.pinger.logger.Error("cannot probe target", slog.String("target_id", r.target.TargetID), slog.Any("error", err))
			})
		case err != nil:
			m.record(slot, lostProbe)
		default:
			m.record(slot, float64(rtt)/float64(time.Millisecond))
		}
	}()
}

// finish emits a completed minute once its last probes have returned. It does not depend on stop: the
// minute is complete even if the target is removed right after it.
func (r *pingRunner) finish(m *pingMinute) {
	r.pinger.wg.Add(1)
	go func() {
		defer r.pinger.wg.Done()
		m.pending.Wait()
		if rec, ok := m.summarize(r.target.TargetID); ok {
			r.pinger.emit(rec)
		}
	}()
}

const (
	lostProbe   = -1.0
	unsentProbe = -2.0
)

// pingMinute collects the results of one target within one minute, in sending order.
type pingMinute struct {
	bucketTS int64
	pending  sync.WaitGroup

	mu      sync.Mutex
	results []float64 // RTT in ms, lostProbe or unsentProbe
}

func newPingMinute(at time.Time) *pingMinute {
	return &pingMinute{bucketTS: at.Unix() / pingBucketStep * pingBucketStep}
}

func (m *pingMinute) reserve() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.results = append(m.results, unsentProbe)
	return len(m.results) - 1
}

func (m *pingMinute) record(slot int, result float64) {
	m.mu.Lock()
	m.results[slot] = result
	m.mu.Unlock()
}

// summarize computes the per-minute statistics. Jitter is the mean absolute difference between
// consecutive successful RTTs. At 100% loss the record is still produced, with null latencies (AC-36).
func (m *pingMinute) summarize(targetID string) (protocol.PingRecord, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec := protocol.PingRecord{TargetID: targetID, BucketTS: m.bucketTS}
	minMs, maxMs := math.Inf(1), 0.0
	var sum, diffSum, prev float64
	received := 0
	for _, ms := range m.results {
		if ms == unsentProbe {
			continue
		}
		rec.SentCount++
		if ms == lostProbe {
			rec.LossCount++
			continue
		}
		if received > 0 {
			diffSum += math.Abs(ms - prev)
		}
		received++
		prev = ms
		sum += ms
		minMs, maxMs = min(minMs, ms), max(maxMs, ms)
	}
	if rec.SentCount == 0 {
		return rec, false
	}
	rec.LossRate = round2(float64(rec.LossCount) * 100 / float64(rec.SentCount))
	if received > 0 {
		ptr := func(v float64) *float64 { v = round2(v); return &v }
		rec.MinRTTMs = ptr(minMs)
		rec.AvgRTTMs = ptr(sum / float64(received))
		rec.MaxRTTMs = ptr(maxMs)
		rec.JitterMs = ptr(diffSum / float64(max(1, received-1)))
	}
	return rec, true
}

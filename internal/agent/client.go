package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
	"github.com/Nanako1900/NanakoMonitor/internal/version"
)

const (
	defaultHandshakeTimeout = 10 * time.Second
	defaultWriteTimeout     = 10 * time.Second
	defaultPongTimeout      = 5 * time.Second
	defaultReadIdleTimeout  = 35 * time.Second
	defaultHelloRefreshTick = 60 * time.Second
	clockSkewWarnThreshold  = 60 // seconds (ADR-0001)
)

// Options tunes intervals and hooks for Agent (defaults follow docs/contracts/agent-ws-protocol.md).
type Options struct {
	RealtimeInterval time.Duration
	HelloRefreshTick time.Duration
	HandshakeTimeout time.Duration
	WriteTimeout     time.Duration
	ReadIdleTimeout  time.Duration
	BufferCapacity   int
	Dialer           *websocket.Dialer
	Backoff          *Backoff
	Now              func() time.Time
	OnTargetsSync    func(protocol.TargetsSyncPayload)
}

// Agent coordinates continuous 2-second metric collection, 30-second bucket aggregation, per-second
// target probing, 60-minute ring-buffer retention, and resilient outbound WSS reporting/backfill.
type Agent struct {
	cfg       Config
	collector *Collector
	logger    *slog.Logger
	opts      Options

	aggregator *BucketAggregator
	buffer     *MetricsRingBuffer
	pinger     *Pinger
	pingBuffer *PingBuffer

	stateMu        sync.RWMutex
	hasLatest      bool
	latestRealtime protocol.RealtimeMetrics

	connMu   sync.Mutex
	activeWS *connSession
}

type connSession struct {
	conn     *websocket.Conn
	connGen  uint64
	pingGen  uint64
	writeMu  sync.Mutex
	welcomed bool
	closed   bool
}

// New constructs an Agent instance ready to Run(ctx).
func New(cfg Config, collector *Collector, logger *slog.Logger, opts ...Options) *Agent {
	if collector == nil {
		collector = NewCollector(CollectorOptions{})
	}
	if logger == nil {
		logger = slog.Default()
	}

	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	if o.RealtimeInterval <= 0 {
		o.RealtimeInterval = time.Duration(protocol.DefaultRealtimeIntervalSec) * time.Second
	}
	if o.HelloRefreshTick <= 0 {
		o.HelloRefreshTick = defaultHelloRefreshTick
	}
	if o.HandshakeTimeout <= 0 {
		o.HandshakeTimeout = defaultHandshakeTimeout
	}
	if o.WriteTimeout <= 0 {
		o.WriteTimeout = defaultWriteTimeout
	}
	if o.ReadIdleTimeout <= 0 {
		o.ReadIdleTimeout = defaultReadIdleTimeout
	}
	if o.BufferCapacity <= 0 {
		o.BufferCapacity = DefaultMetricsBufferCapacity
	}
	if o.Backoff == nil {
		o.Backoff = NewBackoff()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Dialer == nil {
		o.Dialer = &websocket.Dialer{
			Proxy:            http.ProxyFromEnvironment,
			HandshakeTimeout: o.HandshakeTimeout,
		}
	}

	pingBuffer := &PingBuffer{}
	return &Agent{
		cfg:        cfg,
		collector:  collector,
		logger:     logger,
		opts:       o,
		aggregator: &BucketAggregator{},
		buffer:     NewMetricsRingBuffer(o.BufferCapacity),
		pinger:     NewPinger(pingBuffer.Push, logger),
		pingBuffer: pingBuffer,
	}
}

// BufferLen returns the current count of unacknowledged 30-second metric points in the ring buffer.
func (a *Agent) BufferLen() int {
	return a.buffer.Len()
}

// Run starts continuous local collection and the outbound WebSocket reconnect loop until ctx is cancelled.
func (a *Agent) Run(ctx context.Context) error {
	if a.cfg.InsecureHTTP {
		a.logger.Warn("running with insecure ws:// transport; use ONLY for local/CI testing (AC-45)",
			slog.String("websocket_url", a.cfg.WebSocketURL),
		)
	}

	a.collector.Prime()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		a.samplingLoop(ctx)
	}()

	err := a.connectionLoop(ctx)
	a.pinger.Close()
	wg.Wait()
	return err
}

func (a *Agent) samplingLoop(ctx context.Context) {
	// Skip the immediate t=0 sample right after Prime() so the first sample entering
	// latestRealtime and BucketAggregator measures deltas over a full RealtimeInterval window.
	ticker := time.NewTicker(a.opts.RealtimeInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.sampleOnce()
		}
	}
}

func (a *Agent) sampleOnce() {
	nowUnix := a.opts.Now().UTC().Unix()
	rt := a.collector.CollectRealtime()

	a.stateMu.Lock()
	a.latestRealtime = rt
	a.hasLatest = true
	a.stateMu.Unlock()

	if pt, ok := a.aggregator.Add(nowUnix, rt); ok {
		a.buffer.Push(pt)
	}

	sess := a.currentSession()
	if sess == nil {
		return
	}

	if err := a.writeEnvelope(sess, protocol.TypeRealtime, nowUnix, rt); err != nil {
		a.logger.Debug("failed to send realtime frame", slog.Any("error", err))
		_ = sess.closeConn()
		return
	}

	if sess.isWelcomed() {
		a.flushMetricsBatches(sess, nowUnix)
		a.flushPingBatches(sess, nowUnix)
	}
}

func (a *Agent) connectionLoop(ctx context.Context) error {
	for {
		if ctx.Err() != nil {
			return nil
		}

		authRejected, err := a.runSingleSession(ctx)
		if ctx.Err() != nil {
			return nil
		}

		wait := a.opts.Backoff.Next(authRejected)
		if err != nil {
			a.logger.Warn("panel websocket disconnected; scheduling reconnect",
				slog.Any("error", err),
				slog.Bool("auth_rejected", authRejected),
				slog.Duration("retry_in", wait),
				slog.Int("buffered_points", a.buffer.Len()),
				slog.Int("buffered_ping_records", a.pingBuffer.Len()),
			)
		}

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

func (a *Agent) runSingleSession(ctx context.Context) (authRejected bool, err error) {
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+a.cfg.AgentKey)
	headers.Set(protocol.HeaderProtocolVersion, strconv.Itoa(protocol.ProtocolVersion))
	headers.Set("User-Agent", fmt.Sprintf("nanako-agent/%s (%s; %s)", version.Version, runtime.GOOS, runtime.GOARCH))

	dialCtx, cancelDial := context.WithTimeout(ctx, a.opts.HandshakeTimeout)
	conn, resp, dialErr := a.opts.Dialer.DialContext(dialCtx, a.cfg.WebSocketURL, headers)
	cancelDial()
	if resp != nil && resp.Body != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}
	if dialErr != nil {
		if resp != nil {
			if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusUpgradeRequired {
				return true, fmt.Errorf("handshake rejected with HTTP %d", resp.StatusCode)
			}
			return false, fmt.Errorf("handshake failed with HTTP %d: %w", resp.StatusCode, dialErr)
		}
		return false, fmt.Errorf("dial websocket: %w", dialErr)
	}

	sess := &connSession{
		conn:    conn,
		connGen: a.buffer.BeginConn(),
		pingGen: a.pingBuffer.BeginConn(),
	}
	conn.SetReadLimit(protocol.MaxFrameSize)
	_ = conn.SetReadDeadline(time.Now().Add(a.opts.ReadIdleTimeout))

	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(a.opts.ReadIdleTimeout))
	})
	conn.SetPingHandler(func(appData string) error {
		_ = conn.SetReadDeadline(time.Now().Add(a.opts.ReadIdleTimeout))
		// Reply Pong within 5 seconds per docs/contracts/agent-ws-protocol.md §1.3.
		sess.writeMu.Lock()
		defer sess.writeMu.Unlock()
		return conn.WriteControl(websocket.PongMessage, []byte(appData), time.Now().Add(defaultPongTimeout))
	})

	defer func() {
		a.clearSession(sess)
		a.buffer.ResetInFlight()
		a.pingBuffer.BeginConn()
		_ = sess.closeConn()
	}()

	nowUnix := a.opts.Now().UTC().Unix()

	// Step 1: First frame MUST be hello (§3.1).
	lastHello := a.collector.CollectHello()
	if err := a.writeEnvelope(sess, protocol.TypeHello, nowUnix, lastHello); err != nil {
		return false, fmt.Errorf("send initial hello: %w", err)
	}

	// Step 2: Immediately send initial realtime snapshot without waiting 2 seconds (§1.3, AC-25).
	initialRT := a.getOrCollectRealtime()
	if err := a.writeEnvelope(sess, protocol.TypeRealtime, nowUnix, initialRT); err != nil {
		return false, fmt.Errorf("send initial realtime: %w", err)
	}

	a.setSession(sess)
	a.logger.Info("connected to panel websocket", slog.String("websocket_url", a.cfg.WebSocketURL))

	// Close connection promptly when parent ctx is cancelled.
	stopDone := make(chan struct{})
	defer close(stopDone)
	go func() {
		select {
		case <-ctx.Done():
			sess.sendNormalClose()
			_ = sess.closeConn()
		case <-stopDone:
		}
	}()

	// Periodically re-check static system info / public IPs and re-send hello if changed (§3.1).
	go a.helloRefreshLoop(ctx, stopDone, sess, lastHello)

	for {
		msgType, data, readErr := conn.ReadMessage()
		if readErr != nil {
			var closeErr *websocket.CloseError
			if errors.As(readErr, &closeErr) {
				if closeErr.Code == protocol.CloseSuperseded ||
					closeErr.Code == protocol.CloseKeyRevoked ||
					closeErr.Code == protocol.CloseMachineDeleted {
					return true, fmt.Errorf("closed by panel (%d %s)", closeErr.Code, closeErr.Text)
				}
			}
			return false, readErr
		}
		_ = conn.SetReadDeadline(time.Now().Add(a.opts.ReadIdleTimeout))

		if msgType != websocket.TextMessage {
			continue
		}
		if err := a.handleInboundFrame(sess, data); err != nil {
			return false, err
		}
	}
}

func (a *Agent) helloRefreshLoop(ctx context.Context, stopDone <-chan struct{}, sess *connSession, prev protocol.HelloPayload) {
	ticker := time.NewTicker(a.opts.HelloRefreshTick)
	defer ticker.Stop()

	last := prev
	for {
		select {
		case <-ctx.Done():
			return
		case <-stopDone:
			return
		case <-ticker.C:
			curr := a.collector.CollectHello()
			if helloEqual(last, curr) {
				continue
			}
			if err := a.writeEnvelope(sess, protocol.TypeHello, a.opts.Now().UTC().Unix(), curr); err != nil {
				_ = sess.closeConn()
				return
			}
			last = curr
		}
	}
}

func (a *Agent) handleInboundFrame(sess *connSession, data []byte) error {
	env, err := protocol.UnmarshalEnvelope(data)
	if err != nil {
		a.logger.Warn("ignoring malformed inbound frame", slog.Any("error", err))
		return nil
	}
	if env.V != protocol.ProtocolVersion {
		a.logger.Warn("ignoring frame with unsupported protocol version",
			slog.Int("v", env.V),
			slog.String("type", env.Type),
		)
		return nil
	}

	switch env.Type {
	case protocol.TypeWelcome:
		var welcome protocol.WelcomePayload
		if err := env.DecodePayload(&welcome); err != nil {
			return fmt.Errorf("invalid welcome payload: %w", err)
		}
		// Never alter compiled-in sampling intervals from welcome values (AC-44, §4.1).
		nowUnix := a.opts.Now().UTC().Unix()
		skew := nowUnix - welcome.ServerTime
		if skew < -clockSkewWarnThreshold || skew > clockSkewWarnThreshold {
			a.logger.Warn("clock skew exceeds 60s threshold; historical chart timestamps may shift (ADR-0001)",
				slog.Int64("agent_time", nowUnix),
				slog.Int64("server_time", welcome.ServerTime),
				slog.Int64("skew_seconds", skew),
			)
		}
		a.opts.Backoff.Reset()
		sess.setWelcomed()
		// Immediately backfill everything buffered while offline in ascending bucket_ts order (§5).
		if pt, ok := a.aggregator.FlushCompleted(nowUnix); ok {
			a.buffer.Push(pt)
		}
		a.flushMetricsBatches(sess, nowUnix)
		a.flushPingBatches(sess, nowUnix)

	case protocol.TypeAck:
		var ack protocol.AckPayload
		if err := env.DecodePayload(&ack); err != nil {
			a.logger.Warn("ignoring malformed ack payload", slog.Any("error", err))
			return nil
		}
		if ack.BatchID != "" {
			removed := a.buffer.Ack(ack.BatchID) + a.pingBuffer.Ack(ack.BatchID)
			a.logger.Debug("received batch ack",
				slog.String("batch_id", ack.BatchID),
				slog.Int("accepted_count", ack.AcceptedCount),
				slog.Int("removed_from_buffer", removed),
			)
		}

	case protocol.TypeTargetsSync:
		var syncPayload protocol.TargetsSyncPayload
		if err := env.DecodePayload(&syncPayload); err != nil {
			a.logger.Warn("ignoring malformed targets_sync payload", slog.Any("error", err))
			return nil
		}
		a.logger.Debug("received targets_sync",
			slog.Int64("revision", syncPayload.Revision),
			slog.Int("target_count", len(syncPayload.Targets)),
		)
		a.pinger.SetTargets(syncPayload.Targets)
		if a.opts.OnTargetsSync != nil {
			a.opts.OnTargetsSync(syncPayload)
		}

	default:
		// Per docs/contracts/agent-ws-protocol.md §2: log debug and ignore unknown message types.
		a.logger.Debug("ignoring unknown inbound message type", slog.String("type", env.Type))
	}

	return nil
}

func (a *Agent) flushMetricsBatches(sess *connSession, nowUnix int64) {
	for {
		batch, ok := a.buffer.NextBatch(sess.connGen, nowUnix)
		if !ok {
			return
		}
		if err := a.writeEnvelope(sess, protocol.TypeMetricsBatch, nowUnix, batch); err != nil {
			a.logger.Debug("failed to send metrics_batch",
				slog.String("batch_id", batch.BatchID),
				slog.Any("error", err),
			)
			_ = sess.closeConn()
			return
		}
	}
}

func (a *Agent) flushPingBatches(sess *connSession, nowUnix int64) {
	for {
		batch, ok := a.pingBuffer.NextBatch(sess.pingGen, nowUnix)
		if !ok {
			return
		}
		if err := a.writeEnvelope(sess, protocol.TypePingBatch, nowUnix, batch); err != nil {
			a.logger.Debug("failed to send ping_batch",
				slog.String("batch_id", batch.BatchID),
				slog.Any("error", err),
			)
			_ = sess.closeConn()
			return
		}
	}
}

func (a *Agent) getOrCollectRealtime() protocol.RealtimeMetrics {
	a.stateMu.RLock()
	if a.hasLatest {
		rt := a.latestRealtime
		a.stateMu.RUnlock()
		return rt
	}
	a.stateMu.RUnlock()

	// Before the first 2-second tick fires, collect instantaneous gauges without overwriting
	// Prime()'s cumulative CPU/disk/network counter baseline or feeding a near-zero Δt sample
	// into the 30-second BucketAggregator.
	return a.collector.CollectInstantRealtime()
}

func (a *Agent) writeEnvelope(sess *connSession, msgType string, ts int64, payload any) error {
	raw, err := protocol.MarshalEnvelope(msgType, ts, payload)
	if err != nil {
		return err
	}
	sess.writeMu.Lock()
	defer sess.writeMu.Unlock()
	if sess.closed {
		return netErrClosed
	}
	_ = sess.conn.SetWriteDeadline(time.Now().Add(a.opts.WriteTimeout))
	return sess.conn.WriteMessage(websocket.TextMessage, raw)
}

var netErrClosed = errors.New("websocket session closed")

func (a *Agent) setSession(s *connSession) {
	a.connMu.Lock()
	a.activeWS = s
	a.connMu.Unlock()
}

func (a *Agent) clearSession(s *connSession) {
	a.connMu.Lock()
	if a.activeWS == s {
		a.activeWS = nil
	}
	a.connMu.Unlock()
}

func (a *Agent) currentSession() *connSession {
	a.connMu.Lock()
	defer a.connMu.Unlock()
	return a.activeWS
}

func (s *connSession) setWelcomed() {
	s.writeMu.Lock()
	s.welcomed = true
	s.writeMu.Unlock()
}

func (s *connSession) isWelcomed() bool {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.welcomed
}

func (s *connSession) sendNormalClose() {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed {
		return
	}
	msg := websocket.FormatCloseMessage(websocket.CloseNormalClosure, "shutdown")
	_ = s.conn.WriteControl(websocket.CloseMessage, msg, time.Now().Add(2*time.Second))
}

func (s *connSession) closeConn() error {
	s.writeMu.Lock()
	if s.closed {
		s.writeMu.Unlock()
		return nil
	}
	s.closed = true
	s.writeMu.Unlock()
	return s.conn.Close()
}

func helloEqual(a, b protocol.HelloPayload) bool {
	return a.AgentVersion == b.AgentVersion &&
		optStrEqual(a.IPv4, b.IPv4) &&
		optStrEqual(a.IPv6, b.IPv6) &&
		a.SystemInfo == b.SystemInfo
}

func optStrEqual(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

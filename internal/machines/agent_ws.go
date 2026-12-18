package machines

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

const (
	maxBearerKeyBytes = 512
	closeWriteTimeout = 2 * time.Second
)

var agentWSUpgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	// Agents are non-browser processes authenticating via Bearer key, not cookies.
	CheckOrigin: func(*http.Request) bool { return true },
}

type agentConn struct {
	svc         *Service
	machineID   string
	authKeyHash string
	clientIP    netip.Addr
	conn        *websocket.Conn

	writeMu   sync.Mutex
	closed    bool
	helloDone atomic.Bool
	doneCh    chan struct{}
}

func (c *agentConn) isHelloDone() bool {
	return c.helloDone.Load()
}

func (c *agentConn) setHelloDone() {
	c.helloDone.Store(true)
}

func (c *agentConn) writeEnvelope(msgType string, ts int64, payload any) error {
	raw, err := protocol.MarshalEnvelope(msgType, ts, payload)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed {
		return errors.New("agent websocket closed")
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(c.svc.cfg.WriteTimeout))
	return c.conn.WriteMessage(websocket.TextMessage, raw)
}

func (c *agentConn) writePing() error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed {
		return errors.New("agent websocket closed")
	}
	return c.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(c.svc.cfg.WriteTimeout))
}

func (c *agentConn) closeWithCode(code int, reason string) {
	c.writeMu.Lock()
	if c.closed {
		c.writeMu.Unlock()
		return
	}
	c.closed = true
	msg := websocket.FormatCloseMessage(code, reason)
	_ = c.conn.WriteControl(websocket.CloseMessage, msg, time.Now().Add(closeWriteTimeout))
	_ = c.conn.Close()
	c.writeMu.Unlock()
}

// SetTestHookAfterAgentKeyLookup installs a test-only callback fired right after Bearer key
// authentication succeeds and before connection registration, enabling deterministic testing
// of the NNK-20 key-rotation vs handshake race.
func (s *Service) SetTestHookAfterAgentKeyLookup(fn func(machineID string)) {
	s.mu.Lock()
	s.testHookAfterAgentKeyLookup = fn
	s.mu.Unlock()
}

// SetTestHookBeforeBroadcast installs a test-only callback invoked inside keyMu after
// state is updated and right before enqueuing a browser WS broadcast frame.
func (s *Service) SetTestHookBeforeBroadcast(fn func(eventType string, machineID string)) {
	s.mu.Lock()
	s.testHookBeforeBroadcast = fn
	s.mu.Unlock()
}

func (s *Service) getTestHookBeforeBroadcast() func(string, string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.testHookBeforeBroadcast
}

// SetTestHookAfterBrowserWSUpgrade installs a test-only callback invoked right after
// HTTP 101 WebSocket Upgrade completes and before snapshot + subscription registration.
func (s *Service) SetTestHookAfterBrowserWSUpgrade(fn func(isAdmin bool)) {
	s.mu.Lock()
	s.testHookAfterBrowserWSUpgrade = fn
	s.mu.Unlock()
}

func (s *Service) getTestHookAfterBrowserWSUpgrade() func(bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.testHookAfterBrowserWSUpgrade
}

// SetTestHookBeforeDeletePurge installs a test-only callback invoked in DeleteMachine
// after Step 1 tombstone commit and before Step 3 batch purge.
func (s *Service) SetTestHookBeforeDeletePurge(fn func(machineID string)) {
	s.mu.Lock()
	s.testHookBeforeDeletePurge = fn
	s.mu.Unlock()
}

func (s *Service) getTestHookBeforeDeletePurge() func(string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.testHookBeforeDeletePurge
}

func (s *Service) getTestHookAfterAgentKeyLookup() func(string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.testHookAfterAgentKeyLookup
}

// SyncTargetsToAgents pushes the latest full effective targets_sync list to the specified
// online machines (or to all online machines when machineIDs is empty) (AC-33, AC-44).
func (s *Service) SyncTargetsToAgents(ctx context.Context, machineIDs ...string) {
	rev := s.targetsRevision.Add(1)
	nowUnix := s.cfg.Now().UTC().Unix()

	var conns []*agentConn
	s.mu.RLock()
	if len(machineIDs) == 0 {
		for _, rt := range s.runtime {
			if !rt.deleting && rt.activeConn != nil && rt.activeConn.isHelloDone() {
				conns = append(conns, rt.activeConn)
			}
		}
	} else {
		for _, id := range machineIDs {
			if rt, ok := s.runtime[id]; ok && !rt.deleting && rt.activeConn != nil && rt.activeConn.isHelloDone() {
				conns = append(conns, rt.activeConn)
			}
		}
	}
	s.mu.RUnlock()

	for _, ac := range conns {
		targets, err := s.queryEffectiveAgentPingTargets(ctx, ac.machineID)
		if err != nil {
			s.logger.ErrorContext(ctx, "query targets_sync failed",
				slog.String("machine_id", ac.machineID),
				slog.Any("error", err),
			)
			continue
		}
		if err := ac.writeEnvelope(protocol.TypeTargetsSync, nowUnix, protocol.TargetsSyncPayload{
			Revision: rev,
			Targets:  targets,
		}); err != nil {
			s.logger.DebugContext(ctx, "send targets_sync failed",
				slog.String("machine_id", ac.machineID),
				slog.Any("error", err),
			)
			ac.closeWithCode(websocket.CloseGoingAway, "write_error")
		}
	}
}

// HandleAgentWS handles GET /api/v1/agent/ws (docs/contracts/agent-ws-protocol.md §1–§4).
func (s *Service) HandleAgentWS(w http.ResponseWriter, r *http.Request) {
	rawKey, ok := extractBearerToken(r)
	if !ok {
		writeErrorJSON(w, http.StatusUnauthorized, "INVALID_AGENT_KEY", "agent key 无效或已吊销", nil)
		return
	}

	candidateHash := HashAgentKey(rawKey)
	// Wipe rawKey from local variable immediately so it can never be accidentally logged (AC-46).
	rawKey = ""

	row, err := s.queryMachineByKeyHash(r.Context(), candidateHash)
	if err != nil || subtle.ConstantTimeCompare([]byte(row.KeyHash), []byte(candidateHash)) != 1 {
		writeErrorJSON(w, http.StatusUnauthorized, "INVALID_AGENT_KEY", "agent key 无效或已吊销", nil)
		return
	}

	if hook := s.getTestHookAfterAgentKeyLookup(); hook != nil {
		hook(row.ID)
	}

	protoVer := strings.TrimSpace(r.Header.Get(protocol.HeaderProtocolVersion))
	if protoVer != strconv.Itoa(protocol.ProtocolVersion) {
		writeErrorJSON(w, http.StatusUpgradeRequired, "UNSUPPORTED_PROTOCOL_VERSION", "不支持的 Agent 协议版本", nil)
		return
	}

	if !websocket.IsWebSocketUpgrade(r) {
		writeErrorJSON(w, http.StatusBadRequest, "WEBSOCKET_UPGRADE_REQUIRED", "该端点需要 WebSocket Upgrade 握手", nil)
		return
	}

	clientIP, _ := ExtractClientIP(r, s.cfg.TrustedProxies)

	wsConn, err := agentWSUpgrader.Upgrade(w, r, nil)
	if err != nil {
		s.logger.DebugContext(r.Context(), "agent websocket upgrade failed",
			slog.String("machine_id", row.ID),
			slog.Any("error", err),
		)
		return
	}

	// Clear/replace any http.Server-inherited deadlines immediately upon Hijack.
	wsConn.SetReadLimit(protocol.MaxFrameSize)
	_ = wsConn.SetReadDeadline(time.Now().Add(s.cfg.AgentReadTimeout))
	_ = wsConn.SetWriteDeadline(time.Time{})

	ac := &agentConn{
		svc:         s,
		machineID:   row.ID,
		authKeyHash: candidateHash,
		clientIP:    clientIP,
		conn:        wsConn,
		doneCh:      make(chan struct{}),
	}

	if !s.registerAgentConn(row, ac) {
		close(ac.doneCh)
		return
	}

	wsConn.SetPongHandler(func(string) error {
		_ = wsConn.SetReadDeadline(time.Now().Add(s.cfg.AgentReadTimeout))
		s.touchAgentLastSeen(ac)
		return nil
	})
	wsConn.SetPingHandler(func(appData string) error {
		_ = wsConn.SetReadDeadline(time.Now().Add(s.cfg.AgentReadTimeout))
		s.touchAgentLastSeen(ac)
		ac.writeMu.Lock()
		defer ac.writeMu.Unlock()
		if ac.closed {
			return nil
		}
		return wsConn.WriteControl(websocket.PongMessage, []byte(appData), time.Now().Add(5*time.Second))
	})

	go s.agentPingLoop(ac)

	defer func() {
		close(ac.doneCh)
		s.onAgentConnDisconnected(ac)
		ac.closeWithCode(websocket.CloseNormalClosure, "closed")
	}()

	s.agentReadLoop(ac)
}

func extractBearerToken(r *http.Request) (string, bool) {
	if r == nil {
		return "", false
	}
	hdrs := r.Header.Values("Authorization")
	if len(hdrs) != 1 {
		return "", false
	}
	h := strings.TrimSpace(hdrs[0])
	if len(h) <= 7 || !strings.EqualFold(h[:7], "Bearer ") {
		return "", false
	}
	token := strings.TrimSpace(h[7:])
	if token == "" || len(token) > maxBearerKeyBytes {
		return "", false
	}
	return token, true
}

// registerAgentConn registers ac under s.keyMu + s.mu, re-checking that the machine
// was neither deleted nor key-rotated since the HTTP Bearer DB query (NNK-20).
func (s *Service) registerAgentConn(row machineRow, ac *agentConn) bool {
	s.keyMu.Lock()
	s.mu.Lock()

	if s.closed {
		s.mu.Unlock()
		s.keyMu.Unlock()
		ac.closeWithCode(websocket.CloseGoingAway, "going_away")
		return false
	}

	rt, ok := s.runtime[row.ID]
	if !ok {
		// Re-check DB inside keyMu in case machine was inserted externally or deleted mid-flight.
		freshRow, err := s.queryMachineByIDFromDB(context.Background(), s.store.Reader, row.ID, false)
		if err != nil {
			s.mu.Unlock()
			s.keyMu.Unlock()
			ac.closeWithCode(protocol.CloseMachineDeleted, protocol.ReasonMachineDeleted)
			return false
		}
		rt = s.ensureRuntimeLocked(freshRow)
	}

	if rt.deleting {
		s.mu.Unlock()
		s.keyMu.Unlock()
		ac.closeWithCode(protocol.CloseMachineDeleted, protocol.ReasonMachineDeleted)
		return false
	}

	if subtle.ConstantTimeCompare([]byte(rt.currentKeyHash), []byte(ac.authKeyHash)) != 1 {
		s.mu.Unlock()
		s.keyMu.Unlock()
		ac.closeWithCode(protocol.CloseKeyRevoked, protocol.ReasonKeyRevoked)
		return false
	}

	superseded := rt.activeConn
	rt.activeConn = ac

	s.mu.Unlock()
	s.keyMu.Unlock()

	if superseded != nil {
		superseded.closeWithCode(protocol.CloseSuperseded, protocol.ReasonSuperseded)
	}
	return true
}

func (s *Service) agentPingLoop(ac *agentConn) {
	ticker := time.NewTicker(s.cfg.AgentPingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ac.doneCh:
			return
		case <-ticker.C:
			if err := ac.writePing(); err != nil {
				ac.closeWithCode(websocket.CloseGoingAway, "ping_failed")
				return
			}
		}
	}
}

func (s *Service) agentReadLoop(ac *agentConn) {
	ctx := context.Background()
	for {
		msgType, data, err := ac.conn.ReadMessage()
		if err != nil {
			return
		}
		_ = ac.conn.SetReadDeadline(time.Now().Add(s.cfg.AgentReadTimeout))

		if msgType != websocket.TextMessage {
			continue
		}

		env, err := protocol.UnmarshalEnvelope(data)
		if err != nil {
			s.logger.Debug("closing agent ws due to invalid envelope JSON",
				slog.String("machine_id", ac.machineID),
				slog.Any("error", err),
			)
			ac.closeWithCode(websocket.CloseInvalidFramePayloadData, "invalid_envelope")
			return
		}
		if env.V != protocol.ProtocolVersion {
			s.logger.Debug("closing agent ws due to unsupported envelope version",
				slog.String("machine_id", ac.machineID),
				slog.Int("v", env.V),
			)
			ac.closeWithCode(websocket.CloseProtocolError, "unsupported_version")
			return
		}

		// Per §3.1: first business frame on a new connection MUST be hello.
		if !ac.isHelloDone() && env.Type != protocol.TypeHello {
			s.logger.Debug("closing agent ws because first frame was not hello",
				slog.String("machine_id", ac.machineID),
				slog.String("type", env.Type),
			)
			ac.closeWithCode(websocket.CloseProtocolError, "hello_required")
			return
		}

		switch env.Type {
		case protocol.TypeHello:
			if !s.handleAgentHello(ctx, ac, env) {
				return
			}
		case protocol.TypeRealtime:
			if !s.handleAgentRealtime(ac, env) {
				return
			}
		case protocol.TypeMetricsBatch:
			if !s.handleAgentMetricsBatch(ctx, ac, env) {
				return
			}
		case protocol.TypePingBatch:
			if !s.handleAgentPingBatch(ctx, ac, env) {
				return
			}
		default:
			// Per docs/contracts/agent-ws-protocol.md §2: log at debug level and ignore unknown types without disconnecting.
			s.touchAgentLastSeen(ac)
			s.logger.Debug("ignoring unknown inbound agent message type",
				slog.String("machine_id", ac.machineID),
				slog.String("type", env.Type),
			)
		}
	}
}

func (s *Service) handleAgentHello(ctx context.Context, ac *agentConn, env protocol.Envelope) bool {
	var hello protocol.HelloPayload
	if err := env.DecodePayload(&hello); err != nil {
		s.logger.Debug("invalid hello payload",
			slog.String("machine_id", ac.machineID),
			slog.Any("error", err),
		)
		ac.closeWithCode(websocket.CloseInvalidFramePayloadData, "invalid_hello")
		return false
	}

	sanitized, modified := protocol.SanitizeHelloPayload(hello)
	if modified {
		s.logger.Debug("sanitized inbound agent hello fields", slog.String("machine_id", ac.machineID))
	}
	sanitized = ApplyHelloIPFallback(sanitized, ac.clientIP)
	nowUnix := s.cfg.Now().UTC().Unix()

	// Serialize with RegenerateKey & DeleteMachine under keyMu AND re-verify authKeyHash (NNK-20).
	s.keyMu.Lock()
	s.mu.Lock()
	rt, ok := s.runtime[ac.machineID]
	if !ok || rt.deleting {
		s.mu.Unlock()
		s.keyMu.Unlock()
		ac.closeWithCode(protocol.CloseMachineDeleted, protocol.ReasonMachineDeleted)
		return false
	}
	if subtle.ConstantTimeCompare([]byte(rt.currentKeyHash), []byte(ac.authKeyHash)) != 1 {
		s.mu.Unlock()
		s.keyMu.Unlock()
		ac.closeWithCode(protocol.CloseKeyRevoked, protocol.ReasonKeyRevoked)
		return false
	}
	if rt.activeConn != ac {
		s.mu.Unlock()
		s.keyMu.Unlock()
		ac.closeWithCode(protocol.CloseSuperseded, protocol.ReasonSuperseded)
		return false
	}
	s.mu.Unlock()

	if err := s.persistHelloToDB(ctx, ac.machineID, sanitized, nowUnix); err != nil {
		s.keyMu.Unlock()
		s.logger.ErrorContext(ctx, "persist agent hello failed",
			slog.String("machine_id", ac.machineID),
			slog.Any("error", err),
		)
		ac.closeWithCode(websocket.CloseInternalServerErr, "internal_error")
		return false
	}

	row, err := s.queryMachineByIDFromDB(ctx, s.store.Writer, ac.machineID, false)
	if err != nil {
		s.keyMu.Unlock()
		ac.closeWithCode(protocol.CloseMachineDeleted, protocol.ReasonMachineDeleted)
		return false
	}

	s.mu.Lock()
	rt, ok = s.runtime[ac.machineID]
	if !ok || rt.deleting || rt.activeConn != ac || subtle.ConstantTimeCompare([]byte(rt.currentKeyHash), []byte(ac.authKeyHash)) != 1 {
		s.mu.Unlock()
		s.keyMu.Unlock()
		return false
	}
	if rt.offlineTimer != nil {
		rt.offlineTimer.Stop()
		rt.offlineTimer = nil
	}
	rt.offlineTimerGen++
	rt.online = true
	rt.lastSeenAt = nowUnix
	rt.isPublic = row.IsPublic
	ac.setHelloDone()
	s.mu.Unlock()

	view := s.toAdminMachine(row)
	if hook := s.getTestHookBeforeBroadcast(); hook != nil {
		hook("hello", ac.machineID)
	}
	// Per browser-ws-protocol.md §2.3 item 3 & ADR-0001: ALWAYS push online=true machine_upserted
	// upon valid hello (even if reconnected within the 30-second offline grace window).
	// Enqueued while still holding keyMu (non-blocking channel send; zero network writes under lock)
	// so RegenerateKey can never enqueue online=false before this online=true frame.
	s.notifyMachineUpserted(view)
	s.keyMu.Unlock()

	if err := ac.writeEnvelope(protocol.TypeWelcome, nowUnix, protocol.WelcomePayload{
		MachineID:           ac.machineID,
		ServerTime:          nowUnix,
		RealtimeIntervalSec: protocol.DefaultRealtimeIntervalSec,
		MetricsIntervalSec:  protocol.DefaultMetricsIntervalSec,
		PingIntervalSec:     protocol.DefaultPingIntervalSec,
	}); err != nil {
		return false
	}

	targets, err := s.queryEffectiveAgentPingTargets(ctx, ac.machineID)
	if err != nil {
		s.logger.ErrorContext(ctx, "query initial targets_sync failed",
			slog.String("machine_id", ac.machineID),
			slog.Any("error", err),
		)
		return false
	}
	if err := ac.writeEnvelope(protocol.TypeTargetsSync, nowUnix, protocol.TargetsSyncPayload{
		Revision: s.targetsRevision.Load(),
		Targets:  targets,
	}); err != nil {
		return false
	}

	return true
}

func (s *Service) handleAgentRealtime(ac *agentConn, env protocol.Envelope) bool {
	var rtPayload protocol.RealtimePayload
	if err := env.DecodePayload(&rtPayload); err != nil {
		s.logger.Debug("invalid realtime payload",
			slog.String("machine_id", ac.machineID),
			slog.Any("error", err),
		)
		ac.closeWithCode(websocket.CloseInvalidFramePayloadData, "invalid_realtime")
		return false
	}

	sanitized, modified := protocol.SanitizeRealtimePayload(rtPayload)
	if modified {
		s.logger.Debug("sanitized inbound agent realtime fields", slog.String("machine_id", ac.machineID))
	}
	nowUnix := s.cfg.Now().UTC().Unix()

	// Hold keyMu across runtime update + non-blocking broadcast enqueue so in-flight realtime
	// frames cannot emit online=true after RegenerateKey or leak to public WS after UpdateMachine
	// flips is_public to false.
	s.keyMu.Lock()
	s.mu.Lock()
	rt, ok := s.runtime[ac.machineID]
	if !ok || rt.deleting || rt.activeConn != ac || subtle.ConstantTimeCompare([]byte(rt.currentKeyHash), []byte(ac.authKeyHash)) != 1 {
		s.mu.Unlock()
		s.keyMu.Unlock()
		return false
	}
	rt.latestMetrics = cloneRealtimeMetricsPtr(&sanitized)
	rt.lastSeenAt = nowUnix
	rt.online = true
	isPublic := rt.isPublic
	s.mu.Unlock()

	if hook := s.getTestHookBeforeBroadcast(); hook != nil {
		hook("realtime", ac.machineID)
	}
	s.notifyRealtime(ac.machineID, isPublic, formatRFC3339(nowUnix), sanitized)
	s.keyMu.Unlock()
	return true
}

func (s *Service) handleAgentMetricsBatch(ctx context.Context, ac *agentConn, env protocol.Envelope) bool {
	var batch protocol.MetricsBatchPayload
	if err := env.DecodePayload(&batch); err != nil || batch.BatchID == "" || len(batch.Points) > protocol.MaxMetricsBatchPoints {
		s.logger.Debug("invalid metrics_batch payload",
			slog.String("machine_id", ac.machineID),
			slog.Any("error", err),
		)
		ac.closeWithCode(websocket.CloseInvalidFramePayloadData, "invalid_metrics_batch")
		return false
	}

	if !s.touchAgentLastSeenIfActive(ac) {
		return false
	}

	accepted := 0
	if s.cfg.OnMetricsBatch != nil {
		n, err := s.cfg.OnMetricsBatch(ctx, ac.machineID, batch)
		if err != nil {
			s.logger.ErrorContext(ctx, "persist metrics_batch failed; closing without ack for retry",
				slog.String("machine_id", ac.machineID),
				slog.String("batch_id", batch.BatchID),
				slog.Any("error", err),
			)
			ac.closeWithCode(websocket.CloseInternalServerErr, "persist_failed")
			return false
		}
		accepted = n
	}

	nowUnix := s.cfg.Now().UTC().Unix()
	if err := ac.writeEnvelope(protocol.TypeAck, nowUnix, protocol.AckPayload{
		BatchID:       batch.BatchID,
		AcceptedCount: accepted,
	}); err != nil {
		return false
	}
	return true
}

func (s *Service) handleAgentPingBatch(ctx context.Context, ac *agentConn, env protocol.Envelope) bool {
	var batch protocol.PingBatchPayload
	if err := env.DecodePayload(&batch); err != nil || batch.BatchID == "" || len(batch.Records) > protocol.MaxPingBatchRecords {
		s.logger.Debug("invalid ping_batch payload",
			slog.String("machine_id", ac.machineID),
			slog.Any("error", err),
		)
		ac.closeWithCode(websocket.CloseInvalidFramePayloadData, "invalid_ping_batch")
		return false
	}

	if !s.touchAgentLastSeenIfActive(ac) {
		return false
	}

	accepted := 0
	if s.cfg.OnPingBatch != nil {
		n, err := s.cfg.OnPingBatch(ctx, ac.machineID, batch)
		if err != nil {
			s.logger.ErrorContext(ctx, "persist ping_batch failed; closing without ack for retry",
				slog.String("machine_id", ac.machineID),
				slog.String("batch_id", batch.BatchID),
				slog.Any("error", err),
			)
			ac.closeWithCode(websocket.CloseInternalServerErr, "persist_failed")
			return false
		}
		accepted = n
	}

	nowUnix := s.cfg.Now().UTC().Unix()
	if err := ac.writeEnvelope(protocol.TypeAck, nowUnix, protocol.AckPayload{
		BatchID:       batch.BatchID,
		AcceptedCount: accepted,
	}); err != nil {
		return false
	}
	return true
}

func (s *Service) touchAgentLastSeen(ac *agentConn) {
	if !ac.isHelloDone() {
		return
	}
	_ = s.touchAgentLastSeenIfActive(ac)
}

func (s *Service) touchAgentLastSeenIfActive(ac *agentConn) bool {
	nowUnix := s.cfg.Now().UTC().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	rt, ok := s.runtime[ac.machineID]
	if !ok || rt.deleting || rt.activeConn != ac || subtle.ConstantTimeCompare([]byte(rt.currentKeyHash), []byte(ac.authKeyHash)) != 1 {
		return false
	}
	rt.lastSeenAt = nowUnix
	return true
}

func (s *Service) onAgentConnDisconnected(ac *agentConn) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	rt, ok := s.runtime[ac.machineID]
	if !ok || rt.deleting || rt.activeConn != ac {
		s.mu.Unlock()
		return
	}

	rt.activeConn = nil
	lastSeenUnix := rt.lastSeenAt
	var disks []protocol.DiskMountUsage
	if rt.latestMetrics != nil && rt.latestMetrics.Disks != nil {
		disks = make([]protocol.DiskMountUsage, len(rt.latestMetrics.Disks))
		copy(disks, rt.latestMetrics.Disks)
	}

	if !rt.online {
		s.mu.Unlock()
		return
	}

	now := s.cfg.Now().UTC()
	var elapsed time.Duration
	if lastSeenUnix > 0 {
		elapsed = now.Sub(time.Unix(lastSeenUnix, 0).UTC())
		if elapsed < 0 {
			elapsed = 0
		}
	}
	wait := s.cfg.OfflineGracePeriod - elapsed
	if wait < 0 {
		wait = 0
	}

	if rt.offlineTimer != nil {
		rt.offlineTimer.Stop()
	}
	rt.offlineTimerGen++
	gen := rt.offlineTimerGen
	mid := ac.machineID
	rt.offlineTimer = time.AfterFunc(wait, func() {
		s.onOfflineGraceExpired(mid, gen)
	})
	s.mu.Unlock()

	s.flushLastSeenToDB(context.Background(), ac.machineID, lastSeenUnix, disks)
}

func (s *Service) onOfflineGraceExpired(machineID string, gen uint64) {
	s.keyMu.Lock()
	defer s.keyMu.Unlock()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	rt, ok := s.runtime[machineID]
	if !ok || rt.deleting || rt.offlineTimerGen != gen {
		s.mu.Unlock()
		return
	}
	rt.offlineTimer = nil
	if !rt.online {
		s.mu.Unlock()
		return
	}
	rt.online = false
	rt.latestMetrics = nil
	lastSeenUnix := rt.lastSeenAt
	s.mu.Unlock()

	s.flushLastSeenToDB(context.Background(), machineID, lastSeenUnix, nil)

	row, err := s.queryMachineByIDFromDB(context.Background(), s.store.Reader, machineID, false)
	if err != nil {
		return
	}
	s.notifyMachineUpserted(s.toAdminMachine(row))
}

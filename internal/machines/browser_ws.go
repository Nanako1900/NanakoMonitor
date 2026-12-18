package machines

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Nanako1900/NanakoMonitor/internal/auth"
	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

const (
	// CloseAdminSessionExpired is sent on /api/v1/admin/ws when the admin logs out,
	// their session expires, or their sub is removed from ADMIN_SUBS (browser-ws-protocol.md §1).
	CloseAdminSessionExpired  = 4401
	ReasonAdminSessionExpired = "session_expired"

	browserSendQueueSize = 256
	maxBrowserReadBytes  = 64 << 10
)

var browserWSUpgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	// Origin validation is performed explicitly before Upgrade so failures return
	// structured JSON ErrorResponse (403 ORIGIN_MISMATCH) per openapi.yaml.
	CheckOrigin: func(*http.Request) bool { return true },
}

// BrowserEventEnvelope is the top-level JSON frame pushed to browser WebSocket subscribers
// (docs/contracts/browser-ws-protocol.md §2).
type BrowserEventEnvelope struct {
	Type string `json:"type"`
	TS   string `json:"ts"`
	Data any    `json:"data"`
}

// BrowserRealtimeData is the payload of type="realtime" browser WS frames (§2.2).
type BrowserRealtimeData struct {
	MachineID     string                   `json:"machine_id"`
	Online        bool                     `json:"online"`
	LastSeenAt    *string                  `json:"last_seen_at"`
	LatestMetrics protocol.RealtimeMetrics `json:"latest_metrics"`
}

type browserClient struct {
	svc              *Service
	conn             *websocket.Conn
	isAdmin          bool
	sessionTokenHash string
	sessionExpiresAt int64

	sendCh  chan []byte
	doneCh  chan struct{}
	evicted atomic.Bool
	writeMu sync.Mutex
	closed  bool
}

func (c *browserClient) enqueue(raw []byte) {
	select {
	case <-c.doneCh:
		return
	default:
	}
	select {
	case c.sendCh <- raw:
	default:
		// Slow subscriber fell behind >256 frames; disconnect asynchronously outside caller
		// locks so state/broadcast mutexes never block on network writes.
		if c.evicted.CompareAndSwap(false, true) {
			go c.closeWithCode(websocket.CloseGoingAway, "slow_consumer")
		}
	}
}

func (c *browserClient) writeText(raw []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed {
		return netErrBrowserClosed
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(c.svc.cfg.WriteTimeout))
	return c.conn.WriteMessage(websocket.TextMessage, raw)
}

func (c *browserClient) writePing() error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed {
		return netErrBrowserClosed
	}
	return c.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(c.svc.cfg.WriteTimeout))
}

func (c *browserClient) closeWithCode(code int, reason string) {
	c.writeMu.Lock()
	if c.closed {
		c.writeMu.Unlock()
		return
	}
	c.closed = true
	close(c.doneCh)
	msg := websocket.FormatCloseMessage(code, reason)
	_ = c.conn.WriteControl(websocket.CloseMessage, msg, time.Now().Add(closeWriteTimeout))
	_ = c.conn.Close()
	c.writeMu.Unlock()
}

var netErrBrowserClosed = &ValidationError{Message: "browser websocket closed"}

// HandlePublicWS handles GET /api/v1/public/ws (docs/contracts/browser-ws-protocol.md §1–§2).
// Streams ONLY is_public = true machines using physically isolated PublicMachineSummary structs (AC-40).
func (s *Service) HandlePublicWS(w http.ResponseWriter, r *http.Request) {
	if !s.allowsPublicWSOrigin(r) {
		writeErrorJSON(w, http.StatusForbidden, "ORIGIN_MISMATCH", "请求 Origin 与面板地址不一致", nil)
		return
	}
	if !websocket.IsWebSocketUpgrade(r) {
		writeErrorJSON(w, http.StatusBadRequest, "WEBSOCKET_UPGRADE_REQUIRED", "该端点需要 WebSocket Upgrade 握手", nil)
		return
	}

	wsConn, err := browserWSUpgrader.Upgrade(w, r, nil)
	if err != nil {
		s.logger.DebugContext(r.Context(), "public websocket upgrade failed", slog.Any("error", err))
		return
	}

	if hook := s.getTestHookAfterBrowserWSUpgrade(); hook != nil {
		hook(false)
	}

	client, ok := s.subscribeBrowserClientWithSnapshot(r.Context(), wsConn, false, auth.Session{})
	if !ok {
		return
	}
	defer s.unregisterBrowserClient(client)

	s.serveBrowserClient(client)
}

// HandleAdminWS handles GET /api/v1/admin/ws (docs/contracts/browser-ws-protocol.md §1–§2).
// Expects authSvc.RequireAdmin upstream (registered exclusively via server.WithAdminRoutes)
// and enforces defense-in-depth session + Origin verification here as well.
func (s *Service) HandleAdminWS(w http.ResponseWriter, r *http.Request) {
	sess, ok := auth.SessionFromContext(r.Context())
	if !ok || sess.TokenHash == "" {
		writeErrorJSON(w, http.StatusUnauthorized, "UNAUTHORIZED", "未登录或会话已失效", nil)
		return
	}
	if !auth.MatchesOrigin(r, s.publicOrigin) {
		writeErrorJSON(w, http.StatusForbidden, "ORIGIN_MISMATCH", "请求 Origin 与 PUBLIC_URL 不一致", nil)
		return
	}
	if !websocket.IsWebSocketUpgrade(r) {
		writeErrorJSON(w, http.StatusBadRequest, "WEBSOCKET_UPGRADE_REQUIRED", "该端点需要 WebSocket Upgrade 握手", nil)
		return
	}

	wsConn, err := browserWSUpgrader.Upgrade(w, r, nil)
	if err != nil {
		s.logger.DebugContext(r.Context(), "admin websocket upgrade failed", slog.Any("error", err))
		return
	}

	if hook := s.getTestHookAfterBrowserWSUpgrade(); hook != nil {
		hook(true)
	}

	client, ok := s.subscribeBrowserClientWithSnapshot(r.Context(), wsConn, true, sess)
	if !ok {
		return
	}
	defer s.unregisterBrowserClient(client)

	// Re-check session validity right after registration in case logout raced with Upgrade.
	if !s.isAdminSessionValid(context.Background(), sess.TokenHash) {
		client.closeWithCode(CloseAdminSessionExpired, ReasonAdminSessionExpired)
		return
	}

	s.serveBrowserClient(client)
}

// CloseAdminWSBySession immediately disconnects all active /api/v1/admin/ws connections
// bound to tokenHash with Close 4401 ("session_expired") within < 1s (AC-5, AC-6).
func (s *Service) CloseAdminWSBySession(tokenHash string) {
	if tokenHash == "" {
		return
	}
	var targets []*browserClient
	s.browserMu.Lock()
	if set, ok := s.adminBySession[tokenHash]; ok {
		targets = make([]*browserClient, 0, len(set))
		for c := range set {
			targets = append(targets, c)
			delete(s.adminSubs, c)
		}
		delete(s.adminBySession, tokenHash)
	}
	s.browserMu.Unlock()

	for _, c := range targets {
		c.closeWithCode(CloseAdminSessionExpired, ReasonAdminSessionExpired)
	}
}

func (s *Service) closeAllBrowserClients() {
	s.browserMu.Lock()
	clients := make([]*browserClient, 0, len(s.publicSubs)+len(s.adminSubs))
	for c := range s.publicSubs {
		clients = append(clients, c)
	}
	for c := range s.adminSubs {
		clients = append(clients, c)
	}
	s.publicSubs = make(map[*browserClient]struct{})
	s.adminSubs = make(map[*browserClient]struct{})
	s.adminBySession = make(map[string]map[*browserClient]struct{})
	s.browserMu.Unlock()

	for _, c := range clients {
		c.closeWithCode(websocket.CloseGoingAway, "going_away")
	}
}

func (s *Service) newBrowserClient(wsConn *websocket.Conn, isAdmin bool, sess auth.Session) *browserClient {
	// Reset any http.Server-inherited Read/Write deadlines immediately after Hijack.
	wsConn.SetReadLimit(maxBrowserReadBytes)
	_ = wsConn.SetReadDeadline(time.Now().Add(s.cfg.BrowserReadTimeout))
	_ = wsConn.SetWriteDeadline(time.Time{})

	wsConn.SetPongHandler(func(string) error {
		return wsConn.SetReadDeadline(time.Now().Add(s.cfg.BrowserReadTimeout))
	})

	return &browserClient{
		svc:              s,
		conn:             wsConn,
		isAdmin:          isAdmin,
		sessionTokenHash: sess.TokenHash,
		sessionExpiresAt: sess.ExpiresAt,
		sendCh:           make(chan []byte, browserSendQueueSize),
		doneCh:           make(chan struct{}),
	}
}

// subscribeBrowserClientWithSnapshot atomically generates the initial snapshot, places it at
// index 0 of client.sendCh, and registers client into publicSubs/adminSubs under s.keyMu
// AFTER WebSocket Upgrade has already completed. Because all state mutations and incremental
// WS broadcasts also hold s.keyMu, zero events (such as machine_removed during handshake)
// can ever be lost or reordered ahead of snapshot, and no network writes run inside keyMu.
func (s *Service) subscribeBrowserClientWithSnapshot(ctx context.Context, wsConn *websocket.Conn, isAdmin bool, sess auth.Session) (*browserClient, bool) {
	client := s.newBrowserClient(wsConn, isAdmin, sess)

	s.keyMu.Lock()
	s.mu.RLock()
	closed := s.closed
	s.mu.RUnlock()
	if closed {
		s.keyMu.Unlock()
		client.closeWithCode(websocket.CloseGoingAway, "going_away")
		return nil, false
	}

	var snapBytes []byte
	var err error
	if isAdmin {
		var snapResp AdminMachineListResponse
		snapResp, err = s.ListAdminMachines(ctx)
		if err == nil {
			snapBytes, err = json.Marshal(BrowserEventEnvelope{
				Type: "snapshot",
				TS:   snapResp.ServerTime,
				Data: struct {
					Machines []AdminMachine `json:"machines"`
				}{
					Machines: snapResp.Machines,
				},
			})
		}
	} else {
		var snapResp PublicMachineListResponse
		snapResp, err = s.ListPublicMachines(ctx)
		if err == nil {
			snapBytes, err = json.Marshal(BrowserEventEnvelope{
				Type: "snapshot",
				TS:   snapResp.ServerTime,
				Data: struct {
					Machines []PublicMachineSummary `json:"machines"`
				}{
					Machines: snapResp.Machines,
				},
			})
		}
	}
	if err != nil {
		s.keyMu.Unlock()
		s.logger.ErrorContext(ctx, "build browser ws snapshot failed", slog.Any("error", err))
		client.closeWithCode(websocket.CloseInternalServerErr, "internal_error")
		return nil, false
	}

	client.sendCh <- snapBytes

	s.browserMu.Lock()
	if isAdmin {
		s.adminSubs[client] = struct{}{}
		set, ok := s.adminBySession[client.sessionTokenHash]
		if !ok {
			set = make(map[*browserClient]struct{})
			s.adminBySession[client.sessionTokenHash] = set
		}
		set[client] = struct{}{}
	} else {
		s.publicSubs[client] = struct{}{}
	}
	s.browserMu.Unlock()
	s.keyMu.Unlock()

	return client, true
}

func (s *Service) unregisterBrowserClient(c *browserClient) {
	s.browserMu.Lock()
	if c.isAdmin {
		delete(s.adminSubs, c)
		if set, ok := s.adminBySession[c.sessionTokenHash]; ok {
			delete(set, c)
			if len(set) == 0 {
				delete(s.adminBySession, c.sessionTokenHash)
			}
		}
	} else {
		delete(s.publicSubs, c)
	}
	s.browserMu.Unlock()
}

func (s *Service) serveBrowserClient(c *browserClient) {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.browserWriteLoop(c)
	}()

	// Read loop ignores client text messages per browser-ws-protocol.md §1 and detects disconnect.
	for {
		if _, _, err := c.conn.ReadMessage(); err != nil {
			break
		}
		_ = c.conn.SetReadDeadline(time.Now().Add(s.cfg.BrowserReadTimeout))
	}

	c.closeWithCode(websocket.CloseNormalClosure, "closed")
	wg.Wait()
}

func (s *Service) browserWriteLoop(c *browserClient) {
	pingTicker := time.NewTicker(s.cfg.BrowserPingInterval)
	defer pingTicker.Stop()

	var expCh <-chan time.Time
	var expTimer *time.Timer
	if c.isAdmin && c.sessionExpiresAt > 0 {
		ttl := time.Unix(c.sessionExpiresAt, 0).UTC().Sub(s.cfg.Now().UTC())
		if ttl < 0 {
			ttl = 0
		}
		expTimer = time.NewTimer(ttl)
		defer expTimer.Stop()
		expCh = expTimer.C
	}

	ctx := context.Background()

	for {
		select {
		case <-c.doneCh:
			return
		case raw := <-c.sendCh:
			if err := c.writeText(raw); err != nil {
				c.closeWithCode(websocket.CloseGoingAway, "write_error")
				return
			}
		case <-expCh:
			c.closeWithCode(CloseAdminSessionExpired, ReasonAdminSessionExpired)
			return
		case <-pingTicker.C:
			if c.isAdmin && !s.isAdminSessionValid(ctx, c.sessionTokenHash) {
				c.closeWithCode(CloseAdminSessionExpired, ReasonAdminSessionExpired)
				return
			}
			if err := c.writePing(); err != nil {
				c.closeWithCode(websocket.CloseGoingAway, "ping_failed")
				return
			}
		}
	}
}

func (s *Service) isAdminSessionValid(ctx context.Context, tokenHash string) bool {
	if tokenHash == "" {
		return false
	}
	if s.cfg.SessionValidator != nil {
		return s.cfg.SessionValidator(ctx, tokenHash)
	}
	// Fallback check against SQLite sessions table if no auth.Service validator was injected.
	var expiresAt int64
	err := s.store.Reader.QueryRowContext(
		ctx,
		"SELECT expires_at FROM sessions WHERE token_hash = ?",
		tokenHash,
	).Scan(&expiresAt)
	if err != nil {
		return false
	}
	return expiresAt > s.cfg.Now().UTC().Unix()
}

func (s *Service) allowsPublicWSOrigin(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	}
	if len(origins) > 1 {
		return false
	}
	gotCanonical, err := auth.ParseCanonicalOrigin(origins[0], false)
	if err != nil {
		return false
	}
	if gotCanonical == s.publicOrigin {
		return true
	}
	u, err := url.Parse(origins[0])
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func (s *Service) notifyMachineUpserted(view AdminMachine) {
	ts := formatRFC3339(s.cfg.Now().UTC().Unix())
	s.broadcastAdminFrame(BrowserEventEnvelope{
		Type: "machine_upserted",
		TS:   ts,
		Data: struct {
			Machine AdminMachine `json:"machine"`
		}{
			Machine: view,
		},
	})
	if view.IsPublic {
		s.broadcastPublicFrame(BrowserEventEnvelope{
			Type: "machine_upserted",
			TS:   ts,
			Data: struct {
				Machine PublicMachineSummary `json:"machine"`
			}{
				Machine: view.ToPublicSummary(),
			},
		})
	}
}

func (s *Service) notifyAdminMachineUpserted(view AdminMachine) {
	ts := formatRFC3339(s.cfg.Now().UTC().Unix())
	s.broadcastAdminFrame(BrowserEventEnvelope{
		Type: "machine_upserted",
		TS:   ts,
		Data: struct {
			Machine AdminMachine `json:"machine"`
		}{
			Machine: view,
		},
	})
}

func (s *Service) notifyPublicMachineRemoved(machineID string) {
	ts := formatRFC3339(s.cfg.Now().UTC().Unix())
	s.broadcastPublicFrame(BrowserEventEnvelope{
		Type: "machine_removed",
		TS:   ts,
		Data: struct {
			MachineID string `json:"machine_id"`
		}{
			MachineID: machineID,
		},
	})
}

func (s *Service) notifyMachineRemoved(machineID string, notifyPublic bool) {
	ts := formatRFC3339(s.cfg.Now().UTC().Unix())
	env := BrowserEventEnvelope{
		Type: "machine_removed",
		TS:   ts,
		Data: struct {
			MachineID string `json:"machine_id"`
		}{
			MachineID: machineID,
		},
	}
	s.broadcastAdminFrame(env)
	if notifyPublic {
		s.broadcastPublicFrame(env)
	}
}

func (s *Service) notifyRealtime(machineID string, isPublic bool, lastSeenRFC3339 string, metrics protocol.RealtimeMetrics) {
	lastSeen := lastSeenRFC3339
	env := BrowserEventEnvelope{
		Type: "realtime",
		TS:   lastSeenRFC3339,
		Data: BrowserRealtimeData{
			MachineID:     machineID,
			Online:        true,
			LastSeenAt:    &lastSeen,
			LatestMetrics: *cloneRealtimeMetricsPtr(&metrics),
		},
	}
	s.broadcastAdminFrame(env)
	if isPublic {
		s.broadcastPublicFrame(env)
	}
}

func (s *Service) broadcastPublicFrame(env BrowserEventEnvelope) {
	s.browserMu.RLock()
	if len(s.publicSubs) == 0 {
		s.browserMu.RUnlock()
		return
	}
	raw, err := json.Marshal(env)
	if err != nil {
		s.browserMu.RUnlock()
		s.logger.Error("marshal public browser ws frame failed", slog.Any("error", err))
		return
	}
	for c := range s.publicSubs {
		c.enqueue(raw)
	}
	s.browserMu.RUnlock()
}

func (s *Service) broadcastAdminFrame(env BrowserEventEnvelope) {
	s.browserMu.RLock()
	if len(s.adminSubs) == 0 {
		s.browserMu.RUnlock()
		return
	}
	raw, err := json.Marshal(env)
	if err != nil {
		s.browserMu.RUnlock()
		s.logger.Error("marshal admin browser ws frame failed", slog.Any("error", err))
		return
	}
	for c := range s.adminSubs {
		c.enqueue(raw)
	}
	s.browserMu.RUnlock()
}

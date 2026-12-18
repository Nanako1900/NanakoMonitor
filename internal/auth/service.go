package auth

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/Nanako1900/NanakoMonitor/internal/db"
	"github.com/Nanako1900/NanakoMonitor/internal/version"
)

const (
	// SessionCookieName is the admin session cookie specified in openapi.yaml.
	SessionCookieName = "nanako_session"
	// OAuthStateCookieName is the short-lived pre-login PKCE + state cookie (ADR-0003 §决定.1).
	OAuthStateCookieName = "nanako_oauth"

	// SessionTTLSeconds is 7 days (604800 seconds) per AC-7 and ADR-0003 §决定.2.
	SessionTTLSeconds = 7 * 24 * 60 * 60
	// OAuthStateTTLSeconds is 10 minutes (600 seconds) per ADR-0003 §决定.1.
	OAuthStateTTLSeconds = 10 * 60

	oauthHTTPTimeout   = 10 * time.Second
	oauthRevokeTimeout = 3 * time.Second
	maxOAuthBodyBytes  = 64 << 10
	maxCookieValueLen  = 4096
)

// Config configures the Nanako OAuth 2.0 and admin session service.
type Config struct {
	PublicURL    string
	OAuthBaseURL string
	ClientID     string
	ClientSecret string
	AdminSubs    []string
	PanelVersion string
}

// LogValue ensures ClientSecret is never emitted if Config is passed to slog (AC-46).
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("public_url", c.PublicURL),
		slog.String("oauth_base_url", c.OAuthBaseURL),
		slog.Int("admin_subs_count", len(c.AdminSubs)),
		slog.String("panel_version", c.PanelVersion),
	)
}

// Session represents a validated admin session loaded from SQLite.
type Session struct {
	TokenHash string
	Sub       string
	Name      string
	Picture   string
	CreatedAt int64
	ExpiresAt int64
}

type sessionContextKey struct{}

// SessionFromContext returns the authenticated admin Session attached by RequireAdmin.
func SessionFromContext(ctx context.Context) (Session, bool) {
	if ctx == nil {
		return Session{}, false
	}
	sess, ok := ctx.Value(sessionContextKey{}).(Session)
	return sess, ok
}

// Option customizes a Service instance (used in tests for deterministic clock or custom HTTP transport).
type Option func(*Service)

// WithClock overrides time.Now for deterministic session and cookie expiration tests.
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.now = now
		}
	}
}

// WithHTTPClient overrides the HTTP client used to talk to Nanako OAuth endpoints.
func WithHTTPClient(client *http.Client) Option {
	return func(s *Service) {
		if client != nil {
			s.oauthClient = client
		}
	}
}

// Service implements Nanako OAuth 2.0 login, SQLite-backed 7-day admin sessions,
// real-time ADMIN_SUBS whitelist verification, and write-request Origin checking.
type Service struct {
	store        *db.Store
	logger       *slog.Logger
	publicURL    string
	publicOrigin string
	redirectURI  string
	oauthBaseURL string
	clientID     string
	clientSecret string
	adminSubs    map[string]struct{}
	panelVersion string

	// oauthCookieKey is a 32-byte random HMAC-SHA256 key generated per process startup
	// and stored solely in memory; it never reuses NANAKO_CLIENT_SECRET (ADR-0003 §决定.1).
	oauthCookieKey [32]byte

	oauthClient  *http.Client
	revokeClient *http.Client
	now          func() time.Time

	mu               sync.RWMutex
	onSessionRevoked func(tokenHash string)
}

// NewService initializes an auth Service with a fresh in-memory 32-byte HMAC key.
func NewService(cfg Config, store *db.Store, logger *slog.Logger, opts ...Option) (*Service, error) {
	if store == nil || store.Writer == nil || store.Reader == nil {
		return nil, errors.New("auth: database store must not be nil")
	}
	publicURL := strings.TrimSuffix(strings.TrimSpace(cfg.PublicURL), "/")
	publicOrigin, err := ParseCanonicalOrigin(publicURL, true)
	if err != nil {
		return nil, fmt.Errorf("auth: invalid PUBLIC_URL %q: %w", cfg.PublicURL, err)
	}

	oauthBase := strings.TrimSuffix(strings.TrimSpace(cfg.OAuthBaseURL), "/")
	if oauthBase == "" {
		return nil, errors.New("auth: OAuthBaseURL must not be empty")
	}
	if _, err := ParseCanonicalOrigin(oauthBase, true); err != nil {
		return nil, fmt.Errorf("auth: invalid OAuthBaseURL %q: %w", cfg.OAuthBaseURL, err)
	}

	adminSet := make(map[string]struct{}, len(cfg.AdminSubs))
	for _, sub := range cfg.AdminSubs {
		trimmed := strings.TrimSpace(sub)
		if trimmed != "" {
			adminSet[trimmed] = struct{}{}
		}
	}
	if len(adminSet) > 0 {
		if strings.TrimSpace(cfg.ClientID) == "" {
			return nil, errors.New("auth: ClientID is required when AdminSubs is non-empty")
		}
		if cfg.ClientSecret == "" {
			return nil, errors.New("auth: ClientSecret is required when AdminSubs is non-empty")
		}
	}

	var cookieKey [32]byte
	if _, err := rand.Read(cookieKey[:]); err != nil {
		return nil, fmt.Errorf("auth: generate in-memory oauth cookie key: %w", err)
	}

	if logger == nil {
		logger = slog.Default()
	}
	panelVer := strings.TrimSpace(cfg.PanelVersion)
	if panelVer == "" {
		panelVer = version.Version
	}

	noRedirect := func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	svc := &Service{
		store:          store,
		logger:         logger,
		publicURL:      publicURL,
		publicOrigin:   publicOrigin,
		redirectURI:    publicURL + "/auth/callback",
		oauthBaseURL:   oauthBase,
		clientID:       strings.TrimSpace(cfg.ClientID),
		clientSecret:   cfg.ClientSecret,
		adminSubs:      adminSet,
		panelVersion:   panelVer,
		oauthCookieKey: cookieKey,
		oauthClient: &http.Client{
			Timeout:       oauthHTTPTimeout,
			CheckRedirect: noRedirect,
		},
		revokeClient: &http.Client{
			Timeout:       oauthRevokeTimeout,
			CheckRedirect: noRedirect,
		},
		now: time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(svc)
		}
	}
	return svc, nil
}

// SetOnSessionRevoked registers an optional callback invoked whenever a session is
// explicitly logged out or revoked due to ADMIN_SUBS removal (used by NNK-12 to close
// active /api/v1/admin/ws connections with Close 4401).
func (s *Service) SetOnSessionRevoked(fn func(tokenHash string)) {
	s.mu.Lock()
	s.onSessionRevoked = fn
	s.mu.Unlock()
}

func (s *Service) notifySessionRevoked(tokenHash string) {
	s.mu.RLock()
	fn := s.onSessionRevoked
	s.mu.RUnlock()
	if fn != nil {
		fn(tokenHash)
	}
}

// IsSessionValid reports whether tokenHash still corresponds to a non-expired row
// in the sessions table whose sub remains in the active ADMIN_SUBS whitelist.
// Used by /api/v1/admin/ws periodic heartbeats (AC-5, AC-6, AC-7).
func (s *Service) IsSessionValid(ctx context.Context, tokenHash string) bool {
	if s == nil || tokenHash == "" {
		return false
	}
	var sub string
	var expiresAt int64
	err := s.store.Reader.QueryRowContext(
		ctx,
		`SELECT sub, expires_at FROM sessions WHERE token_hash = ?`,
		tokenHash,
	).Scan(&sub, &expiresAt)
	if err != nil {
		return false
	}
	if expiresAt <= s.now().UTC().Unix() {
		return false
	}
	_, allowed := s.adminSubs[sub]
	return allowed
}

// DeleteExpiredSessions deletes expired rows from the sessions table (for periodic cleanup).
func (s *Service) DeleteExpiredSessions(ctx context.Context) (int64, error) {
	res, err := s.store.Writer.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= ?", s.now().UTC().Unix())
	if err != nil {
		return 0, fmt.Errorf("delete expired sessions: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// RequireAdmin enforces the contract-fixed authentication and authorization pipeline
// on admin API routes (/api/v1/admin/*):
//  1. Valid, non-expired nanako_session cookie -> otherwise 401 UNAUTHORIZED (AC-1, AC-6, AC-7)
//  2. Real-time session.Sub ∈ ADMIN_SUBS check -> otherwise delete session & return 403 FORBIDDEN (AC-5, AC-8)
//  3. For write operations (POST/PUT/PATCH/DELETE, i.e. any non-GET/HEAD method), any protocol
//     Upgrade request (e.g. Upgrade: websocket), or /api/v1/admin/ws, Origin header must equal
//     PUBLIC_URL's Origin -> otherwise 403 ORIGIN_MISMATCH (AC-9)
//
// On success, the validated Session is stored in r.Context() (retrieve with SessionFromContext).
func (s *Service) RequireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, authStatus, err := s.authenticateRequest(r.Context(), r)
		if err != nil {
			s.logger.ErrorContext(r.Context(), "admin session lookup failed", slog.Any("error", err))
			writeErrorJSON(w, http.StatusInternalServerError, "INTERNAL_ERROR", "会话校验失败")
			return
		}

		switch authStatus {
		case sessionUnauthorized:
			writeErrorJSON(w, http.StatusUnauthorized, "UNAUTHORIZED", "未登录或会话已失效")
			return
		case sessionForbiddenRemoved:
			s.revokeSessionAndClearCookie(r.Context(), w, sess.TokenHash)
			writeErrorJSON(w, http.StatusForbidden, "FORBIDDEN", "当前账号已不在管理员白名单中")
			return
		}

		if requiresAdminOriginCheck(r) {
			if !MatchesOrigin(r, s.publicOrigin) {
				writeErrorJSON(w, http.StatusForbidden, "ORIGIN_MISMATCH", "请求 Origin 与 PUBLIC_URL 不一致")
				return
			}
		}

		ctx := context.WithValue(r.Context(), sessionContextKey{}, sess)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func requiresAdminOriginCheck(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return true
	}
	if len(r.Header.Values("Upgrade")) > 0 {
		return true
	}
	for _, connVal := range r.Header.Values("Connection") {
		for _, token := range strings.Split(connVal, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
				return true
			}
		}
	}
	cleanPath := path.Clean("/" + r.URL.Path)
	return cleanPath == "/api/v1/admin/ws"
}

// RequireOrigin enforces Origin == PUBLIC_URL regardless of HTTP method.
// Compose inside RequireAdmin (or use RequireAdminWithOrigin) on GET /api/v1/admin/ws
// so WebSocket handshakes enforce 401 -> 403 FORBIDDEN -> 403 ORIGIN_MISMATCH in contract order.
func (s *Service) RequireOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !MatchesOrigin(r, s.publicOrigin) {
			writeErrorJSON(w, http.StatusForbidden, "ORIGIN_MISMATCH", "请求 Origin 与 PUBLIC_URL 不一致")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireAdminWithOrigin combines RequireAdmin and RequireOrigin in contract order:
// 401 UNAUTHORIZED -> 403 FORBIDDEN -> 403 ORIGIN_MISMATCH.
func (s *Service) RequireAdminWithOrigin(next http.Handler) http.Handler {
	return s.RequireAdmin(s.RequireOrigin(next))
}

// GuardAdminPage protects /admin and all /admin/* frontend SPA routes (AC-1, AC-2, AC-5, AC-8):
//   - Empty ADMIN_SUBS -> 403 HTML page ("返回公开首页")
//   - Missing/expired session -> 302 redirect to Nanako /oauth/authorize with PKCE + state
//   - Valid session whose sub was removed from ADMIN_SUBS -> delete session + 403 HTML page ("返回公开首页")
//   - Valid whitelisted admin -> delegates to spaHandler (200 SPA HTML)
func (s *Service) GuardAdminPage(spaHandler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}

		if len(s.adminSubs) == 0 {
			if tokenHash, ok := extractSessionTokenHash(r); ok {
				s.revokeSessionAndClearCookie(r.Context(), w, tokenHash)
			}
			renderAuthResultPage(w, r, http.StatusForbidden, authResultPageData{
				PageTitle: "无权限访问管理后台",
				Heading:   "无权限访问管理后台",
				Message:   "当前未配置管理员或账号无权限。",
				LinkText:  "返回公开首页",
				LinkHref:  "/",
			})
			return
		}

		sess, authStatus, err := s.authenticateRequest(r.Context(), r)
		if err != nil {
			s.logger.ErrorContext(r.Context(), "guard admin page session lookup failed", slog.Any("error", err))
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			return
		}

		switch authStatus {
		case sessionUnauthorized:
			target := r.URL.Path
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			s.startOAuthRedirect(w, r, SanitizeReturnTo(target))
			return
		case sessionForbiddenRemoved:
			s.revokeSessionAndClearCookie(r.Context(), w, sess.TokenHash)
			renderAuthResultPage(w, r, http.StatusForbidden, authResultPageData{
				PageTitle: "无权限访问管理后台",
				Heading:   "无权限访问管理后台",
				Message:   "当前未配置管理员或账号无权限。",
				LinkText:  "返回公开首页",
				LinkHref:  "/",
			})
			return
		}

		w.Header().Set("Cache-Control", "no-store")
		spaHandler.ServeHTTP(w, r)
	})
}

// HandleLogin handles GET /auth/login (explicit login start & retry entry from login failure page).
func (s *Service) HandleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if len(s.adminSubs) == 0 {
		renderAuthResultPage(w, r, http.StatusForbidden, authResultPageData{
			PageTitle: "后台登录未启用",
			Heading:   "后台登录未启用",
			Message:   "管理员白名单为空。",
			LinkText:  "返回公开首页",
			LinkHref:  "/",
		})
		return
	}

	returnTo := SanitizeReturnTo(r.URL.Query().Get("return_to"))
	s.startOAuthRedirect(w, r, returnTo)
}

// HandleCallback handles GET /auth/callback (AC-2, AC-3, AC-4, AC-7, AC-8, AC-46).
func (s *Service) HandleCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	// Always expire the single-use pre-login cookie upon hitting callback.
	clearOAuthStateCookie(w)

	if len(s.adminSubs) == 0 {
		renderAuthResultPage(w, r, http.StatusForbidden, authResultPageData{
			PageTitle: "无权限",
			Heading:   "无权限",
			Message:   "当前 Nanako 账号不在管理员白名单中。",
			LinkText:  "返回公开首页",
			LinkHref:  "/",
		})
		return
	}

	q := r.URL.Query()
	if upstreamErr := q.Get("error"); upstreamErr != "" {
		s.logger.WarnContext(r.Context(), "oauth callback received upstream error",
			slog.String("oauth_error", sanitizeLogToken(upstreamErr)),
		)
		s.renderLoginFailed(w, r)
		return
	}

	stateValues := q["state"]
	codeValues := q["code"]
	if len(stateValues) != 1 || stateValues[0] == "" || len(codeValues) != 1 || codeValues[0] == "" {
		s.logger.WarnContext(r.Context(), "oauth callback missing or duplicate code/state parameter")
		s.renderLoginFailed(w, r)
		return
	}
	queryState := stateValues[0]
	code := codeValues[0]

	payload, err := s.verifyOAuthStateCookie(r, queryState)
	if err != nil {
		s.logger.WarnContext(r.Context(), "oauth callback state verification failed",
			slog.String("reason", err.Error()),
		)
		s.renderLoginFailed(w, r)
		return
	}

	user, err := s.exchangeCodeAndFetchUser(r.Context(), code, payload.CodeVerifier)
	if err != nil {
		s.logger.WarnContext(r.Context(), "oauth code exchange or userinfo failed",
			slog.String("reason", err.Error()),
		)
		s.renderLoginFailed(w, r)
		return
	}

	if _, allowed := s.adminSubs[user.Sub]; !allowed {
		s.logger.WarnContext(r.Context(), "oauth login rejected: account not in ADMIN_SUBS")
		renderAuthResultPage(w, r, http.StatusForbidden, authResultPageData{
			PageTitle: "无权限",
			Heading:   "无权限",
			Message:   "当前 Nanako 账号不在管理员白名单中。",
			LinkText:  "返回公开首页",
			LinkHref:  "/",
		})
		return
	}

	rawSessionToken, tokenHash, err := generateSessionToken()
	if err != nil {
		s.logger.ErrorContext(r.Context(), "generate session token failed", slog.Any("error", err))
		s.renderLoginFailed(w, r)
		return
	}

	nowUnix := s.now().UTC().Unix()
	expiresAt := nowUnix + SessionTTLSeconds
	if _, err := s.store.Writer.ExecContext(
		r.Context(),
		`INSERT INTO sessions (token_hash, sub, name, picture, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		tokenHash,
		user.Sub,
		user.Name,
		user.Picture,
		nowUnix,
		expiresAt,
	); err != nil {
		s.logger.ErrorContext(r.Context(), "persist admin session failed", slog.Any("error", err))
		s.renderLoginFailed(w, r)
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    rawSessionToken,
		Path:     "/",
		MaxAge:   SessionTTLSeconds,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", SanitizeReturnTo(payload.ReturnTo))
	w.WriteHeader(http.StatusFound)
}

type adminSessionResponse struct {
	Sub          string `json:"sub"`
	Name         string `json:"name"`
	Picture      string `json:"picture"`
	ExpiresAt    string `json:"expires_at"`
	PanelVersion string `json:"panel_version"`
}

// HandleGetSession handles GET /api/v1/admin/session (expects RequireAdmin upstream).
func (s *Service) HandleGetSession(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	sess, ok := SessionFromContext(r.Context())
	if !ok {
		writeErrorJSON(w, http.StatusUnauthorized, "UNAUTHORIZED", "未登录或会话已失效")
		return
	}

	writeJSON(w, http.StatusOK, adminSessionResponse{
		Sub:          sess.Sub,
		Name:         sess.Name,
		Picture:      sess.Picture,
		ExpiresAt:    time.Unix(sess.ExpiresAt, 0).UTC().Format(time.RFC3339),
		PanelVersion: s.panelVersion,
	})
}

// HandleLogout handles POST /api/v1/admin/session/logout (expects RequireAdmin upstream).
func (s *Service) HandleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	sess, ok := SessionFromContext(r.Context())
	if !ok {
		writeErrorJSON(w, http.StatusUnauthorized, "UNAUTHORIZED", "未登录或会话已失效")
		return
	}

	if _, err := s.store.Writer.ExecContext(r.Context(), "DELETE FROM sessions WHERE token_hash = ?", sess.TokenHash); err != nil {
		s.logger.ErrorContext(r.Context(), "delete session on logout failed", slog.Any("error", err))
		writeErrorJSON(w, http.StatusInternalServerError, "INTERNAL_ERROR", "退出登录失败")
		return
	}

	s.notifySessionRevoked(sess.TokenHash)
	clearSessionCookie(w)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

type sessionAuthResult int

const (
	sessionOK sessionAuthResult = iota
	sessionUnauthorized
	sessionForbiddenRemoved
)

func (s *Service) authenticateRequest(ctx context.Context, r *http.Request) (Session, sessionAuthResult, error) {
	tokenHash, ok := extractSessionTokenHash(r)
	if !ok {
		return Session{}, sessionUnauthorized, nil
	}

	var sess Session
	err := s.store.Reader.QueryRowContext(
		ctx,
		`SELECT token_hash, sub, name, picture, created_at, expires_at
		 FROM sessions WHERE token_hash = ?`,
		tokenHash,
	).Scan(&sess.TokenHash, &sess.Sub, &sess.Name, &sess.Picture, &sess.CreatedAt, &sess.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, sessionUnauthorized, nil
	}
	if err != nil {
		return Session{}, sessionUnauthorized, err
	}

	if sess.ExpiresAt <= s.now().UTC().Unix() {
		return Session{}, sessionUnauthorized, nil
	}

	if _, allowed := s.adminSubs[sess.Sub]; !allowed {
		return sess, sessionForbiddenRemoved, nil
	}

	return sess, sessionOK, nil
}

func (s *Service) revokeSessionAndClearCookie(ctx context.Context, w http.ResponseWriter, tokenHash string) {
	if tokenHash != "" {
		if _, err := s.store.Writer.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", tokenHash); err != nil {
			s.logger.ErrorContext(ctx, "delete revoked admin session failed", slog.Any("error", err))
		}
		s.notifySessionRevoked(tokenHash)
	}
	clearSessionCookie(w)
}

func extractSessionTokenHash(r *http.Request) (string, bool) {
	if r == nil {
		return "", false
	}
	c, err := r.Cookie(SessionCookieName)
	if err != nil || c.Value == "" || len(c.Value) > maxCookieValueLen {
		return "", false
	}
	sum := sha256.Sum256([]byte(c.Value))
	return hex.EncodeToString(sum[:]), true
}

func generateSessionToken() (rawToken string, tokenHash string, err error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", "", err
	}
	rawToken = "s_" + base64.RawURLEncoding.EncodeToString(buf[:])
	sum := sha256.Sum256([]byte(rawToken))
	return rawToken, hex.EncodeToString(sum[:]), nil
}

type oauthStatePayload struct {
	State        string `json:"state"`
	CodeVerifier string `json:"code_verifier"`
	ReturnTo     string `json:"return_to"`
	Exp          int64  `json:"exp"`
}

func (s *Service) startOAuthRedirect(w http.ResponseWriter, r *http.Request, returnTo string) {
	state, err := randomBase64URL(32)
	if err != nil {
		s.logger.ErrorContext(r.Context(), "generate oauth state failed", slog.Any("error", err))
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	codeVerifier, err := randomBase64URL(32)
	if err != nil {
		s.logger.ErrorContext(r.Context(), "generate pkce code_verifier failed", slog.Any("error", err))
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	challengeSum := sha256.Sum256([]byte(codeVerifier))
	codeChallenge := base64.RawURLEncoding.EncodeToString(challengeSum[:])

	cookieVal, err := s.signOAuthStateCookie(oauthStatePayload{
		State:        state,
		CodeVerifier: codeVerifier,
		ReturnTo:     returnTo,
		Exp:          s.now().UTC().Unix() + OAuthStateTTLSeconds,
	})
	if err != nil {
		s.logger.ErrorContext(r.Context(), "encode oauth state cookie failed", slog.Any("error", err))
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     OAuthStateCookieName,
		Value:    cookieVal,
		Path:     "/auth/callback",
		MaxAge:   OAuthStateTTLSeconds,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})

	q := url.Values{}
	q.Set("client_id", s.clientID)
	q.Set("redirect_uri", s.redirectURI)
	q.Set("response_type", "code")
	q.Set("scope", "profile")
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	q.Set("state", state)

	authorizeURL := s.oauthBaseURL + "/oauth/authorize?" + q.Encode()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", authorizeURL)
	w.WriteHeader(http.StatusFound)
}

func (s *Service) signOAuthStateCookie(p oauthStatePayload) (string, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	encoded := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, s.oauthCookieKey[:])
	_, _ = mac.Write([]byte(encoded))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return encoded + "." + sig, nil
}

func (s *Service) verifyOAuthStateCookie(r *http.Request, queryState string) (oauthStatePayload, error) {
	c, err := r.Cookie(OAuthStateCookieName)
	if err != nil || c.Value == "" || len(c.Value) > maxCookieValueLen {
		return oauthStatePayload{}, errors.New("missing_or_oversized_state_cookie")
	}
	encoded, sigEncoded, ok := strings.Cut(c.Value, ".")
	if !ok || encoded == "" || sigEncoded == "" {
		return oauthStatePayload{}, errors.New("malformed_state_cookie")
	}
	gotSig, err := base64.RawURLEncoding.DecodeString(sigEncoded)
	if err != nil {
		return oauthStatePayload{}, errors.New("invalid_state_cookie_signature_encoding")
	}

	mac := hmac.New(sha256.New, s.oauthCookieKey[:])
	_, _ = mac.Write([]byte(encoded))
	expectedSig := mac.Sum(nil)
	if !hmac.Equal(gotSig, expectedSig) {
		return oauthStatePayload{}, errors.New("state_cookie_hmac_mismatch")
	}

	rawJSON, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return oauthStatePayload{}, errors.New("invalid_state_cookie_payload_encoding")
	}
	var payload oauthStatePayload
	if err := json.Unmarshal(rawJSON, &payload); err != nil {
		return oauthStatePayload{}, errors.New("invalid_state_cookie_json")
	}
	if payload.Exp < s.now().UTC().Unix() {
		return oauthStatePayload{}, errors.New("state_cookie_expired")
	}
	if payload.State == "" || payload.CodeVerifier == "" {
		return oauthStatePayload{}, errors.New("empty_state_or_verifier")
	}
	if subtle.ConstantTimeCompare([]byte(queryState), []byte(payload.State)) != 1 {
		return oauthStatePayload{}, errors.New("state_mismatch")
	}
	return payload, nil
}

type nanakoUserProfile struct {
	Sub     string
	Name    string
	Picture string
}

type oauthTokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
}

type oauthErrorResponse struct {
	Error string `json:"error"`
}

type oauthUserInfoWire struct {
	Sub     opaqueSub `json:"sub"`
	Name    string    `json:"name"`
	Picture string    `json:"picture"`
}

type opaqueSub string

func (o *opaqueSub) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*o = ""
		return nil
	}
	if trimmed[0] == '"' {
		var str string
		if err := json.Unmarshal(trimmed, &str); err != nil {
			return err
		}
		*o = opaqueSub(str)
		return nil
	}
	for _, b := range trimmed {
		if b < '0' || b > '9' {
			return errors.New("invalid non-string sub value")
		}
	}
	*o = opaqueSub(string(trimmed))
	return nil
}

// exchangeCodeAndFetchUser performs the POST /oauth/token exchange and GET /oauth/userinfo
// lookup, then best-effort revokes and immediately discards Nanako's access_token and
// refresh_token within this function scope so neither token can ever be persisted or logged (AC-46).
func (s *Service) exchangeCodeAndFetchUser(ctx context.Context, code, codeVerifier string) (nanakoUserProfile, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", s.redirectURI)
	form.Set("client_id", s.clientID)
	form.Set("client_secret", s.clientSecret)
	form.Set("code_verifier", codeVerifier)

	tokenReq, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		s.oauthBaseURL+"/oauth/token",
		strings.NewReader(form.Encode()),
	)
	if err != nil {
		return nanakoUserProfile{}, errors.New("build_token_request_failed")
	}
	tokenReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokenReq.Header.Set("Accept", "application/json")

	tokenResp, err := s.oauthClient.Do(tokenReq)
	if err != nil {
		return nanakoUserProfile{}, errors.New("token_endpoint_unreachable")
	}
	tokenBody, readErr := io.ReadAll(io.LimitReader(tokenResp.Body, maxOAuthBodyBytes))
	_ = tokenResp.Body.Close()
	if readErr != nil {
		return nanakoUserProfile{}, errors.New("read_token_response_failed")
	}

	if tokenResp.StatusCode != http.StatusOK {
		var errPayload oauthErrorResponse
		_ = json.Unmarshal(tokenBody, &errPayload)
		return nanakoUserProfile{}, fmt.Errorf("token_endpoint_status_%d_%s", tokenResp.StatusCode, sanitizeLogToken(errPayload.Error))
	}

	var tokens oauthTokenResponse
	if err := json.Unmarshal(tokenBody, &tokens); err != nil || tokens.AccessToken == "" {
		clearBytes(tokenBody)
		return nanakoUserProfile{}, errors.New("invalid_token_response_payload")
	}
	clearBytes(tokenBody)

	// Always revoke and discard Nanako tokens before returning from this function (AC-46).
	defer func() {
		if tokens.RefreshToken != "" {
			s.bestEffortRevokeToken(ctx, tokens.RefreshToken, "refresh_token")
		}
		if tokens.AccessToken != "" {
			s.bestEffortRevokeToken(ctx, tokens.AccessToken, "access_token")
		}
		tokens.AccessToken = ""
		tokens.RefreshToken = ""
	}()

	userReq, err := http.NewRequestWithContext(ctx, http.MethodGet, s.oauthBaseURL+"/oauth/userinfo", nil)
	if err != nil {
		return nanakoUserProfile{}, errors.New("build_userinfo_request_failed")
	}
	userReq.Header.Set("Authorization", "Bearer "+tokens.AccessToken)
	userReq.Header.Set("Accept", "application/json")

	userResp, err := s.oauthClient.Do(userReq)
	if err != nil {
		return nanakoUserProfile{}, errors.New("userinfo_endpoint_unreachable")
	}
	userBody, readErr := io.ReadAll(io.LimitReader(userResp.Body, maxOAuthBodyBytes))
	_ = userResp.Body.Close()
	if readErr != nil {
		return nanakoUserProfile{}, errors.New("read_userinfo_response_failed")
	}
	if userResp.StatusCode != http.StatusOK {
		var errPayload oauthErrorResponse
		_ = json.Unmarshal(userBody, &errPayload)
		return nanakoUserProfile{}, fmt.Errorf("userinfo_endpoint_status_%d_%s", userResp.StatusCode, sanitizeLogToken(errPayload.Error))
	}

	var wire oauthUserInfoWire
	if err := json.Unmarshal(userBody, &wire); err != nil {
		return nanakoUserProfile{}, errors.New("invalid_userinfo_json")
	}

	sub := string(wire.Sub)
	if sub == "" || len(sub) > 256 {
		return nanakoUserProfile{}, errors.New("missing_or_invalid_userinfo_sub")
	}
	name := sanitizeDisplayText(wire.Name, 128)
	if name == "" {
		name = sub
	}
	picture := sanitizeDisplayText(wire.Picture, 1024)

	return nanakoUserProfile{
		Sub:     sub,
		Name:    name,
		Picture: picture,
	}, nil
}

func (s *Service) bestEffortRevokeToken(parentCtx context.Context, token, hint string) {
	if token == "" {
		return
	}
	ctx, cancel := context.WithTimeout(parentCtx, oauthRevokeTimeout)
	defer cancel()

	form := url.Values{}
	form.Set("client_id", s.clientID)
	form.Set("client_secret", s.clientSecret)
	form.Set("token", token)
	if hint != "" {
		form.Set("token_type_hint", hint)
	}

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		s.oauthBaseURL+"/oauth/revoke",
		strings.NewReader(form.Encode()),
	)
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	client := s.revokeClient
	if client == nil {
		client = s.oauthClient
	}
	resp, err := client.Do(req)
	if err != nil {
		s.logger.DebugContext(ctx, "best-effort oauth token revoke failed", slog.String("hint", hint))
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode >= 400 {
		s.logger.DebugContext(ctx, "best-effort oauth token revoke returned non-2xx",
			slog.String("hint", hint),
			slog.Int("status", resp.StatusCode),
		)
	}
}

func (s *Service) renderLoginFailed(w http.ResponseWriter, r *http.Request) {
	renderAuthResultPage(w, r, http.StatusBadRequest, authResultPageData{
		PageTitle: "登录失败",
		Heading:   "登录失败",
		Message:   "登录状态校验失败或授权码已失效,请重试。",
		LinkText:  "重新登录",
		LinkHref:  "/auth/login",
	})
}

// SanitizeReturnTo validates an internal post-login redirect target per openapi.yaml:
// must start with /admin, must not start with // or contain backslashes/control characters,
// and its cleaned path must remain within /admin; valid paths are returned in their
// percent-escaped form (via u.EscapedPath()) so decoded control characters or backslashes
// never appear in the result; invalid values fall back to /admin.
func SanitizeReturnTo(raw string) string {
	if raw == "" || len(raw) > 1024 {
		return "/admin"
	}
	if strings.HasPrefix(raw, "//") || strings.Contains(raw, `\`) {
		return "/admin"
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return "/admin"
		}
	}
	if raw != "/admin" && !strings.HasPrefix(raw, "/admin/") && !strings.HasPrefix(raw, "/admin?") {
		return "/admin"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return "/admin"
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return "/admin"
		}
	}
	cleaned := path.Clean(u.Path)
	if cleaned != "/admin" && !strings.HasPrefix(cleaned, "/admin/") {
		return "/admin"
	}
	escaped := u.EscapedPath()
	if escaped == "" || escaped == "/admin/" {
		escaped = "/admin"
	}
	if escaped != "/admin" && !strings.HasPrefix(escaped, "/admin/") {
		return "/admin"
	}
	if u.RawQuery != "" {
		return escaped + "?" + u.RawQuery
	}
	return escaped
}

func randomBase64URL(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func clearOAuthStateCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     OAuthStateCookieName,
		Value:    "",
		Path:     "/auth/callback",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

func sanitizeLogToken(raw string) string {
	if raw == "" {
		return "unknown"
	}
	var b strings.Builder
	for i := 0; i < len(raw) && b.Len() < 48; i++ {
		ch := raw[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '-' {
			b.WriteByte(ch)
		}
	}
	if b.Len() == 0 {
		return "invalid"
	}
	return b.String()
}

func sanitizeDisplayText(raw string, maxRunes int) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	count := 0
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
		count++
		if count >= maxRunes {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func clearBytes(buf []byte) {
	for i := range buf {
		buf[i] = 0
	}
}

type errorBody struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

type errorResponse struct {
	Error errorBody `json:"error"`
}

func writeErrorJSON(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorResponse{
		Error: errorBody{
			Code:    code,
			Message: message,
		},
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

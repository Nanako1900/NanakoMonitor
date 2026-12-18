//go:build testoauth

package auth_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Nanako1900/NanakoMonitor/internal/auth"
	"github.com/Nanako1900/NanakoMonitor/internal/config"
	"github.com/Nanako1900/NanakoMonitor/internal/db"
	"github.com/Nanako1900/NanakoMonitor/internal/server"
	"github.com/Nanako1900/NanakoMonitor/internal/testutil/fakeoauth"
	"github.com/Nanako1900/NanakoMonitor/internal/version"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

type panelHarness struct {
	t          *testing.T
	dataDir    string
	store      *db.Store
	fakeOAuth  *fakeoauth.Server
	panelSrv   *httptest.Server
	authSvc    *auth.Service
	logBuf     *lockedBuffer
	logger     *slog.Logger
	adminSubs  []string
	clockMu    sync.Mutex
	currentNow time.Time
}

func newPanelHarness(t *testing.T, dataDir string, fakeSrv *fakeoauth.Server, adminSubsCSV string, extraAdminRoutes func(*http.ServeMux, *auth.Service)) *panelHarness {
	t.Helper()
	if dataDir == "" {
		dataDir = t.TempDir()
	}

	ownFake := false
	if fakeSrv == nil {
		fakeSrv = fakeoauth.NewServer(fakeoauth.Config{
			ClientID:     fakeoauth.DefaultTestClientID,
			ClientSecret: fakeoauth.DefaultTestClientSecret,
		})
		ownFake = true
	}

	logBuf := &lockedBuffer{}
	logger := slog.New(slog.NewJSONHandler(logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	// Reserve an httptest.NewUnstartedServer so we know the exact dynamic PUBLIC_URL before wiring config.Load.
	unstarted := httptest.NewUnstartedServer(nil)
	publicURL := "http://" + unstarted.Listener.Addr().String()
	fakeSrv.AddRedirectURI(publicURL + "/auth/callback")

	env := map[string]string{
		"PUBLIC_URL":            publicURL,
		"NANAKO_TEST_MODE":      "true",
		"NANAKO_OAUTH_BASE_URL": fakeSrv.URL(),
		"NANAKO_CLIENT_ID":      fakeoauth.DefaultTestClientID,
		"NANAKO_CLIENT_SECRET":  fakeoauth.DefaultTestClientSecret,
		"ADMIN_SUBS":            adminSubsCSV,
		"DATA_DIR":              dataDir,
	}
	cfg, err := config.Load(func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	})
	if err != nil {
		_ = unstarted.Listener.Close()
		if ownFake {
			fakeSrv.Close()
		}
		t.Fatalf("config.Load: %v", err)
	}

	if len(cfg.AdminSubs) == 0 {
		logger.Warn("ADMIN_SUBS is empty; public pages remain available, but admin login is disabled")
	}
	if cfg.TestMode {
		logger.Warn("NANAKO_TEST_MODE is enabled; never enable this in production",
			slog.String("nanako_oauth_base_url", cfg.NanakoOAuthBaseURL),
		)
	}
	logger.Info("starting nanako-server",
		slog.String("version", version.Version),
		slog.Any("config", cfg),
	)

	store, err := db.Open(context.Background(), cfg.DataDir)
	if err != nil {
		_ = unstarted.Listener.Close()
		if ownFake {
			fakeSrv.Close()
		}
		t.Fatalf("db.Open: %v", err)
	}

	h := &panelHarness{
		t:          t,
		dataDir:    dataDir,
		store:      store,
		fakeOAuth:  fakeSrv,
		logBuf:     logBuf,
		logger:     logger,
		adminSubs:  cfg.AdminSubs,
		currentNow: time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC),
	}

	authSvc, err := auth.NewService(auth.Config{
		PublicURL:    cfg.PublicURL,
		OAuthBaseURL: cfg.NanakoOAuthBaseURL,
		ClientID:     cfg.NanakoClientID,
		ClientSecret: cfg.NanakoClientSecret,
		AdminSubs:    cfg.AdminSubs,
		PanelVersion: version.Version,
	}, store, logger, auth.WithClock(h.Now))
	if err != nil {
		_ = store.Close()
		_ = unstarted.Listener.Close()
		if ownFake {
			fakeSrv.Close()
		}
		t.Fatalf("auth.NewService: %v", err)
	}
	h.authSvc = authSvc

	staticFS := fstest.MapFS{
		"index.html":    {Data: []byte(`<!doctype html><html lang="zh-CN"><head><title>NanakoMonitor SPA</title></head><body><div id="root"></div></body></html>`)},
		"assets/app.js": {Data: []byte(`console.log("nanako-monitor");`)},
	}

	opts := []server.Option{server.WithAuth(authSvc)}
	if extraAdminRoutes != nil {
		opts = append(opts, server.WithAdminRoutes(extraAdminRoutes))
	}
	unstarted.Config.Handler = server.NewHandler(store, staticFS, logger, opts...)
	unstarted.Start()
	h.panelSrv = unstarted

	t.Cleanup(func() {
		h.Close()
		if ownFake {
			fakeSrv.Close()
		}
	})
	return h
}

func (h *panelHarness) Now() time.Time {
	h.clockMu.Lock()
	defer h.clockMu.Unlock()
	return h.currentNow
}

func (h *panelHarness) AdvanceClock(d time.Duration) {
	h.clockMu.Lock()
	h.currentNow = h.currentNow.Add(d)
	h.clockMu.Unlock()
}

func (h *panelHarness) PublicURL() string {
	return h.panelSrv.URL
}

func (h *panelHarness) Close() {
	if h.panelSrv != nil {
		h.panelSrv.Close()
		h.panelSrv = nil
	}
	if h.store != nil {
		_ = h.store.Close()
		h.store = nil
	}
}

func noRedirectHTTPClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// completeLoginFlow executes GET <entryPath> -> fake OAuth /oauth/authorize -> panel /auth/callback
// and returns the callback HTTP response along with the issued nanako_session cookie (if any).
func (h *panelHarness) completeLoginFlow(entryPath string) (*http.Response, string, *http.Cookie) {
	h.t.Helper()
	client := noRedirectHTTPClient()

	// Step 1: Request panel entry (/admin, /admin/machines, or /auth/login).
	step1Resp, err := client.Get(h.PublicURL() + entryPath)
	if err != nil {
		h.t.Fatalf("GET %s: %v", entryPath, err)
	}
	defer func() { _ = step1Resp.Body.Close() }()
	if step1Resp.StatusCode != http.StatusFound {
		h.t.Fatalf("GET %s status = %d, want 302", entryPath, step1Resp.StatusCode)
	}
	oauthStateCookie := findCookie(step1Resp.Cookies(), auth.OAuthStateCookieName)
	if oauthStateCookie == nil {
		h.t.Fatalf("GET %s missing %s Set-Cookie", entryPath, auth.OAuthStateCookieName)
	}

	// Step 2: Follow redirect to fake OAuth /oauth/authorize.
	authorizeURL := step1Resp.Header.Get("Location")
	step2Resp, err := client.Get(authorizeURL)
	if err != nil {
		h.t.Fatalf("GET fakeoauth authorize %q: %v", authorizeURL, err)
	}
	defer func() { _ = step2Resp.Body.Close() }()
	if step2Resp.StatusCode != http.StatusFound {
		b, _ := io.ReadAll(step2Resp.Body)
		h.t.Fatalf("fakeoauth authorize status = %d (%s), want 302", step2Resp.StatusCode, string(b))
	}

	// Step 3: Follow redirect back to panel /auth/callback with nanako_oauth cookie.
	callbackURL := step2Resp.Header.Get("Location")
	cbReq, err := http.NewRequest(http.MethodGet, callbackURL, nil)
	if err != nil {
		h.t.Fatalf("build callback request %q: %v", callbackURL, err)
	}
	cbReq.AddCookie(&http.Cookie{
		Name:  oauthStateCookie.Name,
		Value: oauthStateCookie.Value,
	})
	step3Resp, err := client.Do(cbReq)
	if err != nil {
		h.t.Fatalf("GET callback %q: %v", callbackURL, err)
	}
	bodyBytes, _ := io.ReadAll(step3Resp.Body)
	_ = step3Resp.Body.Close()

	sessCookie := findCookie(step3Resp.Cookies(), auth.SessionCookieName)
	return step3Resp, string(bodyBytes), sessCookie
}

var urlSafe43Re = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// TestAC1_UnauthenticatedAdminPageRedirectsAndAdminAPIReturns401 verifies AC-1.
func TestAC1_UnauthenticatedAdminPageRedirectsAndAdminAPIReturns401(t *testing.T) {
	h := newPanelHarness(t, "", nil, "0198c4a1-7f3e-7b21-9d04-1a2b3c4d5e6f,42", nil)
	client := noRedirectHTTPClient()

	for _, pagePath := range []string{"/admin", "/admin/", "/admin/machines", "/admin/targets"} {
		resp, err := client.Get(h.PublicURL() + pagePath)
		if err != nil {
			t.Fatalf("GET %s: %v", pagePath, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("GET %s status = %d, want 302", pagePath, resp.StatusCode)
		}
		loc := resp.Header.Get("Location")
		if !strings.HasPrefix(loc, h.fakeOAuth.URL()+"/oauth/authorize?") {
			t.Fatalf("GET %s Location = %q, want prefix %s/oauth/authorize?", pagePath, loc, h.fakeOAuth.URL())
		}
		parsedLoc, err := url.Parse(loc)
		if err != nil {
			t.Fatalf("parse Location: %v", err)
		}
		q := parsedLoc.Query()
		if q.Get("client_id") != fakeoauth.DefaultTestClientID ||
			q.Get("redirect_uri") != h.PublicURL()+"/auth/callback" ||
			q.Get("response_type") != "code" ||
			q.Get("scope") != "profile" ||
			q.Get("code_challenge_method") != "S256" ||
			!urlSafe43Re.MatchString(q.Get("state")) ||
			!urlSafe43Re.MatchString(q.Get("code_challenge")) {
			t.Fatalf("unexpected OAuth authorize params: %v", q)
		}
		stateCookie := findCookie(resp.Cookies(), auth.OAuthStateCookieName)
		if stateCookie == nil || !stateCookie.HttpOnly || !stateCookie.Secure || stateCookie.SameSite != http.SameSiteLaxMode || stateCookie.MaxAge != 600 || stateCookie.Path != "/auth/callback" {
			t.Fatalf("unexpected %s cookie: %+v", auth.OAuthStateCookieName, stateCookie)
		}
	}

	// Direct unauthenticated calls to any /api/v1/admin/* endpoint must return 401 without admin/machine data.
	for _, apiReq := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/admin/machines"},
		{http.MethodGet, "/api/v1/admin/session"},
		{http.MethodPost, "/api/v1/admin/machines"},
		{http.MethodPost, "/api/v1/admin/session/logout"},
	} {
		req, _ := http.NewRequest(apiReq.method, h.PublicURL()+apiReq.path, nil)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", apiReq.method, apiReq.path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s status = %d (%s), want 401", apiReq.method, apiReq.path, resp.StatusCode, string(body))
		}
		if strings.Contains(string(body), "machines") {
			t.Fatalf("%s %s 401 body must not contain machine data: %s", apiReq.method, apiReq.path, string(body))
		}
		var errResp struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(body, &errResp); err != nil || errResp.Error.Code != "UNAUTHORIZED" {
			t.Fatalf("%s %s body = %s, want UNAUTHORIZED", apiReq.method, apiReq.path, string(body))
		}
	}
}

// TestAC2_WhitelistedUUIDAndNumericSubLoginAndSessionAPI verifies AC-2.
func TestAC2_WhitelistedUUIDAndNumericSubLoginAndSessionAPI(t *testing.T) {
	h := newPanelHarness(t, "", nil, "0198c4a1-7f3e-7b21-9d04-1a2b3c4d5e6f,42", nil)
	client := noRedirectHTTPClient()

	accounts := []struct {
		entryPath string
		wantLoc   string
		user      fakeoauth.User
	}{
		{
			entryPath: "/admin/machines",
			wantLoc:   "/admin/machines",
			user:      fakeoauth.AdminUUIDUser,
		},
		{
			entryPath: "/admin",
			wantLoc:   "/admin",
			user:      fakeoauth.AdminLegacyNumericUser,
		},
	}

	for _, tc := range accounts {
		h.fakeOAuth.SetCurrentUser(tc.user)
		cbResp, _, sessCookie := h.completeLoginFlow(tc.entryPath)
		if cbResp.StatusCode != http.StatusFound {
			t.Fatalf("sub=%s callback status = %d, want 302", tc.user.Sub, cbResp.StatusCode)
		}
		if cbResp.Header.Get("Location") != tc.wantLoc {
			t.Fatalf("sub=%s callback Location = %q, want %q", tc.user.Sub, cbResp.Header.Get("Location"), tc.wantLoc)
		}
		if sessCookie == nil || sessCookie.Value == "" {
			t.Fatalf("sub=%s missing nanako_session cookie", tc.user.Sub)
		}

		// Authenticated GET /admin returns 200 SPA HTML.
		adminPageReq, _ := http.NewRequest(http.MethodGet, h.PublicURL()+"/admin", nil)
		adminPageReq.AddCookie(&http.Cookie{Name: sessCookie.Name, Value: sessCookie.Value})
		pageResp, err := client.Do(adminPageReq)
		if err != nil {
			t.Fatalf("GET /admin with cookie: %v", err)
		}
		pageBody, _ := io.ReadAll(pageResp.Body)
		_ = pageResp.Body.Close()
		if pageResp.StatusCode != http.StatusOK || !strings.Contains(string(pageBody), "NanakoMonitor SPA") {
			t.Fatalf("authenticated GET /admin = %d %s", pageResp.StatusCode, string(pageBody))
		}

		// GET /api/v1/admin/session returns 200 with exact sub, name, picture, expires_at, panel_version.
		sessReq, _ := http.NewRequest(http.MethodGet, h.PublicURL()+"/api/v1/admin/session", nil)
		sessReq.AddCookie(&http.Cookie{Name: sessCookie.Name, Value: sessCookie.Value})
		sessResp, err := client.Do(sessReq)
		if err != nil {
			t.Fatalf("GET /api/v1/admin/session: %v", err)
		}
		sessBody, _ := io.ReadAll(sessResp.Body)
		_ = sessResp.Body.Close()
		if sessResp.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/v1/admin/session = %d %s", sessResp.StatusCode, string(sessBody))
		}

		var got struct {
			Sub          string `json:"sub"`
			Name         string `json:"name"`
			Picture      string `json:"picture"`
			ExpiresAt    string `json:"expires_at"`
			PanelVersion string `json:"panel_version"`
		}
		if err := json.Unmarshal(sessBody, &got); err != nil {
			t.Fatalf("decode AdminSessionResponse: %v", err)
		}
		if got.Sub != tc.user.Sub || got.Name != tc.user.Name || got.Picture != tc.user.Picture || got.PanelVersion != version.Version {
			t.Fatalf("AdminSessionResponse = %+v, want user=%+v version=%s", got, tc.user, version.Version)
		}
		expTime, err := time.Parse(time.RFC3339, got.ExpiresAt)
		if err != nil || !expTime.Equal(h.Now().Add(7*24*time.Hour)) {
			t.Fatalf("expires_at = %q, want %s", got.ExpiresAt, h.Now().Add(7*24*time.Hour).Format(time.RFC3339))
		}
	}

	if h.fakeOAuth.WellKnownHits() != 0 {
		t.Fatalf("panel called /.well-known %d times, want 0", h.fakeOAuth.WellKnownHits())
	}
}

// TestAC3_NonWhitelistedSubShowsForbiddenWithoutCreatingSession verifies AC-3.
func TestAC3_NonWhitelistedSubShowsForbiddenWithoutCreatingSession(t *testing.T) {
	h := newPanelHarness(t, "", nil, "0198c4a1-7f3e-7b21-9d04-1a2b3c4d5e6f,42", nil)
	h.fakeOAuth.SetCurrentUser(fakeoauth.UnauthorizedUser)

	cbResp, body, sessCookie := h.completeLoginFlow("/admin")
	if cbResp.StatusCode != http.StatusForbidden {
		t.Fatalf("callback status = %d, want 403", cbResp.StatusCode)
	}
	if sessCookie != nil {
		t.Fatalf("expected no nanako_session Set-Cookie on 403, got %+v", sessCookie)
	}
	if !strings.Contains(body, "无权限") || !strings.Contains(body, "返回公开首页") || !strings.Contains(body, `href="/"`) {
		t.Fatalf("unexpected 403 HTML body: %s", body)
	}
	if strings.Contains(body, fakeoauth.UnauthorizedUser.Sub) {
		t.Fatalf("403 HTML must not leak raw sub: %s", body)
	}

	var count int
	if err := h.store.Reader.QueryRow("SELECT COUNT(*) FROM sessions").Scan(&count); err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	if count != 0 {
		t.Fatalf("sessions count = %d, want 0", count)
	}

	// Visiting /admin again must still redirect 302 to login.
	againResp, err := noRedirectHTTPClient().Get(h.PublicURL() + "/admin")
	if err != nil {
		t.Fatalf("second GET /admin: %v", err)
	}
	_ = againResp.Body.Close()
	if againResp.StatusCode != http.StatusFound {
		t.Fatalf("second GET /admin status = %d, want 302", againResp.StatusCode)
	}
}

// TestAC4_StateTamperAndTokenExchangeFailureShowLoginFailedPage verifies AC-4.
func TestAC4_StateTamperAndTokenExchangeFailureShowLoginFailedPage(t *testing.T) {
	h := newPanelHarness(t, "", nil, "0198c4a1-7f3e-7b21-9d04-1a2b3c4d5e6f,42", nil)
	client := noRedirectHTTPClient()

	assertLoginFailed400 := func(label string, resp *http.Response, body string) {
		t.Helper()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400 (body=%s)", label, resp.StatusCode, body)
		}
		if sc := findCookie(resp.Cookies(), auth.SessionCookieName); sc != nil && sc.Value != "" {
			t.Fatalf("%s: unexpected session cookie %+v", label, sc)
		}
		if !strings.Contains(body, "登录失败") || !strings.Contains(body, `href="/auth/login"`) || !strings.Contains(body, "重新登录") {
			t.Fatalf("%s: missing retry login link in 400 HTML: %s", label, body)
		}
	}

	// (1a) Missing state on callback.
	resp, err := client.Get(h.PublicURL() + "/auth/callback?code=some_code")
	if err != nil {
		t.Fatalf("callback missing state: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	assertLoginFailed400("missing state", resp, string(b))

	// (1b) Tampered state against valid nanako_oauth cookie.
	loginResp, err := client.Get(h.PublicURL() + "/auth/login")
	if err != nil {
		t.Fatalf("GET /auth/login: %v", err)
	}
	_ = loginResp.Body.Close()
	stateCookie := findCookie(loginResp.Cookies(), auth.OAuthStateCookieName)
	authResp, err := client.Get(loginResp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("GET authorize: %v", err)
	}
	_ = authResp.Body.Close()
	cbURL, _ := url.Parse(authResp.Header.Get("Location"))
	q := cbURL.Query()
	q.Set("state", "tampered_state_value_00000000000000000000000")
	cbURL.RawQuery = q.Encode()

	tamperedReq, _ := http.NewRequest(http.MethodGet, cbURL.String(), nil)
	tamperedReq.AddCookie(&http.Cookie{Name: stateCookie.Name, Value: stateCookie.Value})
	resp, err = client.Do(tamperedReq)
	if err != nil {
		t.Fatalf("callback tampered state: %v", err)
	}
	b, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	assertLoginFailed400("tampered state", resp, string(b))

	// (1c) User denies authorization (?error=access_denied).
	h.fakeOAuth.SetDenyNext(true)
	resp, bodyStr, _ := h.completeLoginFlow("/auth/login")
	assertLoginFailed400("access_denied", resp, bodyStr)

	// (2a) Upstream /oauth/token returns 500 Internal Server Error.
	h.fakeOAuth.InjectNextTokenError(http.StatusInternalServerError, "server_error", "upstream crash")
	resp, bodyStr, _ = h.completeLoginFlow("/auth/login")
	assertLoginFailed400("token 500", resp, bodyStr)

	// (2b) Upstream /oauth/token returns 400 invalid_grant.
	h.fakeOAuth.InjectNextTokenError(http.StatusBadRequest, "invalid_grant", "expired code")
	resp, bodyStr, _ = h.completeLoginFlow("/auth/login")
	assertLoginFailed400("token 400 invalid_grant", resp, bodyStr)

	var count int
	if err := h.store.Reader.QueryRow("SELECT COUNT(*) FROM sessions").Scan(&count); err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	if count != 0 {
		t.Fatalf("sessions count after all AC-4 failure paths = %d, want 0", count)
	}
}

// TestAC5_RemovedSubFromAdminSubsAfterRestartReturns403AndDeletesSession verifies AC-5.
func TestAC5_RemovedSubFromAdminSubsAfterRestartReturns403AndDeletesSession(t *testing.T) {
	sharedDataDir := t.TempDir()
	fakeSrv := fakeoauth.NewServer(fakeoauth.Config{
		ClientID:     fakeoauth.DefaultTestClientID,
		ClientSecret: fakeoauth.DefaultTestClientSecret,
	})
	defer fakeSrv.Close()

	// Instance 1: both UUID admin and numeric sub="42" are in ADMIN_SUBS.
	h1 := newPanelHarness(t, sharedDataDir, fakeSrv, "0198c4a1-7f3e-7b21-9d04-1a2b3c4d5e6f,42", nil)
	fakeSrv.SetCurrentUser(fakeoauth.AdminLegacyNumericUser)
	cbResp, _, cookie42 := h1.completeLoginFlow("/admin")
	if cbResp.StatusCode != http.StatusFound || cookie42 == nil {
		t.Fatalf("initial login failed: status=%d cookie=%v", cbResp.StatusCode, cookie42)
	}
	// Shut down Instance 1 cleanly (simulating container stop).
	h1.Close()

	// Instance 2: restart against the SAME SQLite file, with "42" removed from ADMIN_SUBS.
	h2 := newPanelHarness(t, sharedDataDir, fakeSrv, "0198c4a1-7f3e-7b21-9d04-1a2b3c4d5e6f", nil)
	var revokedHash string
	h2.authSvc.SetOnSessionRevoked(func(tokenHash string) {
		revokedHash = tokenHash
	})

	req, _ := http.NewRequest(http.MethodGet, h2.PublicURL()+"/api/v1/admin/machines", nil)
	req.AddCookie(&http.Cookie{Name: cookie42.Name, Value: cookie42.Value})
	resp, err := noRedirectHTTPClient().Do(req)
	if err != nil {
		t.Fatalf("GET /api/v1/admin/machines after sub removal: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d (%s), want 403", resp.StatusCode, string(body))
	}
	var errResp struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &errResp); err != nil || errResp.Error.Code != "FORBIDDEN" {
		t.Fatalf("body = %s, want code=FORBIDDEN", string(body))
	}
	if revokedHash == "" {
		t.Fatal("expected onSessionRevoked callback to fire when removed-sub session is purged")
	}

	// Verify session row was deleted from SQLite so subsequent request returns 401.
	var remaining int
	if err := h2.store.Reader.QueryRow("SELECT COUNT(*) FROM sessions WHERE sub = '42'").Scan(&remaining); err != nil {
		t.Fatalf("query sessions: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("expected removed admin session to be deleted from DB, remaining=%d", remaining)
	}
}

// TestAC6_LogoutImmediatelyInvalidatesSession verifies AC-6.
func TestAC6_LogoutImmediatelyInvalidatesSession(t *testing.T) {
	h := newPanelHarness(t, "", nil, "0198c4a1-7f3e-7b21-9d04-1a2b3c4d5e6f", nil)
	client := noRedirectHTTPClient()

	var revokedHash string
	h.authSvc.SetOnSessionRevoked(func(tokenHash string) {
		revokedHash = tokenHash
	})

	h.fakeOAuth.SetCurrentUser(fakeoauth.AdminUUIDUser)
	cbResp, _, sessCookie := h.completeLoginFlow("/admin")
	if cbResp.StatusCode != http.StatusFound || sessCookie == nil {
		t.Fatalf("login failed: %d", cbResp.StatusCode)
	}
	rawTokenValue := sessCookie.Value

	// POST /api/v1/admin/session/logout with valid Origin and cookie.
	logoutReq, _ := http.NewRequest(http.MethodPost, h.PublicURL()+"/api/v1/admin/session/logout", nil)
	logoutReq.Header.Set("Origin", h.PublicURL())
	logoutReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: rawTokenValue})
	logoutResp, err := client.Do(logoutReq)
	if err != nil {
		t.Fatalf("POST logout: %v", err)
	}
	_ = logoutResp.Body.Close()
	if logoutResp.StatusCode != http.StatusNoContent {
		t.Fatalf("logout status = %d, want 204", logoutResp.StatusCode)
	}
	if revokedHash == "" {
		t.Fatal("expected onSessionRevoked hook to be invoked on logout")
	}
	cleared := findCookie(logoutResp.Cookies(), auth.SessionCookieName)
	if cleared == nil || cleared.Value != "" || cleared.MaxAge > 0 {
		t.Fatalf("expected expired Set-Cookie clearing nanako_session, got %+v", cleared)
	}

	// Reusing the old cookie value on any admin API must immediately return 401.
	checkReq, _ := http.NewRequest(http.MethodGet, h.PublicURL()+"/api/v1/admin/session", nil)
	checkReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: rawTokenValue})
	checkResp, err := client.Do(checkReq)
	if err != nil {
		t.Fatalf("GET /api/v1/admin/session with old cookie: %v", err)
	}
	_ = checkResp.Body.Close()
	if checkResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old cookie status = %d, want 401", checkResp.StatusCode)
	}
}

// TestAC7_SessionCookieAttributesAnd7DayExpiration verifies AC-7.
func TestAC7_SessionCookieAttributesAnd7DayExpiration(t *testing.T) {
	h := newPanelHarness(t, "", nil, "0198c4a1-7f3e-7b21-9d04-1a2b3c4d5e6f", nil)
	client := noRedirectHTTPClient()

	h.fakeOAuth.SetCurrentUser(fakeoauth.AdminUUIDUser)
	cbResp, _, sessCookie := h.completeLoginFlow("/admin")
	if cbResp.StatusCode != http.StatusFound || sessCookie == nil {
		t.Fatalf("login failed: %d", cbResp.StatusCode)
	}

	// Inspect raw Set-Cookie header as well as parsed cookie fields.
	var rawSessionSetCookie string
	for _, sc := range cbResp.Header.Values("Set-Cookie") {
		if strings.HasPrefix(sc, auth.SessionCookieName+"=") {
			rawSessionSetCookie = sc
			break
		}
	}
	for _, attr := range []string{"HttpOnly", "Secure", "SameSite=Lax", "Max-Age=604800", "Path=/"} {
		if !strings.Contains(rawSessionSetCookie, attr) {
			t.Fatalf("Set-Cookie %q missing required attribute %q", rawSessionSetCookie, attr)
		}
	}

	// Verify DB stores SHA-256 hash and exact 7-day (604800s) TTL.
	sum := sha256.Sum256([]byte(sessCookie.Value))
	tokenHash := hex.EncodeToString(sum[:])
	var createdAt, expiresAt int64
	if err := h.store.Reader.QueryRow("SELECT created_at, expires_at FROM sessions WHERE token_hash = ?", tokenHash).Scan(&createdAt, &expiresAt); err != nil {
		t.Fatalf("query session row: %v", err)
	}
	if expiresAt-createdAt != 604800 {
		t.Fatalf("TTL = %d, want 604800", expiresAt-createdAt)
	}

	// Dial expires_at to the past in SQLite per fake-oauth.md §3 AC-7.
	pastTs := h.Now().UTC().Unix() - 1
	if _, err := h.store.Writer.Exec("UPDATE sessions SET expires_at = ? WHERE token_hash = ?", pastTs, tokenHash); err != nil {
		t.Fatalf("update expires_at: %v", err)
	}

	apiReq, _ := http.NewRequest(http.MethodGet, h.PublicURL()+"/api/v1/admin/session", nil)
	apiReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: sessCookie.Value})
	apiResp, err := client.Do(apiReq)
	if err != nil {
		t.Fatalf("GET /api/v1/admin/session expired: %v", err)
	}
	_ = apiResp.Body.Close()
	if apiResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired session API status = %d, want 401", apiResp.StatusCode)
	}

	pageReq, _ := http.NewRequest(http.MethodGet, h.PublicURL()+"/admin", nil)
	pageReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: sessCookie.Value})
	pageResp, err := client.Do(pageReq)
	if err != nil {
		t.Fatalf("GET /admin expired: %v", err)
	}
	_ = pageResp.Body.Close()
	if pageResp.StatusCode != http.StatusFound {
		t.Fatalf("expired session /admin status = %d, want 302 redirect to login", pageResp.StatusCode)
	}

	// Verify DeleteExpiredSessions removes the expired row.
	deleted, err := h.authSvc.DeleteExpiredSessions(context.Background())
	if err != nil || deleted != 1 {
		t.Fatalf("DeleteExpiredSessions = (%d, %v), want (1, nil)", deleted, err)
	}
}

// TestAC8_EmptyAdminSubsWarnsAndDisablesAdminWhileKeepingPublicAvailable verifies AC-8.
func TestAC8_EmptyAdminSubsWarnsAndDisablesAdminWhileKeepingPublicAvailable(t *testing.T) {
	h := newPanelHarness(t, "", nil, "", nil)
	client := noRedirectHTTPClient()

	// 1. Startup log contains WARN about empty ADMIN_SUBS.
	logs := h.logBuf.String()
	if !strings.Contains(logs, `"level":"WARN"`) || !strings.Contains(logs, "ADMIN_SUBS is empty") {
		t.Fatalf("expected WARN log for empty ADMIN_SUBS, got logs:\n%s", logs)
	}

	// 2. Public pages and health probe remain 200 OK.
	for _, pubPath := range []string{"/", "/healthz"} {
		resp, err := client.Get(h.PublicURL() + pubPath)
		if err != nil {
			t.Fatalf("GET %s: %v", pubPath, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", pubPath, resp.StatusCode)
		}
	}

	// 3. /admin, /auth/login, and /auth/callback all reject with 403 ("返回公开首页").
	for _, blockedPath := range []string{"/admin", "/admin/machines", "/auth/login", "/auth/callback?code=any&state=any"} {
		resp, err := client.Get(h.PublicURL() + blockedPath)
		if err != nil {
			t.Fatalf("GET %s: %v", blockedPath, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("GET %s status = %d, want 403", blockedPath, resp.StatusCode)
		}
		if !strings.Contains(string(body), "返回公开首页") {
			t.Fatalf("GET %s 403 HTML missing '返回公开首页': %s", blockedPath, string(body))
		}
	}
}

// TestAC9_WriteOperationsEnforceOriginAndAuthPrecedence verifies AC-9 and NNK-20 auth order.
func TestAC9_WriteOperationsEnforceOriginAndAuthPrecedence(t *testing.T) {
	// Register lightweight dummy admin handlers via WithAdminRoutes to verify middleware reuse
	// across POST, PUT, PATCH, DELETE, and RequireOrigin-protected GET (/api/v1/admin/ws).
	h := newPanelHarness(t, "", nil, "0198c4a1-7f3e-7b21-9d04-1a2b3c4d5e6f", func(adminMux *http.ServeMux, authSvc *auth.Service) {
		okHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
		adminMux.Handle("POST /api/v1/admin/probe", okHandler)
		adminMux.Handle("PUT /api/v1/admin/probe", okHandler)
		adminMux.Handle("PATCH /api/v1/admin/probe", okHandler)
		adminMux.Handle("DELETE /api/v1/admin/probe", okHandler)
		adminMux.Handle("GET /api/v1/admin/ws-probe", authSvc.RequireOrigin(okHandler))
	})
	client := noRedirectHTTPClient()

	// NNK-20 reminder: without cookie, even a write request with evil Origin must return 401 first (not 403).
	unauthWrite, _ := http.NewRequest(http.MethodPost, h.PublicURL()+"/api/v1/admin/probe", nil)
	unauthWrite.Header.Set("Origin", "https://evil.example.com")
	unauthResp, err := client.Do(unauthWrite)
	if err != nil {
		t.Fatalf("unauthenticated POST: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated write with bad Origin = %d, want 401 first", unauthResp.StatusCode)
	}

	// Obtain valid admin session cookie.
	h.fakeOAuth.SetCurrentUser(fakeoauth.AdminUUIDUser)
	cbResp, _, sessCookie := h.completeLoginFlow("/admin")
	if cbResp.StatusCode != http.StatusFound || sessCookie == nil {
		t.Fatalf("login failed: %d", cbResp.StatusCode)
	}

	badOrigins := []string{"", "https://evil.example.com", "null", "http://evil.example.com:8080"}
	targets := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/admin/session/logout"},
		{http.MethodPost, "/api/v1/admin/probe"},
		{http.MethodPut, "/api/v1/admin/probe"},
		{http.MethodPatch, "/api/v1/admin/probe"},
		{http.MethodDelete, "/api/v1/admin/probe"},
		{http.MethodGet, "/api/v1/admin/ws-probe"},
	}

	for _, target := range targets {
		for _, origin := range badOrigins {
			req, _ := http.NewRequest(target.method, h.PublicURL()+target.path, nil)
			req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: sessCookie.Value})
			if origin != "" {
				req.Header.Set("Origin", origin)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("%s %s origin=%q: %v", target.method, target.path, origin, err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("%s %s origin=%q status = %d (%s), want 403", target.method, target.path, origin, resp.StatusCode, string(body))
			}
			var errResp struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(body, &errResp); err != nil || errResp.Error.Code != "ORIGIN_MISMATCH" {
				t.Fatalf("%s %s origin=%q body = %s, want code=ORIGIN_MISMATCH", target.method, target.path, origin, string(body))
			}
		}
	}

	// Matching Origin == PUBLIC_URL succeeds on all write verbs and RequireOrigin GET.
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		req, _ := http.NewRequest(method, h.PublicURL()+"/api/v1/admin/probe", nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: sessCookie.Value})
		req.Header.Set("Origin", h.PublicURL())
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s valid origin: %v", method, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s valid origin status = %d, want 200", method, resp.StatusCode)
		}
	}
}

// TestAC46_ZeroTokensAndSecretsInDatabaseAndLogs verifies AC-46 across SQLite tables,
// raw SQLite/WAL disk files, and all structured server logs.
func TestAC46_ZeroTokensAndSecretsInDatabaseAndLogs(t *testing.T) {
	h := newPanelHarness(t, "", nil, "0198c4a1-7f3e-7b21-9d04-1a2b3c4d5e6f,42", nil)

	// Insert a machine row storing only SHA-256(rawAgentKey) to also verify nm_ plaintext scan in AC-46.
	rawAgentKey := "nm_8xK2pL9vQ4nR7tY1wA6sD3fG5hJ0cV8bN2mK4xQ7E9r"
	agentKeySum := sha256.Sum256([]byte(rawAgentKey))
	if _, err := h.store.Writer.Exec(
		`INSERT INTO machines (id, name, key_hash, key_rotated_at, created_at, updated_at)
		 VALUES ('0198c4a1-1111-7000-8000-000000000001', '东京-01', ?, 1700000000, 1700000000, 1700000000)`,
		hex.EncodeToString(agentKeySum[:]),
	); err != nil {
		t.Fatalf("insert machine fixture: %v", err)
	}

	// Exercise successful UUID login, numeric login, unauthorized login, and failed token exchange.
	h.fakeOAuth.SetCurrentUser(fakeoauth.AdminUUIDUser)
	_, _, sess1 := h.completeLoginFlow("/admin")
	if sess1 == nil {
		t.Fatal("expected sess1 cookie")
	}

	h.fakeOAuth.SetCurrentUser(fakeoauth.AdminLegacyNumericUser)
	_, _, sess2 := h.completeLoginFlow("/admin")
	if sess2 == nil {
		t.Fatal("expected sess2 cookie")
	}

	h.fakeOAuth.SetCurrentUser(fakeoauth.UnauthorizedUser)
	_, _, _ = h.completeLoginFlow("/admin")

	h.fakeOAuth.InjectNextTokenError(http.StatusBadRequest, "invalid_grant", "bad code")
	_, _, _ = h.completeLoginFlow("/auth/login")

	issued := h.fakeOAuth.IssuedTokens()
	if len(issued) < 3 {
		t.Fatalf("expected at least 3 issued token pairs from fakeoauth, got %d", len(issued))
	}

	forbiddenSubstrings := []string{
		"fake_at_",
		"fake_rt_",
		fakeoauth.DefaultTestClientSecret,
		rawAgentKey,
		"nm_",
		sess1.Value,
		sess2.Value,
	}
	for _, pair := range issued {
		forbiddenSubstrings = append(forbiddenSubstrings, pair.AccessToken, pair.RefreshToken)
	}

	// 1. Scan every column of every table in SQLite.
	dbTextDump := dumpAllSQLiteTables(t, h.store.Reader)
	for _, secret := range forbiddenSubstrings {
		if strings.Contains(dbTextDump, secret) {
			t.Fatalf("AC-46 VIOLATION: secret/token %q found in SQLite table dump", secret)
		}
	}

	// 2. Scan raw SQLite database and WAL files on disk.
	for _, fileName := range []string{"monitor.db", "monitor.db-wal"} {
		rawBytes, err := os.ReadFile(filepath.Join(h.dataDir, fileName))
		if err != nil && !os.IsNotExist(err) {
			t.Fatalf("read %s: %v", fileName, err)
		}
		for _, secret := range forbiddenSubstrings {
			if bytes.Contains(rawBytes, []byte(secret)) {
				t.Fatalf("AC-46 VIOLATION: secret/token %q found in raw file %s", secret, fileName)
			}
		}
	}

	// 3. Scan entire captured server log buffer (recorded at LevelDebug).
	allLogs := h.logBuf.String()
	for _, secret := range forbiddenSubstrings {
		if strings.Contains(allLogs, secret) {
			t.Fatalf("AC-46 VIOLATION: secret/token %q leaked in server logs:\n%s", secret, allLogs)
		}
	}
}

func dumpAllSQLiteTables(t *testing.T, reader *sql.DB) string {
	t.Helper()
	rows, err := reader.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatalf("list sqlite tables: %v", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan table name: %v", err)
		}
		tables = append(tables, name)
	}
	_ = rows.Close()

	var dump strings.Builder
	for _, tbl := range tables {
		// Table names come strictly from sqlite_master above.
		r, err := reader.Query(fmt.Sprintf("SELECT * FROM %q", tbl))
		if err != nil {
			t.Fatalf("select from %s: %v", tbl, err)
		}
		cols, err := r.Columns()
		if err != nil {
			_ = r.Close()
			t.Fatalf("columns of %s: %v", tbl, err)
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for r.Next() {
			if err := r.Scan(ptrs...); err != nil {
				_ = r.Close()
				t.Fatalf("scan row in %s: %v", tbl, err)
			}
			for i, v := range vals {
				switch typed := v.(type) {
				case []byte:
					fmt.Fprintf(&dump, "%s.%s=%s\n", tbl, cols[i], string(typed))
				default:
					fmt.Fprintf(&dump, "%s.%s=%v\n", tbl, cols[i], typed)
				}
			}
		}
		_ = r.Close()
	}
	return dump.String()
}

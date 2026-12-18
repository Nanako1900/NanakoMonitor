package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Nanako1900/NanakoMonitor/internal/db"
)

func TestParseCanonicalOriginAndMatchesOrigin(t *testing.T) {
	tests := []struct {
		name      string
		raw       string
		allowPath bool
		want      string
		wantErr   bool
	}{
		{name: "https standard", raw: "https://monitor.example.com", want: "https://monitor.example.com"},
		{name: "https default port 443 stripped", raw: "https://Monitor.Example.COM:443", want: "https://monitor.example.com"},
		{name: "http default port 80 stripped", raw: "http://LOCALHOST:80", want: "http://localhost"},
		{name: "http custom port preserved", raw: "http://127.0.0.1:8080", want: "http://127.0.0.1:8080"},
		{name: "ipv6 with port", raw: "http://[::1]:8080", want: "http://[::1]:8080"},
		{name: "trailing slash rejected in Origin header", raw: "https://monitor.example.com/", allowPath: false, wantErr: true},
		{name: "path allowed when parsing PUBLIC_URL", raw: "https://monitor.example.com/panel", allowPath: true, want: "https://monitor.example.com"},
		{name: "null origin rejected", raw: "null", wantErr: true},
		{name: "empty origin rejected", raw: "", wantErr: true},
		{name: "userinfo rejected", raw: "https://admin@monitor.example.com", wantErr: true},
		{name: "query rejected", raw: "https://monitor.example.com?x=1", allowPath: true, wantErr: true},
		{name: "fragment rejected", raw: "https://monitor.example.com#frag", allowPath: true, wantErr: true},
		{name: "non-http scheme rejected", raw: "javascript://monitor.example.com", wantErr: true},
		{name: "leading zero port rejected", raw: "https://monitor.example.com:0443", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseCanonicalOrigin(tc.raw, tc.allowPath)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseCanonicalOrigin(%q) = %q, expected error", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseCanonicalOrigin(%q) unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ParseCanonicalOrigin(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}

	// Multiple Origin headers must be rejected to prevent header smuggling.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/session/logout", nil)
	req.Header.Add("Origin", "https://monitor.example.com")
	req.Header.Add("Origin", "https://evil.example.com")
	if MatchesOrigin(req, "https://monitor.example.com") {
		t.Fatal("expected MatchesOrigin to reject request with multiple Origin headers")
	}
}

func TestSanitizeReturnTo(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{in: "", want: "/admin"},
		{in: "/admin", want: "/admin"},
		{in: "/admin/", want: "/admin"},
		{in: "/admin/machines", want: "/admin/machines"},
		{in: "/admin/machines/m-1?range=24h", want: "/admin/machines/m-1?range=24h"},
		{in: "/admin/targets", want: "/admin/targets"},
		{in: "//evil.example.com/admin", want: "/admin"},
		{in: "https://evil.example.com/admin", want: "/admin"},
		{in: `/admin\..\..\evil`, want: "/admin"},
		{in: "/admin/../../etc/passwd", want: "/admin"},
		{in: "/admin/../public", want: "/admin"},
		{in: "/adminfoo", want: "/admin"},
		{in: "/machines/1", want: "/admin"},
		{in: "/admin/machines\r\nSet-Cookie: evil=1", want: "/admin"},
		{in: "/admin/%0d%0aX", want: "/admin/%0d%0aX"},
		{in: "/admin/%5Cevil.com", want: "/admin/%5Cevil.com"},
		{in: "/admin/%2e%2e/public", want: "/admin"},
	}
	for _, tc := range cases {
		got := SanitizeReturnTo(tc.in)
		if got != tc.want {
			t.Errorf("SanitizeReturnTo(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if strings.ContainsAny(got, "\r\n\\") {
			t.Errorf("SanitizeReturnTo(%q) = %q contains raw CR/LF or backslash", tc.in, got)
		}
	}
}

func TestRequireAdmin_WebSocketUpgradeEnforcesOriginByDefault(t *testing.T) {
	store, err := db.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	svc, err := NewService(Config{
		PublicURL:    "https://monitor.example.com",
		OAuthBaseURL: "https://api.nanako.org",
		ClientID:     "client_id",
		ClientSecret: "client_secret",
		AdminSubs:    []string{"admin-sub-1"},
		PanelVersion: "v0.1.0",
	}, store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	rawToken := "s_test_ws_origin_default_deny_token_000000000"
	sum := sha256.Sum256([]byte(rawToken))
	tokenHash := hex.EncodeToString(sum[:])
	nowUnix := time.Now().UTC().Unix()
	if _, err := store.Writer.Exec(
		`INSERT INTO sessions (token_hash, sub, name, picture, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?)`,
		tokenHash, "admin-sub-1", "nanako", "", nowUnix, nowUnix+SessionTTLSeconds,
	); err != nil {
		t.Fatalf("insert session: %v", err)
	}

	// Wrap a handler ONLY with RequireAdmin (deliberately omitting RequireOrigin).
	reached := false
	protected := svc.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	}))

	// 1. Valid cookie + Upgrade: websocket + cross-origin Origin -> 403 ORIGIN_MISMATCH.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/custom-stream", nil)
	req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: rawToken})
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Origin", "https://evil.example.com")
	rec := httptest.NewRecorder()
	protected.ServeHTTP(rec, req)

	if reached {
		t.Fatal("handler must not be reached when WebSocket handshake carries foreign Origin")
	}
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d (%s), want 403", rec.Code, rec.Body.String())
	}
	var errResp errorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil || errResp.Error.Code != "ORIGIN_MISMATCH" {
		t.Fatalf("body = %s, want ORIGIN_MISMATCH", rec.Body.String())
	}

	// 2. Valid cookie + /api/v1/admin/ws path (even without Upgrade header) + cross-origin Origin -> 403 ORIGIN_MISMATCH.
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/admin/ws", nil)
	req2.AddCookie(&http.Cookie{Name: SessionCookieName, Value: rawToken})
	req2.Header.Set("Origin", "https://evil.example.com")
	rec2 := httptest.NewRecorder()
	protected.ServeHTTP(rec2, req2)
	if reached || rec2.Code != http.StatusForbidden {
		t.Fatalf("/api/v1/admin/ws foreign Origin status = %d, reached = %v, want 403", rec2.Code, reached)
	}

	// 3. Valid cookie + Upgrade: websocket + matching Origin -> allowed through RequireAdmin.
	req3 := httptest.NewRequest(http.MethodGet, "/api/v1/admin/ws", nil)
	req3.AddCookie(&http.Cookie{Name: SessionCookieName, Value: rawToken})
	req3.Header.Set("Connection", "Upgrade")
	req3.Header.Set("Upgrade", "websocket")
	req3.Header.Set("Origin", "https://monitor.example.com")
	rec3 := httptest.NewRecorder()
	protected.ServeHTTP(rec3, req3)
	if !reached || rec3.Code != http.StatusOK {
		t.Fatalf("same-origin WebSocket handshake status = %d, reached = %v, want 200", rec3.Code, reached)
	}
}

func TestAuthConfigLogValueRedactsSecret(t *testing.T) {
	secret := "test_secret_should_never_appear_in_logs="
	cfg := Config{
		PublicURL:    "https://monitor.example.com",
		OAuthBaseURL: "https://api.nanako.org",
		ClientID:     "client_id",
		ClientSecret: secret,
		AdminSubs:    []string{"42"},
		PanelVersion: "v0.1.0",
	}
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	logger.Info("auth config", slog.Any("auth", cfg))
	if strings.Contains(buf.String(), secret) {
		t.Fatalf("ClientSecret leaked in log output: %s", buf.String())
	}
}

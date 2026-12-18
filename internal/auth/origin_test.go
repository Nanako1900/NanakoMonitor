package auth

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
	}
	for _, tc := range cases {
		if got := SanitizeReturnTo(tc.in); got != tc.want {
			t.Errorf("SanitizeReturnTo(%q) = %q, want %q", tc.in, got, tc.want)
		}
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

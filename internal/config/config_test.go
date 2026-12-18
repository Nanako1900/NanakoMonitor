package config

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func mapEnv(m map[string]string) LookupEnv {
	return func(key string) (string, bool) {
		v, ok := m[key]
		return v, ok
	}
}

func TestLoadDefaultsAndEmptyAdminSubs(t *testing.T) {
	cfg, err := Load(mapEnv(map[string]string{
		"PUBLIC_URL": "https://monitor.example.com/",
	}))
	if err != nil {
		t.Fatalf("Load returned unexpected error: %v", err)
	}
	if cfg.PublicURL != "https://monitor.example.com" {
		t.Fatalf("PublicURL = %q, want https://monitor.example.com", cfg.PublicURL)
	}
	if cfg.Port != 8080 {
		t.Fatalf("Port = %d, want 8080", cfg.Port)
	}
	if cfg.DataDir != "/data" {
		t.Fatalf("DataDir = %q, want /data", cfg.DataDir)
	}
	if cfg.NanakoOAuthBaseURL != OfficialNanakoAPIBaseURL {
		t.Fatalf("NanakoOAuthBaseURL = %q, want %q", cfg.NanakoOAuthBaseURL, OfficialNanakoAPIBaseURL)
	}
	if len(cfg.AdminSubs) != 0 {
		t.Fatalf("AdminSubs = %v, want empty", cfg.AdminSubs)
	}
	if len(cfg.TrustedProxies) != 5 {
		t.Fatalf("TrustedProxies count = %d, want 5", len(cfg.TrustedProxies))
	}
}

func TestLoadAdminSubsAndSecretRedaction(t *testing.T) {
	secret := "super_secret_value_ending_with_eq="
	cfg, err := Load(mapEnv(map[string]string{
		"PUBLIC_URL":           "https://monitor.example.com",
		"NANAKO_CLIENT_ID":     "client_123",
		"NANAKO_CLIENT_SECRET": secret,
		"ADMIN_SUBS":           " 0198c4a1-7f3e-7b21-9d04-1a2b3c4d5e6f , 42 , 42 , ",
		"TRUSTED_PROXIES":      "none",
	}))
	if err != nil {
		t.Fatalf("Load returned unexpected error: %v", err)
	}
	if len(cfg.AdminSubs) != 2 || cfg.AdminSubs[0] != "0198c4a1-7f3e-7b21-9d04-1a2b3c4d5e6f" || cfg.AdminSubs[1] != "42" {
		t.Fatalf("AdminSubs = %v, want [UUID, 42]", cfg.AdminSubs)
	}
	if cfg.NanakoClientSecret != secret {
		t.Fatalf("NanakoClientSecret mutated: got %q", cfg.NanakoClientSecret)
	}
	if len(cfg.TrustedProxies) != 0 {
		t.Fatalf("TrustedProxies = %v, want empty when 'none'", cfg.TrustedProxies)
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	logger.Info("loaded config", slog.Any("config", cfg))
	if strings.Contains(buf.String(), secret) {
		t.Fatalf("secret leaked into slog output: %s", buf.String())
	}
}

func TestLoadOAuthBaseURLGuard(t *testing.T) {
	tests := []struct {
		name      string
		baseURL   string
		testMode  string
		wantError bool
	}{
		{name: "official api", baseURL: "https://api.nanako.org", wantError: false},
		{name: "official api trailing slash", baseURL: "https://api.nanako.org/", wantError: false},
		{name: "official www", baseURL: "https://www.nanako.org/", wantError: false},
		{name: "double trailing slash rejected", baseURL: "https://api.nanako.org//", wantError: true},
		{name: "prefix spoof rejected", baseURL: "https://api.nanako.org.evil.com", wantError: true},
		{name: "uppercase scheme rejected", baseURL: "HTTPS://api.nanako.org", wantError: true},
		{name: "local fake oauth rejected without test mode", baseURL: "http://127.0.0.1:18080", wantError: true},
		{name: "local fake oauth allowed with test mode", baseURL: "http://127.0.0.1:18080/", testMode: "true", wantError: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{
				"PUBLIC_URL":            "http://localhost:8080",
				"NANAKO_OAUTH_BASE_URL": tc.baseURL,
			}
			if tc.testMode != "" {
				env["NANAKO_TEST_MODE"] = tc.testMode
			}
			_, err := Load(mapEnv(env))
			if tc.wantError && err == nil {
				t.Fatalf("expected error for baseURL=%q testMode=%q, got nil", tc.baseURL, tc.testMode)
			}
			if !tc.wantError && err != nil {
				t.Fatalf("unexpected error for baseURL=%q testMode=%q: %v", tc.baseURL, tc.testMode, err)
			}
		})
	}
}

func TestLoadValidationErrors(t *testing.T) {
	cases := []map[string]string{
		{}, // missing PUBLIC_URL
		{"PUBLIC_URL": "ftp://monitor.example.com"},
		{"PUBLIC_URL": "https://monitor.example.com", "ADMIN_SUBS": "42"}, // missing client_id/secret
		{"PUBLIC_URL": "https://monitor.example.com", "PORT": "70000"},
		{"PUBLIC_URL": "https://monitor.example.com", "TRUSTED_PROXIES": "not-a-cidr"},
		{"PUBLIC_URL": "https://monitor.example.com", "NANAKO_TEST_MODE": "yes"},
	}
	for i, env := range cases {
		if _, err := Load(mapEnv(env)); err == nil {
			t.Fatalf("case %d: expected validation error, got nil", i)
		}
	}
}

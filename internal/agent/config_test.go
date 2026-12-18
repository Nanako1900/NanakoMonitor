package agent

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadConfigEnforcesWSSByDefault(t *testing.T) {
	t.Parallel()

	env := map[string]string{
		"NANAKO_SERVER_URL": "https://monitor.example.com/",
		"NANAKO_AGENT_KEY":  "nm_SecretTestKey1234567890abcdefghijklmnop",
	}
	lookup := func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}

	cfg, err := LoadConfig(LoadOptions{
		LookupEnv:          lookup,
		SkipDefaultEnvFile: true,
	})
	if err != nil {
		t.Fatalf("LoadConfig https: %v", err)
	}
	if cfg.ServerURL != "https://monitor.example.com" {
		t.Fatalf("ServerURL = %q, want https://monitor.example.com", cfg.ServerURL)
	}
	if cfg.WebSocketURL != "wss://monitor.example.com/api/v1/agent/ws" {
		t.Fatalf("WebSocketURL = %q, want wss://monitor.example.com/api/v1/agent/ws", cfg.WebSocketURL)
	}
	if cfg.InsecureHTTP {
		t.Fatal("expected InsecureHTTP=false")
	}

	// Plain http:// and ws:// MUST be rejected unless --insecure-http / NANAKO_INSECURE_HTTP=true (AC-45).
	for _, rawURL := range []string{"http://monitor.example.com", "ws://monitor.example.com/api/v1/agent/ws"} {
		_, err := LoadConfig(LoadOptions{
			LookupEnv: func(k string) (string, bool) {
				if k == "NANAKO_SERVER_URL" {
					return rawURL, true
				}
				return lookup(k)
			},
			SkipDefaultEnvFile: true,
		})
		if err == nil {
			t.Fatalf("expected error for insecure URL %q without --insecure-http", rawURL)
		}
	}

	// Explicit --insecure-http flag allows ws:// for local/CI tests.
	insecureCfg, err := LoadConfig(LoadOptions{
		LookupEnv: func(k string) (string, bool) {
			if k == "NANAKO_SERVER_URL" {
				return "http://127.0.0.1:18080", true
			}
			return lookup(k)
		},
		InsecureHTTPFlag:   true,
		SkipDefaultEnvFile: true,
	})
	if err != nil {
		t.Fatalf("LoadConfig with InsecureHTTPFlag: %v", err)
	}
	if insecureCfg.WebSocketURL != "ws://127.0.0.1:18080/api/v1/agent/ws" || !insecureCfg.InsecureHTTP {
		t.Fatalf("unexpected insecureCfg: %+v", insecureCfg)
	}
}

func TestLoadConfigFromEnvFileAndSecretRedaction(t *testing.T) {
	t.Parallel()

	secretKey := "nm_SuperSecretAgentKeyNeverLogMe987654321"
	dir := t.TempDir()
	envPath := filepath.Join(dir, "agent.env")
	content := strings.Join([]string{
		"# NanakoMonitor agent configuration",
		"NANAKO_SERVER_URL=https://panel.nanako.example/subpath/",
		"NANAKO_AGENT_KEY=" + secretKey,
		"NANAKO_INSECURE_HTTP=false",
	}, "\n")
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	cfg, err := LoadConfig(LoadOptions{
		LookupEnv:   func(string) (string, bool) { return "", false },
		EnvFilePath: envPath,
	})
	if err != nil {
		t.Fatalf("LoadConfig from env file: %v", err)
	}
	if cfg.WebSocketURL != "wss://panel.nanako.example/subpath/api/v1/agent/ws" {
		t.Fatalf("unexpected WebSocketURL: %q", cfg.WebSocketURL)
	}
	if cfg.AgentKey != secretKey {
		t.Fatal("AgentKey mismatch")
	}

	// Verify structured logging redacts AgentKey (AC-46).
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	logger.Info("config loaded", slog.Any("config", cfg))
	if strings.Contains(logBuf.String(), secretKey) {
		t.Fatalf("AgentKey leaked into structured log output: %s", logBuf.String())
	}

	// Verify invalid key containing control characters fails without echoing the key in the error.
	badKey := "nm_SecretWithNewline\ninjected"
	_, err = LoadConfig(LoadOptions{
		LookupEnv: func(k string) (string, bool) {
			switch k {
			case "NANAKO_SERVER_URL":
				return "https://monitor.example.com", true
			case "NANAKO_AGENT_KEY":
				return badKey, true
			default:
				return "", false
			}
		},
		SkipDefaultEnvFile: true,
	})
	if err == nil {
		t.Fatal("expected error for key with control characters")
	}
	if strings.Contains(err.Error(), "nm_SecretWithNewline") {
		t.Fatalf("invalid key value leaked in error: %v", err)
	}
}

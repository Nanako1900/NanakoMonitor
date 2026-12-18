package agent

import (
	"bufio"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strings"

	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

// DefaultEnvFilePath is the standard systemd EnvironmentFile path defined in docs/contracts/agent-install.md §3.
const DefaultEnvFilePath = "/etc/nanako-monitor/agent.env"

// LookupEnv abstracts os.LookupEnv for deterministic testing.
type LookupEnv func(key string) (string, bool)

// Config holds validated runtime configuration for nanako-agent.
type Config struct {
	ServerURL    string
	WebSocketURL string
	AgentKey     string
	InsecureHTTP bool
}

// LogValue ensures AgentKey is never written to structured logs (AC-46).
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("server_url", c.ServerURL),
		slog.String("websocket_url", c.WebSocketURL),
		slog.Bool("insecure_http", c.InsecureHTTP),
		slog.Bool("has_agent_key", c.AgentKey != ""),
	)
}

// LoadOptions configures how LoadConfig resolves environment variables, optional env file, and CLI flags.
type LoadOptions struct {
	LookupEnv          LookupEnv
	EnvFilePath        string
	ServerURLOverride  string
	InsecureHTTPFlag   bool
	SkipDefaultEnvFile bool
}

// LoadConfig loads and validates agent configuration from optional env file, environment variables,
// and CLI overrides (docs/contracts/agent-install.md §3.2, docs/contracts/agent-ws-protocol.md §1.1).
func LoadConfig(opts LoadOptions) (Config, error) {
	lookup := opts.LookupEnv
	if lookup == nil {
		lookup = os.LookupEnv
	}

	fileVars := make(map[string]string)
	if strings.TrimSpace(opts.EnvFilePath) != "" {
		parsed, err := parseEnvFile(opts.EnvFilePath)
		if err != nil {
			return Config{}, fmt.Errorf("read env file %q: %w", opts.EnvFilePath, err)
		}
		fileVars = parsed
	} else if !opts.SkipDefaultEnvFile {
		_, hasServer := lookup("NANAKO_SERVER_URL")
		_, hasKey := lookup("NANAKO_AGENT_KEY")
		if !hasServer && !hasKey {
			if parsed, err := parseEnvFile(DefaultEnvFilePath); err == nil {
				fileVars = parsed
			} else if !errors.Is(err, os.ErrNotExist) {
				return Config{}, fmt.Errorf("read default env file %q: %w", DefaultEnvFilePath, err)
			}
		}
	}

	getVar := func(key string) string {
		if v, ok := lookup(key); ok && v != "" {
			return v
		}
		return fileVars[key]
	}

	insecure := opts.InsecureHTTPFlag
	if !insecure {
		rawInsecure := strings.TrimSpace(getVar("NANAKO_INSECURE_HTTP"))
		switch strings.ToLower(rawInsecure) {
		case "", "false", "0":
			insecure = false
		case "true", "1":
			insecure = true
		default:
			return Config{}, fmt.Errorf("NANAKO_INSECURE_HTTP must be 'true' or 'false', got %q", rawInsecure)
		}
	}

	rawServer := strings.TrimSpace(opts.ServerURLOverride)
	if rawServer == "" {
		rawServer = strings.TrimSpace(getVar("NANAKO_SERVER_URL"))
	}
	if rawServer == "" {
		return Config{}, errors.New("NANAKO_SERVER_URL is required")
	}

	serverURL, wsURL, err := resolveWebSocketURL(rawServer, insecure)
	if err != nil {
		return Config{}, err
	}

	rawKey := strings.TrimSpace(getVar("NANAKO_AGENT_KEY"))
	if rawKey == "" {
		return Config{}, errors.New("NANAKO_AGENT_KEY is required")
	}
	if hasControlOrSpace(rawKey) {
		// Never include rawKey in error messages (AC-46).
		return Config{}, errors.New("NANAKO_AGENT_KEY contains invalid whitespace or control characters")
	}

	return Config{
		ServerURL:    serverURL,
		WebSocketURL: wsURL,
		AgentKey:     rawKey,
		InsecureHTTP: insecure,
	}, nil
}

func resolveWebSocketURL(raw string, insecureHTTP bool) (string, string, error) {
	trimmed := strings.TrimSpace(raw)
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", "", fmt.Errorf("NANAKO_SERVER_URL is not a valid URL: %w", err)
	}
	if u.Host == "" {
		return "", "", errors.New("NANAKO_SERVER_URL must include scheme and host")
	}
	if u.User != nil {
		return "", "", errors.New("NANAKO_SERVER_URL must not contain user credentials")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", "", errors.New("NANAKO_SERVER_URL must not contain query string or fragment")
	}

	var wsScheme string
	var baseScheme string
	switch strings.ToLower(u.Scheme) {
	case "https":
		baseScheme = "https"
		wsScheme = "wss"
	case "wss":
		baseScheme = "https"
		wsScheme = "wss"
	case "http", "ws":
		if !insecureHTTP {
			return "", "", errors.New("refusing insecure http:// or ws:// server URL without --insecure-http (AC-45)")
		}
		baseScheme = "http"
		wsScheme = "ws"
	default:
		return "", "", fmt.Errorf("NANAKO_SERVER_URL scheme must be https:// or wss://, got %q", u.Scheme)
	}

	cleanPath := strings.TrimRight(u.Path, "/")
	basePath := strings.TrimSuffix(cleanPath, protocol.AgentWSPath)

	baseURL := (&url.URL{
		Scheme: baseScheme,
		Host:   u.Host,
		Path:   basePath,
	}).String()

	wsPath := cleanPath
	if !strings.HasSuffix(wsPath, protocol.AgentWSPath) {
		wsPath = basePath + protocol.AgentWSPath
	}

	wsURL := (&url.URL{
		Scheme: wsScheme,
		Host:   u.Host,
		Path:   wsPath,
	}).String()

	return baseURL, wsURL, nil
}

func parseEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	vars := make(map[string]string)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if key != "" {
			vars[key] = val
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return vars, nil
}

func hasControlOrSpace(s string) bool {
	for _, r := range s {
		if r <= 0x20 || r == 0x7F {
			return true
		}
	}
	return false
}

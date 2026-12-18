package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/Nanako1900/NanakoMonitor/internal/version"
)

const (
	DefaultPort              = 8080
	DefaultDataDir           = "/data"
	DefaultTrustedProxies    = "127.0.0.0/8,::1,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16"
	OfficialNanakoAPIBaseURL = "https://api.nanako.org"
	OfficialNanakoWWWBaseURL = "https://www.nanako.org"
)

// LookupEnv abstracts os.LookupEnv for deterministic testing.
type LookupEnv func(key string) (string, bool)

// Config holds container runtime configuration defined in docs/contracts/agent-install.md §5.2.
type Config struct {
	PublicURL           string
	NanakoClientID      string
	NanakoClientSecret  string
	AdminSubs           []string
	Port                int
	DataDir             string
	AgentReleaseVersion string
	TrustedProxies      []netip.Prefix
	NanakoOAuthBaseURL  string
	TestMode            bool
}

// LogValue ensures NanakoClientSecret is never emitted to structured logs (AC-46).
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("public_url", c.PublicURL),
		slog.Int("admin_subs_count", len(c.AdminSubs)),
		slog.Int("port", c.Port),
		slog.String("data_dir", c.DataDir),
		slog.String("agent_release_version", c.AgentReleaseVersion),
		slog.String("nanako_oauth_base_url", c.NanakoOAuthBaseURL),
		slog.Bool("test_mode", c.TestMode),
	)
}

// Load parses and validates environment variables according to agent-install.md §5.2.
func Load(lookup LookupEnv) (Config, error) {
	var cfg Config

	rawPublicURL := strings.TrimSpace(getEnv(lookup, "PUBLIC_URL", ""))
	if rawPublicURL == "" {
		return Config{}, errors.New("PUBLIC_URL is required")
	}
	normalizedPublicURL, err := validateHTTPBaseURL(strings.TrimSuffix(rawPublicURL, "/"), "PUBLIC_URL")
	if err != nil {
		return Config{}, err
	}
	cfg.PublicURL = normalizedPublicURL

	cfg.AdminSubs = parseAdminSubs(getEnv(lookup, "ADMIN_SUBS", ""))
	cfg.NanakoClientID = strings.TrimSpace(getEnv(lookup, "NANAKO_CLIENT_ID", ""))
	// Do not trim secret characters (e.g. trailing '='), only check presence.
	cfg.NanakoClientSecret, _ = lookup("NANAKO_CLIENT_SECRET")

	if len(cfg.AdminSubs) > 0 {
		if cfg.NanakoClientID == "" {
			return Config{}, errors.New("NANAKO_CLIENT_ID is required when ADMIN_SUBS is non-empty")
		}
		if cfg.NanakoClientSecret == "" {
			return Config{}, errors.New("NANAKO_CLIENT_SECRET is required when ADMIN_SUBS is non-empty")
		}
	}

	rawPort := strings.TrimSpace(getEnv(lookup, "PORT", strconv.Itoa(DefaultPort)))
	port, err := strconv.Atoi(rawPort)
	if err != nil || port < 1 || port > 65535 {
		return Config{}, fmt.Errorf("PORT must be an integer between 1 and 65535, got %q", rawPort)
	}
	cfg.Port = port

	cfg.DataDir = strings.TrimSpace(getEnv(lookup, "DATA_DIR", DefaultDataDir))
	if cfg.DataDir == "" {
		return Config{}, errors.New("DATA_DIR must not be empty")
	}

	cfg.AgentReleaseVersion = strings.TrimSpace(getEnv(lookup, "AGENT_RELEASE_VERSION", version.Version))
	if cfg.AgentReleaseVersion == "" {
		cfg.AgentReleaseVersion = version.Version
	}

	rawProxies := strings.TrimSpace(getEnv(lookup, "TRUSTED_PROXIES", DefaultTrustedProxies))
	proxies, err := parseTrustedProxies(rawProxies)
	if err != nil {
		return Config{}, err
	}
	cfg.TrustedProxies = proxies

	rawTestMode := strings.TrimSpace(getEnv(lookup, "NANAKO_TEST_MODE", "false"))
	switch rawTestMode {
	case "", "false":
		cfg.TestMode = false
	case "true":
		cfg.TestMode = true
	default:
		return Config{}, fmt.Errorf("NANAKO_TEST_MODE must be 'true' or 'false', got %q", rawTestMode)
	}

	rawOAuthBase := getEnv(lookup, "NANAKO_OAUTH_BASE_URL", OfficialNanakoAPIBaseURL)
	// Per contract: trim at most a single trailing '/' and perform exact full-string comparison.
	normalizedOAuthBase := strings.TrimSuffix(rawOAuthBase, "/")
	isOfficial := normalizedOAuthBase == OfficialNanakoAPIBaseURL || normalizedOAuthBase == OfficialNanakoWWWBaseURL
	if !isOfficial {
		if !cfg.TestMode {
			return Config{}, fmt.Errorf(
				"NANAKO_OAUTH_BASE_URL %q is not an official Nanako OAuth endpoint; refusing to start without NANAKO_TEST_MODE=true",
				rawOAuthBase,
			)
		}
		if _, err := validateHTTPBaseURL(normalizedOAuthBase, "NANAKO_OAUTH_BASE_URL"); err != nil {
			return Config{}, err
		}
	}
	cfg.NanakoOAuthBaseURL = normalizedOAuthBase

	return cfg, nil
}

func getEnv(lookup LookupEnv, key, fallback string) string {
	val, ok := lookup(key)
	if !ok || val == "" {
		return fallback
	}
	return val
}

func validateHTTPBaseURL(raw, field string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("%s is not a valid URL: %w", field, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("%s must include http:// or https:// scheme and host", field)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%s must not include query string or fragment", field)
	}
	return raw, nil
}

func parseAdminSubs(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	seen := make(map[string]struct{}, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		sub := strings.TrimSpace(p)
		if sub == "" {
			continue
		}
		if _, exists := seen[sub]; exists {
			continue
		}
		seen[sub] = struct{}{}
		out = append(out, sub)
	}
	return out
}

func parseTrustedProxies(raw string) ([]netip.Prefix, error) {
	if raw == "" || strings.EqualFold(raw, "none") {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	out := make([]netip.Prefix, 0, len(parts))
	for _, p := range parts {
		token := strings.TrimSpace(p)
		if token == "" {
			continue
		}
		if strings.Contains(token, "/") {
			prefix, err := netip.ParsePrefix(token)
			if err != nil {
				return nil, fmt.Errorf("invalid CIDR %q in TRUSTED_PROXIES: %w", token, err)
			}
			out = append(out, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(token)
		if err != nil {
			return nil, fmt.Errorf("invalid IP %q in TRUSTED_PROXIES: %w", token, err)
		}
		out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return out, nil
}

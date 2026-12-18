package auth

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// ParseCanonicalOrigin parses and normalizes an HTTP(S) URL or Origin header value
// into canonical "scheme://host[:port]" form (lowercase scheme and host, default
// ports 80/443 omitted). When allowPath is false (for HTTP Origin request headers),
// any path, trailing slash, query, fragment, or userinfo is rejected.
func ParseCanonicalOrigin(raw string, allowPath bool) (string, error) {
	if raw == "" || raw == "null" {
		return "", errors.New("origin is empty or null")
	}
	if strings.ContainsAny(raw, " \t\r\n") {
		return "", errors.New("origin contains whitespace")
	}

	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parse origin: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("unsupported origin scheme %q", u.Scheme)
	}
	if u.User != nil {
		return "", errors.New("origin must not contain userinfo")
	}
	if u.Host == "" || u.Opaque != "" {
		return "", errors.New("origin host is empty")
	}
	if u.RawQuery != "" || u.Fragment != "" || strings.Contains(raw, "?") || strings.Contains(raw, "#") {
		return "", errors.New("origin must not contain query or fragment")
	}
	if !allowPath {
		if u.Path != "" || u.RawPath != "" {
			return "", errors.New("origin header must not contain path")
		}
	}

	// Reject malformed trailing colon like "https://example.com:".
	if strings.HasSuffix(u.Host, ":") && !strings.HasSuffix(u.Host, "]") {
		return "", errors.New("origin has empty port after colon")
	}

	hostname := strings.ToLower(u.Hostname())
	if hostname == "" {
		return "", errors.New("origin hostname is empty")
	}

	port := u.Port()
	if port != "" {
		n, convErr := strconv.Atoi(port)
		if convErr != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("invalid origin port %q", port)
		}
		// Reject leading zeros or non-canonical numeric forms such as ":0443" or ":+80".
		if strconv.Itoa(n) != port {
			return "", fmt.Errorf("non-canonical origin port %q", port)
		}
		if (scheme == "http" && n == 80) || (scheme == "https" && n == 443) {
			port = ""
		}
	}

	hostPart := hostname
	if strings.Contains(hostname, ":") {
		hostPart = "[" + hostname + "]"
	}
	if port != "" {
		return scheme + "://" + hostPart + ":" + port, nil
	}
	return scheme + "://" + hostPart, nil
}

// MatchesOrigin reports whether r carries exactly one Origin header whose canonical
// origin equals expectedCanonicalOrigin.
func MatchesOrigin(r *http.Request, expectedCanonicalOrigin string) bool {
	if r == nil || expectedCanonicalOrigin == "" {
		return false
	}
	values := r.Header.Values("Origin")
	if len(values) != 1 {
		return false
	}
	got, err := ParseCanonicalOrigin(values[0], false)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(expectedCanonicalOrigin)) == 1
}

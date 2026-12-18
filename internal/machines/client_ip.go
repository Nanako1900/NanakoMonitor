package machines

import (
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

// ExtractClientIP resolves the true client IP address of r according to
// docs/contracts/agent-ws-protocol.md §3.1:
//   - If r.RemoteAddr is NOT inside trustedProxies, all forwarding headers are ignored
//     and RemoteAddr is returned directly.
//   - If r.RemoteAddr IS inside trustedProxies, X-Forwarded-For is traversed right-to-left
//     returning the first address that is NOT inside trustedProxies (falling back to
//     X-Real-IP and then RemoteAddr when X-Forwarded-For is absent).
func ExtractClientIP(r *http.Request, trustedProxies []netip.Prefix) (netip.Addr, bool) {
	if r == nil {
		return netip.Addr{}, false
	}
	remoteAddr, ok := parseAddrToken(r.RemoteAddr)
	if !ok {
		return netip.Addr{}, false
	}
	if !isTrustedProxy(remoteAddr, trustedProxies) {
		return remoteAddr, true
	}

	xffHeaders := r.Header.Values("X-Forwarded-For")
	if len(xffHeaders) > 0 {
		var tokens []string
		for _, hdr := range xffHeaders {
			for _, part := range strings.Split(hdr, ",") {
				trimmed := strings.TrimSpace(part)
				if trimmed != "" {
					tokens = append(tokens, trimmed)
				}
			}
		}
		var leftmostTrusted netip.Addr
		var hasTrusted bool
		for i := len(tokens) - 1; i >= 0; i-- {
			candidate, valid := parseAddrToken(tokens[i])
			if !valid {
				// Stop walking further left if an untrusted hop injected an unparseable token.
				break
			}
			if !isTrustedProxy(candidate, trustedProxies) {
				return candidate, true
			}
			leftmostTrusted = candidate
			hasTrusted = true
		}
		if hasTrusted {
			return leftmostTrusted, true
		}
	}

	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		if candidate, valid := parseAddrToken(xri); valid {
			return candidate, true
		}
	}

	return remoteAddr, true
}

// ApplyHelloIPFallback independently fills hello.IPv4 or hello.IPv6 from clientIP
// when the corresponding protocol stack was reported as nil (agent-ws-protocol.md §3.1).
func ApplyHelloIPFallback(hello protocol.HelloPayload, clientIP netip.Addr) protocol.HelloPayload {
	if !clientIP.IsValid() {
		return hello
	}
	unmapped := clientIP.Unmap()
	if hello.IPv4 == nil && unmapped.Is4() {
		s := unmapped.String()
		hello.IPv4 = &s
	}
	if hello.IPv6 == nil && unmapped.Is6() {
		s := unmapped.String()
		hello.IPv6 = &s
	}
	return hello
}

func parseAddrToken(raw string) (netip.Addr, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return netip.Addr{}, false
	}
	if addr, err := netip.ParseAddr(trimmed); err == nil {
		return addr.Unmap(), true
	}
	host, _, err := net.SplitHostPort(trimmed)
	if err != nil {
		return netip.Addr{}, false
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func isTrustedProxy(addr netip.Addr, trusted []netip.Prefix) bool {
	if !addr.IsValid() || len(trusted) == 0 {
		return false
	}
	unmapped := addr.Unmap()
	for _, p := range trusted {
		if p.Contains(unmapped) {
			return true
		}
	}
	return false
}

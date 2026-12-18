package machines_test

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/Nanako1900/NanakoMonitor/internal/machines"
	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

func mustPrefixes(cidrs ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, c := range cidrs {
		out = append(out, netip.MustParsePrefix(c))
	}
	return out
}

func TestExtractClientIPAndHelloIPFallback(t *testing.T) {
	trusted := mustPrefixes("127.0.0.0/8", "::1/128", "10.0.0.0/8", "172.16.0.0/12")

	// 1. Untrusted direct peer ignores forged X-Forwarded-For and X-Real-IP.
	reqUntrusted := httptest.NewRequest(http.MethodGet, "/api/v1/agent/ws", nil)
	reqUntrusted.RemoteAddr = "198.51.100.25:54321"
	reqUntrusted.Header.Set("X-Forwarded-For", "203.0.113.1")
	reqUntrusted.Header.Set("X-Real-IP", "203.0.113.2")
	got, ok := machines.ExtractClientIP(reqUntrusted, trusted)
	if !ok || got.String() != "198.51.100.25" {
		t.Fatalf("untrusted peer ExtractClientIP = (%v, %v), want 198.51.100.25", got, ok)
	}

	// 2. Trusted proxy traverses X-Forwarded-For right-to-left, ignoring forged leftmost entry.
	reqTrusted := httptest.NewRequest(http.MethodGet, "/api/v1/agent/ws", nil)
	reqTrusted.RemoteAddr = "172.18.0.2:40000"
	reqTrusted.Header.Add("X-Forwarded-For", "1.1.1.1, 203.0.113.88")
	reqTrusted.Header.Add("X-Forwarded-For", "10.0.0.5")
	got, ok = machines.ExtractClientIP(reqTrusted, trusted)
	if !ok || got.String() != "203.0.113.88" {
		t.Fatalf("trusted proxy right-to-left XFF = (%v, %v), want 203.0.113.88", got, ok)
	}

	// 3. Garbage token injected by untrusted hop stops leftward scan instead of skipping to forged IP.
	reqGarbage := httptest.NewRequest(http.MethodGet, "/api/v1/agent/ws", nil)
	reqGarbage.RemoteAddr = "127.0.0.1:40000"
	reqGarbage.Header.Set("X-Forwarded-For", "1.2.3.4, not_an_ip, 10.0.0.9")
	got, ok = machines.ExtractClientIP(reqGarbage, trusted)
	if !ok || got.String() == "1.2.3.4" {
		t.Fatalf("expected garbage XFF token not to skip to forged leftmost 1.2.3.4, got %v", got)
	}

	// 4. X-Real-IP fallback when X-Forwarded-For is absent.
	reqXRI := httptest.NewRequest(http.MethodGet, "/api/v1/agent/ws", nil)
	reqXRI.RemoteAddr = "[::1]:45678"
	reqXRI.Header.Set("X-Real-IP", "2001:db8::42")
	got, ok = machines.ExtractClientIP(reqXRI, trusted)
	if !ok || got.String() != "2001:db8::42" {
		t.Fatalf("X-Real-IP fallback = (%v, %v), want 2001:db8::42", got, ok)
	}

	// 5. Independent per-stack fallback in ApplyHelloIPFallback (including IPv4-mapped IPv6 unmapping).
	v6 := "2001:db8::99"
	hello1 := machines.ApplyHelloIPFallback(protocol.HelloPayload{
		IPv4: nil,
		IPv6: &v6,
	}, netip.MustParseAddr("::ffff:203.0.113.77"))
	if hello1.IPv4 == nil || *hello1.IPv4 != "203.0.113.77" || hello1.IPv6 == nil || *hello1.IPv6 != "2001:db8::99" {
		t.Fatalf("ApplyHelloIPFallback v4-mapped = ipv4:%v ipv6:%v", hello1.IPv4, hello1.IPv6)
	}

	v4 := "198.51.100.10"
	hello2 := machines.ApplyHelloIPFallback(protocol.HelloPayload{
		IPv4: &v4,
		IPv6: nil,
	}, netip.MustParseAddr("2001:db8::abcd"))
	if hello2.IPv4 == nil || *hello2.IPv4 != "198.51.100.10" || hello2.IPv6 == nil || *hello2.IPv6 != "2001:db8::abcd" {
		t.Fatalf("ApplyHelloIPFallback v6 = ipv4:%v ipv6:%v", hello2.IPv4, hello2.IPv6)
	}
}

package protocol

import (
	"strings"
	"testing"
)

// The cases mirror web/src/lib/validate.test.ts so both sides accept and reject the same input (AC-31).
func TestIsValidPingAddress(t *testing.T) {
	label := strings.Repeat("a", 63)
	for _, ok := range []string{
		"1.2.3.4", "2001:db8::1", "::ffff:1.2.3.4", "example.com", "localhost", "4a.example", label,
	} {
		if !IsValidPingAddress(ok) {
			t.Errorf("%q should be accepted", ok)
		}
	}
	for _, bad := range []string{
		"", " ", "256.1.1.1", "1.2.3", "1.2.3.4.", "01.2.3.4", "1.2.3.4:80", "[2001:db8::1]",
		"2001:db8::1%eth0", "2001:::1", "http://example.com", "example.com/path", "a b.com", " a.com",
		"-a.com", "a-.com", "a..com", "a_b.com", "例子.com", "a;id", "$(id)", "a\n.com",
		"a" + label, strings.Join([]string{label, label, label, label, label}, "."),
	} {
		if IsValidPingAddress(bad) {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

func TestPingTargetValid(t *testing.T) {
	port := func(p int) *int { return &p }
	cases := []struct {
		target PingTarget
		want   bool
	}{
		{PingTarget{"t", ProbeTypeICMP, "1.2.3.4", nil}, true},
		{PingTarget{"t", ProbeTypeTCP, "example.com", port(443)}, true},
		{PingTarget{"", ProbeTypeICMP, "1.2.3.4", nil}, false},
		{PingTarget{"t", ProbeTypeICMP, "1.2.3.4", port(1)}, false},
		{PingTarget{"t", ProbeTypeTCP, "1.2.3.4", nil}, false},
		{PingTarget{"t", ProbeTypeTCP, "1.2.3.4", port(0)}, false},
		{PingTarget{"t", ProbeTypeTCP, "1.2.3.4", port(65536)}, false},
		{PingTarget{"t", "http", "1.2.3.4", nil}, false},
		{PingTarget{"t", ProbeTypeICMP, "a;reboot", nil}, false},
	}
	for _, c := range cases {
		if got := c.target.Valid(); got != c.want {
			t.Errorf("%+v Valid() = %v, want %v", c.target, got, c.want)
		}
	}
}

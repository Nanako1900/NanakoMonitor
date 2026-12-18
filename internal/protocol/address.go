package protocol

import (
	"net/netip"
	"strings"
)

// MaxPingAddressLen is the maximum length of a Ping target address (openapi.yaml createPingTarget).
const MaxPingAddressLen = 253

// IsValidPingAddress reports whether s is an IPv4 literal, an IPv6 literal (no brackets, zone or port),
// or an RFC 1123 hostname. The panel validates input with it, and the Agent re-checks every address it
// is asked to probe (AC-31, AC-44).
//
// A name whose last label is all digits can only be IPv4, so "256.1.1.1" is rejected rather than being
// treated as a hostname. Keep in sync with web/src/lib/validate.ts.
func IsValidPingAddress(s string) bool {
	if s == "" || len(s) > MaxPingAddressLen {
		return false
	}
	if addr, err := netip.ParseAddr(s); err == nil {
		return addr.Zone() == ""
	}
	labels := strings.Split(s, ".")
	for _, label := range labels {
		if !isHostLabel(label) {
			return false
		}
	}
	return strings.Trim(labels[len(labels)-1], "0123456789") != ""
}

func isHostLabel(label string) bool {
	if len(label) < 1 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for _, r := range label {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

// Valid reports whether t is a well-formed probe target: a known type, a valid address, and a port
// that is present (1..65535) for TCP and absent for ICMP (AC-31, AC-44).
func (t PingTarget) Valid() bool {
	if t.TargetID == "" || !IsValidPingAddress(t.Address) {
		return false
	}
	switch t.Type {
	case ProbeTypeICMP:
		return t.Port == nil
	case ProbeTypeTCP:
		return t.Port != nil && *t.Port >= 1 && *t.Port <= 65535
	default:
		return false
	}
}

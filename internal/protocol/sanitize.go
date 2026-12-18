package protocol

import (
	"cmp"
	"math"
	"net/netip"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Field length caps in UTF-8 runes (docs/contracts/agent-ws-protocol.md §3.1, §3.2).
const (
	MaxAgentVersionRunes  = 64
	MaxOSNameRunes        = 128
	MaxKernelVersionRunes = 128
	MaxCPUModelRunes      = 128
	MaxVirtTypeRunes      = 32
	MaxArchRunes          = 32
	MaxMountpointRunes    = 256
	MaxFSTypeRunes        = 32

	FallbackUnknown          = "unknown"
	FallbackUnknownMountpath = "/unknown"
)

// SanitizeHelloPayload applies deterministic dual-end sanitization and rune-boundary truncation
// to a hello payload (§3.1). It returns the sanitized payload and whether any field was altered.
func SanitizeHelloPayload(p HelloPayload) (HelloPayload, bool) {
	modified := false

	ver, changed := SanitizeIdentifier(p.AgentVersion, MaxAgentVersionRunes, true)
	if changed {
		modified = true
	}
	p.AgentVersion = ver

	ipv4, changed := sanitizeOptionalIP(p.IPv4, false)
	if changed {
		modified = true
	}
	p.IPv4 = ipv4

	ipv6, changed := sanitizeOptionalIP(p.IPv6, true)
	if changed {
		modified = true
	}
	p.IPv6 = ipv6

	sysInfo, changed := SanitizeSystemInfo(p.SystemInfo)
	if changed {
		modified = true
	}
	p.SystemInfo = sysInfo

	return p, modified
}

// SanitizeSystemInfo applies deterministic sanitization and truncation to SystemInfo (§3.1).
func SanitizeSystemInfo(info SystemInfo) (SystemInfo, bool) {
	modified := false

	if v, changed := SanitizeText(info.OSName, MaxOSNameRunes); changed {
		info.OSName = v
		modified = true
	}
	if v, changed := SanitizeText(info.KernelVersion, MaxKernelVersionRunes); changed {
		info.KernelVersion = v
		modified = true
	}
	if v, changed := SanitizeIdentifier(info.Arch, MaxArchRunes, false); changed {
		info.Arch = v
		modified = true
	}
	if v, changed := SanitizeText(info.CPUModel, MaxCPUModelRunes); changed {
		info.CPUModel = v
		modified = true
	}
	if info.CPUCores < 1 {
		info.CPUCores = 1
		modified = true
	}
	if v, changed := SanitizeIdentifier(info.VirtType, MaxVirtTypeRunes, false); changed {
		info.VirtType = v
		modified = true
	}

	return info, modified
}

// SanitizeRealtimeMetrics applies deterministic sanitization, numeric bounds clamping, and
// mountpoint list truncation (up to 64 items including "/") to RealtimeMetrics (§3.2).
func SanitizeRealtimeMetrics(m RealtimeMetrics) (RealtimeMetrics, bool) {
	modified := false

	if v, changed := clampFloat(m.CPUPct, 0, 100, true); changed {
		m.CPUPct = v
		modified = true
	}
	if v, changed := clampFloat(m.Load1, 0, 0, false); changed {
		m.Load1 = v
		modified = true
	}
	if v, changed := clampFloat(m.Load5, 0, 0, false); changed {
		m.Load5 = v
		modified = true
	}
	if v, changed := clampFloat(m.Load15, 0, 0, false); changed {
		m.Load15 = v
		modified = true
	}

	int64Fields := []*int64{
		&m.MemUsedBytes,
		&m.MemTotalBytes,
		&m.SwapUsedBytes,
		&m.SwapTotalBytes,
		&m.DiskUsedBytes,
		&m.DiskTotalBytes,
		&m.DiskReadBPS,
		&m.DiskWriteBPS,
		&m.NetRxBPS,
		&m.NetTxBPS,
		&m.NetRxTotalBytes,
		&m.NetTxTotalBytes,
		&m.UptimeSeconds,
	}
	for _, ptr := range int64Fields {
		if *ptr < 0 {
			*ptr = 0
			modified = true
		}
	}

	intFields := []*int{
		&m.TCPConns,
		&m.UDPConns,
		&m.ProcessCount,
	}
	for _, ptr := range intFields {
		if *ptr < 0 {
			*ptr = 0
			modified = true
		}
	}

	disks, truncated, disksChanged := SanitizeAndTruncateDisks(m.Disks, m.DisksTruncated)
	if disksChanged {
		modified = true
	}
	m.Disks = disks
	m.DisksTruncated = truncated

	return m, modified
}

// SanitizeRealtimePayload is an alias for SanitizeRealtimeMetrics.
func SanitizeRealtimePayload(p RealtimePayload) (RealtimePayload, bool) {
	return SanitizeRealtimeMetrics(p)
}

// SanitizeAndTruncateDisks cleans each DiskMountUsage and applies the deterministic >64 truncation rule:
// "/" always ranks first (if present), remaining items sort stably by total_bytes DESC, used_bytes DESC,
// mountpoint ASC, retaining the first 64 items (including "/") and setting truncated = true (§3.2).
func SanitizeAndTruncateDisks(disks []DiskMountUsage, alreadyTruncated bool) ([]DiskMountUsage, bool, bool) {
	modified := false
	if disks == nil {
		// Ensure JSON always marshals as [] rather than null.
		return []DiskMountUsage{}, alreadyTruncated, true
	}

	out := make([]DiskMountUsage, len(disks))
	for i, d := range disks {
		mp, mpChanged := SanitizeMountpoint(d.Mountpoint)
		fs, fsChanged := SanitizeIdentifier(d.FSType, MaxFSTypeRunes, false)
		used := d.UsedBytes
		total := d.TotalBytes
		numChanged := false
		if used < 0 {
			used = 0
			numChanged = true
		}
		if total < 0 {
			total = 0
			numChanged = true
		}
		if mpChanged || fsChanged || numChanged {
			modified = true
		}
		out[i] = DiskMountUsage{
			Mountpoint: mp,
			FSType:     fs,
			UsedBytes:  used,
			TotalBytes: total,
		}
	}

	truncated := alreadyTruncated
	if len(out) > MaxDisks {
		SortDisksPriority(out)
		out = out[:MaxDisks]
		truncated = true
		modified = true
	}

	return out, truncated, modified
}

// SortDisksPriority sorts mountpoints deterministically in-place according to §3.2:
// root mountpoint "/" first (if present), then total_bytes DESC, used_bytes DESC, mountpoint ASC.
func SortDisksPriority(disks []DiskMountUsage) {
	slices.SortStableFunc(disks, func(a, b DiskMountUsage) int {
		aRoot := a.Mountpoint == "/"
		bRoot := b.Mountpoint == "/"
		if aRoot != bRoot {
			if aRoot {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(b.TotalBytes, a.TotalBytes); c != 0 {
			return c
		}
		if c := cmp.Compare(b.UsedBytes, a.UsedBytes); c != 0 {
			return c
		}
		return cmp.Compare(a.Mountpoint, b.Mountpoint)
	})
}

// SanitizeText replaces invalid UTF-8 sequences with U+FFFD, strips ASCII/C1 control and Unicode BiDi/format
// control characters, trims outer whitespace, truncates on UTF-8 rune boundaries to maxRunes, and falls back
// to "unknown" when empty. Strictly idempotent.
func SanitizeText(s string, maxRunes int) (string, bool) {
	cleaned := stripControlAndBiDi(s)
	cleaned = strings.TrimSpace(cleaned)
	cleaned = truncateRunes(cleaned, maxRunes)
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		cleaned = FallbackUnknown
	}
	return cleaned, cleaned != s
}

// SanitizeIdentifier replaces invalid UTF-8, strips control/BiDi characters, retains only [A-Za-z0-9._-]
// (plus '+' when allowPlus is true, for agent_version), truncates to maxRunes, and falls back to "unknown".
func SanitizeIdentifier(s string, maxRunes int, allowPlus bool) (string, bool) {
	valid := strings.ToValidUTF8(s, "\uFFFD")
	var b strings.Builder
	b.Grow(len(valid))
	count := 0
	for _, r := range valid {
		if !isAllowedIdentifierRune(r, allowPlus) {
			continue
		}
		b.WriteRune(r)
		count++
		if maxRunes > 0 && count >= maxRunes {
			break
		}
	}
	cleaned := b.String()
	if cleaned == "" {
		cleaned = FallbackUnknown
	}
	return cleaned, cleaned != s
}

// SanitizeMountpoint replaces invalid UTF-8 with U+FFFD, strips control and Unicode BiDi characters,
// guarantees a leading "/" (falling back to "/unknown" when empty), and truncates on UTF-8 rune boundaries
// to MaxMountpointRunes (256). Strictly idempotent.
func SanitizeMountpoint(s string) (string, bool) {
	cleaned := stripControlAndBiDi(s)
	if strings.TrimSpace(cleaned) == "" {
		cleaned = FallbackUnknownMountpath
	} else if !strings.HasPrefix(cleaned, "/") {
		cleaned = "/" + cleaned
	}
	cleaned = truncateRunes(cleaned, MaxMountpointRunes)
	if cleaned == "" {
		cleaned = FallbackUnknownMountpath
	}
	return cleaned, cleaned != s
}

func stripControlAndBiDi(s string) string {
	valid := strings.ToValidUTF8(s, "\uFFFD")
	var b strings.Builder
	b.Grow(len(valid))
	for _, r := range valid {
		if isDisallowedControlOrBiDi(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func isDisallowedControlOrBiDi(r rune) bool {
	if r <= 0x1F || r == 0x7F {
		return true
	}
	if unicode.IsControl(r) {
		return true
	}
	if unicode.Is(unicode.Bidi_Control, r) {
		return true
	}
	// Strip BOM / zero-width no-break space and Unicode line/paragraph separators.
	if r == '\uFEFF' || r == '\u2028' || r == '\u2029' {
		return true
	}
	return false
}

func isAllowedIdentifierRune(r rune, allowPlus bool) bool {
	if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
		return true
	}
	if r == '.' || r == '_' || r == '-' {
		return true
	}
	if allowPlus && r == '+' {
		return true
	}
	return false
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	count := 0
	for idx := range s {
		if count == maxRunes {
			return s[:idx]
		}
		count++
	}
	return s
}

func sanitizeOptionalIP(raw *string, wantIPv6 bool) (*string, bool) {
	if raw == nil {
		return nil, false
	}
	trimmed := strings.TrimSpace(*raw)
	if trimmed == "" {
		return nil, true
	}
	addr, err := netip.ParseAddr(trimmed)
	if err != nil {
		return nil, true
	}
	if wantIPv6 {
		if !addr.Is6() || addr.Is4In6() {
			return nil, true
		}
	} else {
		if !addr.Is4() {
			return nil, true
		}
	}
	canonical := addr.String()
	return &canonical, canonical != *raw
}

func clampFloat(v, minVal, maxVal float64, hasMax bool) (float64, bool) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return minVal, true
	}
	if v < minVal {
		return minVal, true
	}
	if hasMax && v > maxVal {
		return maxVal, true
	}
	return v, false
}

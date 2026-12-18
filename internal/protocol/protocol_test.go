package protocol

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestEnvelopeRoundTripAndUnknownType(t *testing.T) {
	t.Parallel()

	ipv4 := "203.0.113.10"
	hello := HelloPayload{
		AgentVersion: "v0.1.0",
		IPv4:         &ipv4,
		IPv6:         nil,
		SystemInfo: SystemInfo{
			OSName:        "Debian GNU/Linux 12 (bookworm)",
			KernelVersion: "6.1.0-28-amd64",
			Arch:          "amd64",
			CPUModel:      "AMD EPYC 7763 64-Core Processor",
			CPUCores:      4,
			VirtType:      "kvm",
		},
	}

	raw, err := MarshalEnvelope(TypeHello, 1797504480, hello)
	if err != nil {
		t.Fatalf("MarshalEnvelope: %v", err)
	}

	// Ensure ipv6 serializes as explicit JSON null and hostname is absent (AC-40).
	jsonStr := string(raw)
	if !strings.Contains(jsonStr, `"ipv6":null`) {
		t.Fatalf("expected explicit ipv6:null in JSON, got %s", jsonStr)
	}
	if strings.Contains(jsonStr, "hostname") {
		t.Fatalf("unexpected hostname field in hello JSON: %s", jsonStr)
	}

	env, err := UnmarshalEnvelope(raw)
	if err != nil {
		t.Fatalf("UnmarshalEnvelope: %v", err)
	}
	if env.V != ProtocolVersion || env.Type != TypeHello || env.TS != 1797504480 {
		t.Fatalf("unexpected envelope header: %+v", env)
	}

	var decoded HelloPayload
	if err := env.DecodePayload(&decoded); err != nil {
		t.Fatalf("DecodePayload: %v", err)
	}
	if decoded.IPv4 == nil || *decoded.IPv4 != ipv4 || decoded.IPv6 != nil {
		t.Fatalf("unexpected decoded IPs: ipv4=%v ipv6=%v", decoded.IPv4, decoded.IPv6)
	}
	if decoded.SystemInfo.OSName != hello.SystemInfo.OSName || decoded.SystemInfo.CPUCores != 4 {
		t.Fatalf("unexpected decoded system_info: %+v", decoded.SystemInfo)
	}

	// Unknown message types must parse without error so receivers can log debug and ignore (§2).
	unknownJSON := []byte(`{"v":1,"type":"future_message_v1_ext","ts":1797504480,"payload":{"foo":"bar"}}`)
	unknownEnv, err := UnmarshalEnvelope(unknownJSON)
	if err != nil {
		t.Fatalf("UnmarshalEnvelope should accept unknown type: %v", err)
	}
	if unknownEnv.Type != "future_message_v1_ext" {
		t.Fatalf("unexpected unknown type: %q", unknownEnv.Type)
	}
}

func TestUnmarshalEnvelopeValidationErrors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"array", "[]"},
		{"missing_v", `{"type":"hello","ts":1,"payload":{}}`},
		{"missing_type", `{"v":1,"ts":1,"payload":{}}`},
		{"empty_type", `{"v":1,"type":"","ts":1,"payload":{}}`},
		{"missing_ts", `{"v":1,"type":"hello","payload":{}}`},
		{"null_payload", `{"v":1,"type":"hello","ts":1,"payload":null}`},
		{"array_payload", `{"v":1,"type":"hello","ts":1,"payload":[]}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := UnmarshalEnvelope([]byte(tc.raw)); err == nil {
				t.Fatalf("expected error for %s (%s), got nil", tc.name, tc.raw)
			}
		})
	}
}

func TestContractMessageExamplesUnmarshal(t *testing.T) {
	t.Parallel()

	// Verify ping_batch with 100% loss null RTTs, targets_sync with null ICMP port, welcome, and ack.
	pingFrame := []byte(`{
		"v": 1,
		"type": "ping_batch",
		"ts": 1797504540,
		"payload": {
			"batch_id": "p-1797504540-001",
			"records": [
				{
					"target_id": "0198c4a1-0000-7000-8000-000000000002",
					"bucket_ts": 1797504480,
					"sent_count": 60,
					"loss_count": 60,
					"loss_rate": 100.0,
					"min_rtt_ms": null,
					"avg_rtt_ms": null,
					"max_rtt_ms": null,
					"jitter_ms": null
				}
			]
		}
	}`)
	env, err := UnmarshalEnvelope(pingFrame)
	if err != nil {
		t.Fatalf("UnmarshalEnvelope ping_batch: %v", err)
	}
	var pb PingBatchPayload
	if err := env.DecodePayload(&pb); err != nil {
		t.Fatalf("DecodePayload ping_batch: %v", err)
	}
	if len(pb.Records) != 1 || pb.Records[0].MinRTTMs != nil || pb.Records[0].LossRate != 100.0 {
		t.Fatalf("unexpected ping_batch record: %+v", pb.Records)
	}
	reencoded, err := json.Marshal(pb.Records[0])
	if err != nil {
		t.Fatalf("Marshal PingRecord: %v", err)
	}
	if !strings.Contains(string(reencoded), `"min_rtt_ms":null`) {
		t.Fatalf("expected explicit null RTT fields, got %s", string(reencoded))
	}

	targetsFrame := []byte(`{
		"v": 1,
		"type": "targets_sync",
		"ts": 1797504480,
		"payload": {
			"revision": 12,
			"targets": [
				{"target_id": "t1", "type": "icmp", "address": "106.37.71.253", "port": null},
				{"target_id": "t2", "type": "tcp", "address": "202.96.209.133", "port": 53}
			]
		}
	}`)
	tEnv, err := UnmarshalEnvelope(targetsFrame)
	if err != nil {
		t.Fatalf("UnmarshalEnvelope targets_sync: %v", err)
	}
	var ts TargetsSyncPayload
	if err := tEnv.DecodePayload(&ts); err != nil {
		t.Fatalf("DecodePayload targets_sync: %v", err)
	}
	if ts.Revision != 12 || len(ts.Targets) != 2 || ts.Targets[0].Port != nil || *ts.Targets[1].Port != 53 {
		t.Fatalf("unexpected targets_sync: %+v", ts)
	}
}

func TestSanitizeHelloPayloadAndIdempotency(t *testing.T) {
	t.Parallel()

	badIPv4 := "not-an-ip"
	mappedIPv6 := "::ffff:203.0.113.10"
	dirty := HelloPayload{
		AgentVersion: "v0.1.0+build.1\x00\u202e$$$" + strings.Repeat("9", 80),
		IPv4:         &badIPv4,
		IPv6:         &mappedIPv6,
		SystemInfo: SystemInfo{
			OSName:        "Debian\x07\u202e 12 " + strings.Repeat("测", 140),
			KernelVersion: string([]byte{0xff, 0xfe}) + "\n\r\t",
			Arch:          "amd64!@#",
			CPUModel:      "   \x00\u2066   ",
			CPUCores:      0,
			VirtType:      "$$$",
		},
	}

	clean, modified := SanitizeHelloPayload(dirty)
	if !modified {
		t.Fatal("expected modified=true for dirty HelloPayload")
	}
	if utf8.RuneCountInString(clean.AgentVersion) != MaxAgentVersionRunes {
		t.Fatalf("expected agent_version truncated to %d runes, got %d (%q)", MaxAgentVersionRunes, utf8.RuneCountInString(clean.AgentVersion), clean.AgentVersion)
	}
	if !strings.HasPrefix(clean.AgentVersion, "v0.1.0+build.1") {
		t.Fatalf("expected '+' preserved in agent_version, got %q", clean.AgentVersion)
	}
	if clean.IPv4 != nil || clean.IPv6 != nil {
		t.Fatalf("expected invalid ipv4 and v4-mapped ipv6 dropped to nil, got ipv4=%v ipv6=%v", clean.IPv4, clean.IPv6)
	}
	if !utf8.ValidString(clean.SystemInfo.OSName) || utf8.RuneCountInString(clean.SystemInfo.OSName) != MaxOSNameRunes {
		t.Fatalf("expected valid UTF-8 os_name of %d runes, got %d", MaxOSNameRunes, utf8.RuneCountInString(clean.SystemInfo.OSName))
	}
	if strings.ContainsRune(clean.SystemInfo.OSName, '\u202e') || strings.ContainsRune(clean.SystemInfo.OSName, '\x07') {
		t.Fatalf("control/BiDi characters remained in os_name: %q", clean.SystemInfo.OSName)
	}
	if clean.SystemInfo.KernelVersion != "\uFFFD" {
		t.Fatalf("expected invalid UTF-8 replaced by U+FFFD, got %q", clean.SystemInfo.KernelVersion)
	}
	if clean.SystemInfo.Arch != "amd64" {
		t.Fatalf("expected arch 'amd64', got %q", clean.SystemInfo.Arch)
	}
	if clean.SystemInfo.CPUModel != FallbackUnknown {
		t.Fatalf("expected empty cpu_model fallback to %q, got %q", FallbackUnknown, clean.SystemInfo.CPUModel)
	}
	if clean.SystemInfo.CPUCores != 1 {
		t.Fatalf("expected cpu_cores clamped to 1, got %d", clean.SystemInfo.CPUCores)
	}
	if clean.SystemInfo.VirtType != FallbackUnknown {
		t.Fatalf("expected non-whitelist virt_type fallback to %q, got %q", FallbackUnknown, clean.SystemInfo.VirtType)
	}

	// Second pass must be strictly idempotent with modified == false.
	clean2, modified2 := SanitizeHelloPayload(clean)
	if modified2 {
		t.Fatalf("expected second pass modified=false, got clean=%+v clean2=%+v", clean, clean2)
	}
	if clean2.SystemInfo != clean.SystemInfo || clean2.AgentVersion != clean.AgentVersion {
		t.Fatalf("SanitizeHelloPayload not idempotent: %+v vs %+v", clean, clean2)
	}
}

func TestSanitizeRealtimeMetricsAndDiskTruncation(t *testing.T) {
	t.Parallel()

	// Construct 70 mountpoints where "/" has tiny capacity so it would be dropped without the "/" priority rule.
	disks := make([]DiskMountUsage, 0, 70)
	for i := 0; i < 69; i++ {
		disks = append(disks, DiskMountUsage{
			Mountpoint: fmt.Sprintf("/mnt/vol-%02d", i),
			FSType:     "zfs+extra",
			UsedBytes:  int64(1000 + i),
			TotalBytes: int64(10_000_000 + (i%5)*1_000_000),
		})
	}
	// Append root "/" last with smallest total_bytes.
	disks = append(disks, DiskMountUsage{
		Mountpoint: "/\x00\u202e",
		FSType:     "ext4",
		UsedBytes:  500,
		TotalBytes: 1000,
	})

	in := RealtimeMetrics{
		CPUPct:         150.5,
		Load1:          math.NaN(),
		Load5:          -1.2,
		Load15:         0.85,
		MemUsedBytes:   -5,
		DiskUsedBytes:  999_999_999,
		DiskTotalBytes: 1_999_999_999,
		Disks:          disks,
		TCPConns:       -1,
	}

	out, modified := SanitizeRealtimeMetrics(in)
	if !modified {
		t.Fatal("expected modified=true")
	}
	if out.CPUPct != 100 || out.Load1 != 0 || out.Load5 != 0 || out.MemUsedBytes != 0 || out.TCPConns != 0 {
		t.Fatalf("unexpected clamped numeric values: %+v", out)
	}
	if !out.DisksTruncated {
		t.Fatal("expected disks_truncated=true when > 64 mounts")
	}
	if len(out.Disks) != MaxDisks {
		t.Fatalf("expected %d disks (including /), got %d", MaxDisks, len(out.Disks))
	}
	if out.Disks[0].Mountpoint != "/" {
		t.Fatalf("expected '/' ranked #1, got %q", out.Disks[0].Mountpoint)
	}
	if out.Disks[1].FSType != "zfsextra" {
		t.Fatalf("expected '+' stripped from fs_type whitelist, got %q", out.Disks[1].FSType)
	}
	// Verify remaining 63 items are strictly sorted by total_bytes DESC, used_bytes DESC, mountpoint ASC.
	for i := 2; i < len(out.Disks); i++ {
		prev, curr := out.Disks[i-1], out.Disks[i]
		if prev.TotalBytes < curr.TotalBytes {
			t.Fatalf("disks not sorted by total_bytes DESC at %d: %+v vs %+v", i, prev, curr)
		}
		if prev.TotalBytes == curr.TotalBytes && prev.UsedBytes < curr.UsedBytes {
			t.Fatalf("disks not sorted by used_bytes DESC at %d: %+v vs %+v", i, prev, curr)
		}
		if prev.TotalBytes == curr.TotalBytes && prev.UsedBytes == curr.UsedBytes && prev.Mountpoint > curr.Mountpoint {
			t.Fatalf("disks not sorted by mountpoint ASC at %d: %+v vs %+v", i, prev, curr)
		}
	}
	// Top-level totals must remain untouched by list truncation.
	if out.DiskUsedBytes != 999_999_999 || out.DiskTotalBytes != 1_999_999_999 {
		t.Fatalf("top-level disk totals altered during truncation: %d / %d", out.DiskUsedBytes, out.DiskTotalBytes)
	}

	// Nil disks slice must serialize as [] instead of null, and second pass must be idempotent.
	out2, modified2 := SanitizeRealtimeMetrics(out)
	if modified2 {
		t.Fatal("expected second pass modified=false")
	}
	if len(out2.Disks) != MaxDisks || !out2.DisksTruncated {
		t.Fatalf("unexpected second pass output: %+v", out2)
	}

	emptyOut, emptyMod := SanitizeRealtimeMetrics(RealtimeMetrics{})
	if !emptyMod {
		t.Fatal("expected nil Disks slice normalized to non-nil []")
	}
	rawEmpty, err := json.Marshal(emptyOut)
	if err != nil {
		t.Fatalf("Marshal empty RealtimeMetrics: %v", err)
	}
	if !strings.Contains(string(rawEmpty), `"disks":[]`) {
		t.Fatalf("expected disks:[], got %s", string(rawEmpty))
	}
}

func TestSanitizeMountpointEdgeCases(t *testing.T) {
	t.Parallel()

	cases := []struct {
		in   string
		want string
	}{
		{"/", "/"},
		{"", "/unknown"},
		{"\x00\u202e   ", "/unknown"},
		{"data/vol", "/data/vol"},
		{"/" + strings.Repeat("盘", 300), "/" + strings.Repeat("盘", MaxMountpointRunes-1)},
	}
	for _, tc := range cases {
		got, _ := SanitizeMountpoint(tc.in)
		if got != tc.want {
			t.Fatalf("SanitizeMountpoint(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if !utf8.ValidString(got) || utf8.RuneCountInString(got) > MaxMountpointRunes {
			t.Fatalf("invalid or overlong mountpoint output: %q", got)
		}
		got2, mod2 := SanitizeMountpoint(got)
		if mod2 || got2 != got {
			t.Fatalf("SanitizeMountpoint not idempotent on %q -> %q (mod=%v)", got, got2, mod2)
		}
	}
}

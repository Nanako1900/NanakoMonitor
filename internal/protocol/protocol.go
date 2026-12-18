package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

const (
	// ProtocolVersion is the major protocol version for Phase 1 (v = 1).
	ProtocolVersion = 1

	// AgentWSPath is the HTTP Upgrade endpoint path on the panel server.
	AgentWSPath = "/api/v1/agent/ws"

	// HeaderProtocolVersion is the required HTTP handshake header carrying ProtocolVersion.
	HeaderProtocolVersion = "X-Agent-Protocol-Version"

	// MaxFrameSize is the maximum allowed inbound WebSocket frame size (1 MiB).
	MaxFrameSize = 1 << 20

	// MaxDisks is the maximum number of mountpoints carried in realtime.payload.disks (including "/").
	MaxDisks = 64

	// MaxMetricsBatchPoints is the maximum number of 30-second points in a single metrics_batch frame (60 minutes).
	MaxMetricsBatchPoints = 120

	// MaxPingBatchRecords is the maximum number of 1-minute records in a single ping_batch frame.
	MaxPingBatchRecords = 300

	// Built-in collection and reporting intervals (seconds).
	DefaultRealtimeIntervalSec = 2
	DefaultMetricsIntervalSec  = 30
	DefaultPingIntervalSec     = 60
)

// WebSocket message type identifiers (docs/contracts/agent-ws-protocol.md §3–§4).
const (
	// Agent -> Panel
	TypeHello        = "hello"
	TypeRealtime     = "realtime"
	TypeMetricsBatch = "metrics_batch"
	TypePingBatch    = "ping_batch"

	// Panel -> Agent
	TypeWelcome     = "welcome"
	TypeTargetsSync = "targets_sync"
	TypeAck         = "ack"
)

// Ping probe protocol types (docs/contracts/agent-ws-protocol.md §4.2).
const (
	ProbeTypeICMP = "icmp"
	ProbeTypeTCP  = "tcp"
)

// Custom WebSocket close status codes and reasons (docs/contracts/agent-ws-protocol.md §1.3).
const (
	CloseSuperseded     = 4000
	CloseKeyRevoked     = 4001
	CloseMachineDeleted = 4002

	ReasonSuperseded     = "superseded"
	ReasonKeyRevoked     = "key_revoked"
	ReasonMachineDeleted = "machine_deleted"
)

// Envelope is the top-level UTF-8 JSON message frame exchanged between Agent and Panel.
type Envelope struct {
	V       int             `json:"v"`
	Type    string          `json:"type"`
	TS      int64           `json:"ts"`
	Payload json.RawMessage `json:"payload"`
}

// NewEnvelope encodes payload into a v=1 Envelope with the given message type and UTC Unix timestamp (seconds).
func NewEnvelope(msgType string, ts int64, payload any) (Envelope, error) {
	if msgType == "" {
		return Envelope{}, errors.New("protocol: message type must not be empty")
	}
	if payload == nil {
		return Envelope{}, errors.New("protocol: payload must not be nil")
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return Envelope{}, fmt.Errorf("protocol: marshal %s payload: %w", msgType, err)
	}
	return Envelope{
		V:       ProtocolVersion,
		Type:    msgType,
		TS:      ts,
		Payload: raw,
	}, nil
}

// MarshalEnvelope constructs and serializes a v=1 Envelope to UTF-8 JSON bytes.
func MarshalEnvelope(msgType string, ts int64, payload any) ([]byte, error) {
	env, err := NewEnvelope(msgType, ts, payload)
	if err != nil {
		return nil, err
	}
	return json.Marshal(env)
}

// UnmarshalEnvelope parses and validates a top-level JSON frame envelope.
// Per docs/contracts/agent-ws-protocol.md §2, unknown Type values are allowed by UnmarshalEnvelope
// so receivers can log at debug level and ignore them without dropping the connection.
func UnmarshalEnvelope(data []byte) (Envelope, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return Envelope{}, errors.New("protocol: envelope must be a JSON object")
	}

	var raw struct {
		V       *int            `json:"v"`
		Type    *string         `json:"type"`
		TS      *int64          `json:"ts"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return Envelope{}, fmt.Errorf("protocol: invalid envelope JSON: %w", err)
	}
	if raw.V == nil {
		return Envelope{}, errors.New("protocol: missing required field \"v\"")
	}
	if raw.Type == nil || *raw.Type == "" {
		return Envelope{}, errors.New("protocol: missing or empty required field \"type\"")
	}
	if raw.TS == nil {
		return Envelope{}, errors.New("protocol: missing required field \"ts\"")
	}
	payloadTrimmed := bytes.TrimSpace(raw.Payload)
	if len(payloadTrimmed) == 0 || payloadTrimmed[0] != '{' {
		return Envelope{}, errors.New("protocol: field \"payload\" must be a JSON object")
	}

	return Envelope{
		V:       *raw.V,
		Type:    *raw.Type,
		TS:      *raw.TS,
		Payload: payloadTrimmed,
	}, nil
}

// DecodePayload unmarshals the envelope's JSON object payload into dst.
func (e Envelope) DecodePayload(dst any) error {
	payloadTrimmed := bytes.TrimSpace(e.Payload)
	if len(payloadTrimmed) == 0 || payloadTrimmed[0] != '{' {
		return errors.New("protocol: payload must be a JSON object")
	}
	if err := json.Unmarshal(payloadTrimmed, dst); err != nil {
		return fmt.Errorf("protocol: decode %s payload: %w", e.Type, err)
	}
	return nil
}

// SystemInfo holds static OS, kernel, architecture, CPU, and virtualization metadata.
// Intentionally excludes hostname and IP addresses (AC-22, AC-40).
type SystemInfo struct {
	OSName        string `json:"os_name"`
	KernelVersion string `json:"kernel_version"`
	Arch          string `json:"arch"`
	CPUModel      string `json:"cpu_model"`
	CPUCores      int    `json:"cpu_cores"`
	VirtType      string `json:"virt_type"`
}

// HelloPayload is sent by Agent -> Panel upon connection and whenever static info or public IPs change (§3.1).
// IPv4 and IPv6 serialize as JSON null when no public global unicast address is present on that stack.
type HelloPayload struct {
	AgentVersion string     `json:"agent_version"`
	IPv4         *string    `json:"ipv4"`
	IPv6         *string    `json:"ipv6"`
	SystemInfo   SystemInfo `json:"system_info"`
}

// DiskMountUsage represents capacity usage of a single real filesystem mountpoint (§3.2).
type DiskMountUsage struct {
	Mountpoint string `json:"mountpoint"`
	FSType     string `json:"fs_type"`
	UsedBytes  int64  `json:"used_bytes"`
	TotalBytes int64  `json:"total_bytes"`
}

// RealtimeMetrics holds the 2-second live machine snapshot (§3.2 and openapi.yaml RealtimeMetrics).
// All *_bytes fields are in bytes; all *_bps rate fields are in bytes/s (not bit/s).
type RealtimeMetrics struct {
	CPUPct          float64          `json:"cpu_pct"`
	Load1           float64          `json:"load_1"`
	Load5           float64          `json:"load_5"`
	Load15          float64          `json:"load_15"`
	MemUsedBytes    int64            `json:"mem_used_bytes"`
	MemTotalBytes   int64            `json:"mem_total_bytes"`
	SwapUsedBytes   int64            `json:"swap_used_bytes"`
	SwapTotalBytes  int64            `json:"swap_total_bytes"`
	DiskUsedBytes   int64            `json:"disk_used_bytes"`
	DiskTotalBytes  int64            `json:"disk_total_bytes"`
	Disks           []DiskMountUsage `json:"disks"`
	DisksTruncated  bool             `json:"disks_truncated"`
	DiskReadBPS     int64            `json:"disk_read_bps"`
	DiskWriteBPS    int64            `json:"disk_write_bps"`
	NetRxBPS        int64            `json:"net_rx_bps"`
	NetTxBPS        int64            `json:"net_tx_bps"`
	NetRxTotalBytes int64            `json:"net_rx_total_bytes"`
	NetTxTotalBytes int64            `json:"net_tx_total_bytes"`
	TCPConns        int              `json:"tcp_conns"`
	UDPConns        int              `json:"udp_conns"`
	ProcessCount    int              `json:"process_count"`
	UptimeSeconds   int64            `json:"uptime_seconds"`
}

// RealtimePayload aliases RealtimeMetrics for symmetry with other *Payload types.
type RealtimePayload = RealtimeMetrics

// MetricsPoint represents a single 30-second aligned time-series sample (bucket_ts % 30 == 0, §3.3).
type MetricsPoint struct {
	BucketTS       int64   `json:"bucket_ts"`
	CPUPct         float64 `json:"cpu_pct"`
	Load1          float64 `json:"load_1"`
	Load5          float64 `json:"load_5"`
	Load15         float64 `json:"load_15"`
	MemUsedBytes   int64   `json:"mem_used_bytes"`
	MemTotalBytes  int64   `json:"mem_total_bytes"`
	SwapUsedBytes  int64   `json:"swap_used_bytes"`
	SwapTotalBytes int64   `json:"swap_total_bytes"`
	DiskUsedBytes  int64   `json:"disk_used_bytes"`
	DiskTotalBytes int64   `json:"disk_total_bytes"`
	DiskReadBPS    int64   `json:"disk_read_bps"`
	DiskWriteBPS   int64   `json:"disk_write_bps"`
	NetRxBPS       int64   `json:"net_rx_bps"`
	NetTxBPS       int64   `json:"net_tx_bps"`
	TCPConns       int     `json:"tcp_conns"`
	UDPConns       int     `json:"udp_conns"`
	ProcessCount   int     `json:"process_count"`
}

// MetricsBatchPayload carries 1..120 ordered 30-second metric points from Agent -> Panel (§3.3).
type MetricsBatchPayload struct {
	BatchID string         `json:"batch_id"`
	Points  []MetricsPoint `json:"points"`
}

// PingRecord represents a 1-minute aggregated ping summary for one target (bucket_ts % 60 == 0, §3.4).
// On 100% packet loss (LossCount == SentCount), LossRate is 100.0 and all four *Ms fields are nil (JSON null, AC-36).
type PingRecord struct {
	TargetID  string   `json:"target_id"`
	BucketTS  int64    `json:"bucket_ts"`
	SentCount int      `json:"sent_count"`
	LossCount int      `json:"loss_count"`
	LossRate  float64  `json:"loss_rate"`
	MinRTTMs  *float64 `json:"min_rtt_ms"`
	AvgRTTMs  *float64 `json:"avg_rtt_ms"`
	MaxRTTMs  *float64 `json:"max_rtt_ms"`
	JitterMs  *float64 `json:"jitter_ms"`
}

// PingBatchPayload carries 1..300 ping summary records from Agent -> Panel (§3.4).
type PingBatchPayload struct {
	BatchID string       `json:"batch_id"`
	Records []PingRecord `json:"records"`
}

// WelcomePayload is sent by Panel -> Agent after accepting a valid hello frame (§4.1).
// Interval fields are informational diagnostics only; Agent must keep its compiled-in intervals (AC-44).
type WelcomePayload struct {
	MachineID           string `json:"machine_id"`
	ServerTime          int64  `json:"server_time"`
	RealtimeIntervalSec int    `json:"realtime_interval_sec"`
	MetricsIntervalSec  int    `json:"metrics_interval_sec"`
	PingIntervalSec     int    `json:"ping_interval_sec"`
}

// PingTarget describes a single effective probe target pushed from Panel -> Agent (§4.2, AC-44).
// Port is non-nil only when Type == ProbeTypeTCP; it serializes as JSON null for ICMP targets.
type PingTarget struct {
	TargetID string `json:"target_id"`
	Type     string `json:"type"`
	Address  string `json:"address"`
	Port     *int   `json:"port"`
}

// TargetsSyncPayload carries the full list of effective Ping targets for a machine from Panel -> Agent (§4.2).
type TargetsSyncPayload struct {
	Revision int64        `json:"revision"`
	Targets  []PingTarget `json:"targets"`
}

// AckPayload confirms persistence of a metrics_batch or ping_batch by BatchID (§4.3).
type AckPayload struct {
	BatchID       string `json:"batch_id"`
	AcceptedCount int    `json:"accepted_count"`
}

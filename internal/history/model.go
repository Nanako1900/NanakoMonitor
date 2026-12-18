package history

import (
	"errors"
	"strings"
)

// Time-series bucket steps and retention windows (UTC Unix seconds, docs/contracts/data-model.md §3).
const (
	Step30s int64 = 30
	Step1m  int64 = 60
	Step5m  int64 = 300
	Step1h  int64 = 3600

	Retention30sSec  int64 = 7 * 86400   // 604,800s (7 days) for metrics_30s & ping_1m
	Retention5mSec   int64 = 90 * 86400  // 7,776,000s (90 days) for metrics_5m & ping_5m
	Retention1hSec   int64 = 730 * 86400 // 63,072,000s (2 years) for metrics_1h & ping_1h
	MaxFutureSkewSec int64 = 120         // agent-ws-protocol.md §5 item 3

	MetaKeyRollup5m      = "rollup_5m_last_bucket_ts"
	MetaKeyRollup1h      = "rollup_1h_last_bucket_ts"
	MetaKeyPresetsSeeded = "presets_seeded"
)

// Supported HistoryRange query parameter values (openapi.yaml components.schemas.HistoryRange).
const (
	Range1h  = "1h"
	Range6h  = "6h"
	Range24h = "24h"
	Range7d  = "7d"
	Range30d = "30d"
	Range1y  = "1y"
)

// Domain errors mapped to OpenAPI error codes.
var (
	ErrInvalidRange    = errors.New("history: invalid range")
	ErrMachineNotFound = errors.New("history: machine not found")
)

// RangeSpec defines the table routing and step resolution for a HistoryRange (data-model.md §3.1).
type RangeSpec struct {
	Range          string
	SpanSec        int64
	MetricsTable   string
	MetricsStepSec int64
	PingTable      string
	PingStepSec    int64
	Aggregated     bool
}

// ParseRange validates a range query parameter and returns its routing specification (AC-27).
func ParseRange(raw string) (RangeSpec, error) {
	switch strings.TrimSpace(raw) {
	case Range1h:
		return RangeSpec{
			Range:          Range1h,
			SpanSec:        3600,
			MetricsTable:   "metrics_30s",
			MetricsStepSec: Step30s,
			PingTable:      "ping_1m",
			PingStepSec:    Step1m,
			Aggregated:     false,
		}, nil
	case Range6h:
		return RangeSpec{
			Range:          Range6h,
			SpanSec:        6 * 3600,
			MetricsTable:   "metrics_30s",
			MetricsStepSec: Step30s,
			PingTable:      "ping_1m",
			PingStepSec:    Step1m,
			Aggregated:     false,
		}, nil
	case Range24h:
		return RangeSpec{
			Range:          Range24h,
			SpanSec:        86400,
			MetricsTable:   "metrics_30s",
			MetricsStepSec: Step30s,
			PingTable:      "ping_1m",
			PingStepSec:    Step1m,
			Aggregated:     false,
		}, nil
	case Range7d:
		return RangeSpec{
			Range:          Range7d,
			SpanSec:        7 * 86400,
			MetricsTable:   "metrics_5m",
			MetricsStepSec: Step5m,
			PingTable:      "ping_5m",
			PingStepSec:    Step5m,
			Aggregated:     true,
		}, nil
	case Range30d:
		return RangeSpec{
			Range:          Range30d,
			SpanSec:        30 * 86400,
			MetricsTable:   "metrics_5m",
			MetricsStepSec: Step5m,
			PingTable:      "ping_5m",
			PingStepSec:    Step5m,
			Aggregated:     true,
		}, nil
	case Range1y:
		return RangeSpec{
			Range:          Range1y,
			SpanSec:        365 * 86400,
			MetricsTable:   "metrics_1h",
			MetricsStepSec: Step1h,
			PingTable:      "ping_1h",
			PingStepSec:    Step1h,
			Aggregated:     true,
		}, nil
	default:
		return RangeSpec{}, ErrInvalidRange
	}
}

// AlignBucket aligns unixSec (>= 0) down to the nearest multiple of stepSec.
func AlignBucket(unixSec, stepSec int64) int64 {
	if unixSec <= 0 || stepSec <= 0 {
		return 0
	}
	return (unixSec / stepSec) * stepSec
}

// LatestClosedBucket returns the start timestamp of the most recently completed bucket of size stepSec at nowUnix.
func LatestClosedBucket(nowUnix, stepSec int64) int64 {
	open := AlignBucket(nowUnix, stepSec)
	if open < stepSec {
		return 0
	}
	return open - stepSec
}

// MetricsColumnarSeries matches components.schemas.MetricsColumnarSeries in openapi.yaml.
// All 21 arrays have identical length equal to len(Timestamps), and serialize as [] (never null) when empty.
type MetricsColumnarSeries struct {
	Timestamps     []int64   `json:"timestamps"`
	CPUPct         []float64 `json:"cpu_pct"`
	CPUMaxPct      []float64 `json:"cpu_max_pct"`
	Load1          []float64 `json:"load_1"`
	Load5          []float64 `json:"load_5"`
	Load15         []float64 `json:"load_15"`
	MemUsedBytes   []int64   `json:"mem_used_bytes"`
	MemTotalBytes  []int64   `json:"mem_total_bytes"`
	SwapUsedBytes  []int64   `json:"swap_used_bytes"`
	SwapTotalBytes []int64   `json:"swap_total_bytes"`
	DiskUsedBytes  []int64   `json:"disk_used_bytes"`
	DiskTotalBytes []int64   `json:"disk_total_bytes"`
	DiskReadBPS    []int64   `json:"disk_read_bps"`
	DiskWriteBPS   []int64   `json:"disk_write_bps"`
	NetRxBPS       []int64   `json:"net_rx_bps"`
	NetRxMaxBPS    []int64   `json:"net_rx_max_bps"`
	NetTxBPS       []int64   `json:"net_tx_bps"`
	NetTxMaxBPS    []int64   `json:"net_tx_max_bps"`
	TCPConns       []int     `json:"tcp_conns"`
	UDPConns       []int     `json:"udp_conns"`
	ProcessCount   []int     `json:"process_count"`
}

// NewMetricsColumnarSeries pre-allocates non-nil empty slices for all 21 columnar series fields.
func NewMetricsColumnarSeries(capacity int) MetricsColumnarSeries {
	if capacity < 0 {
		capacity = 0
	}
	return MetricsColumnarSeries{
		Timestamps:     make([]int64, 0, capacity),
		CPUPct:         make([]float64, 0, capacity),
		CPUMaxPct:      make([]float64, 0, capacity),
		Load1:          make([]float64, 0, capacity),
		Load5:          make([]float64, 0, capacity),
		Load15:         make([]float64, 0, capacity),
		MemUsedBytes:   make([]int64, 0, capacity),
		MemTotalBytes:  make([]int64, 0, capacity),
		SwapUsedBytes:  make([]int64, 0, capacity),
		SwapTotalBytes: make([]int64, 0, capacity),
		DiskUsedBytes:  make([]int64, 0, capacity),
		DiskTotalBytes: make([]int64, 0, capacity),
		DiskReadBPS:    make([]int64, 0, capacity),
		DiskWriteBPS:   make([]int64, 0, capacity),
		NetRxBPS:       make([]int64, 0, capacity),
		NetRxMaxBPS:    make([]int64, 0, capacity),
		NetTxBPS:       make([]int64, 0, capacity),
		NetTxMaxBPS:    make([]int64, 0, capacity),
		TCPConns:       make([]int, 0, capacity),
		UDPConns:       make([]int, 0, capacity),
		ProcessCount:   make([]int, 0, capacity),
	}
}

// MetricsHistoryResponse matches components.schemas.MetricsHistoryResponse in openapi.yaml.
type MetricsHistoryResponse struct {
	MachineID   string                `json:"machine_id"`
	Range       string                `json:"range"`
	StepSeconds int64                 `json:"step_seconds"`
	FromTS      int64                 `json:"from_ts"`
	ToTS        int64                 `json:"to_ts"`
	Series      MetricsColumnarSeries `json:"series"`
}

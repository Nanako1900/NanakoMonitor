package agent

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"sync"

	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

const (
	// MetricsBucketStepSec is the fixed 30-second alignment window for metrics_batch points (§3.3).
	MetricsBucketStepSec int64 = 30

	// DefaultMetricsBufferCapacity holds 60 minutes of 30-second points (120 points, ADR-0001).
	DefaultMetricsBufferCapacity = protocol.MaxMetricsBatchPoints
)

// BucketAggregator accumulates 2-second RealtimeMetrics samples inside each 30-second aligned window
// [bucket_ts, bucket_ts+30) where bucket_ts % 30 == 0, emitting arithmetic-mean MetricsPoints when closed.
type BucketAggregator struct {
	mu           sync.Mutex
	hasBucket    bool
	bucketTS     int64
	count        int64
	sumCPUPct    float64
	sumLoad1     float64
	sumLoad5     float64
	sumLoad15    float64
	sumMemUsed   float64
	lastMemTotal int64
	sumSwapUsed  float64
	lastSwapTot  int64
	sumDiskUsed  float64
	lastDiskTot  int64
	sumDiskRead  float64
	sumDiskWrite float64
	sumNetRx     float64
	sumNetTx     float64
	sumTCPConns  float64
	sumUDPConns  float64
	sumProcs     float64
}

// AlignBucket30s aligns a UTC Unix timestamp in seconds down to its 30-second bucket boundary.
func AlignBucket30s(unixSec int64) int64 {
	if unixSec <= 0 {
		return 0
	}
	return (unixSec / MetricsBucketStepSec) * MetricsBucketStepSec
}

// Add records a 2-second RealtimeMetrics sample taken at sampleUnixSec.
// If sampleUnixSec enters a newer 30-second bucket, the previously accumulated bucket is finalized and returned.
func (a *BucketAggregator) Add(sampleUnixSec int64, m protocol.RealtimeMetrics) (protocol.MetricsPoint, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	aligned := AlignBucket30s(sampleUnixSec)
	var emitted protocol.MetricsPoint
	var hasEmitted bool

	if a.hasBucket {
		if aligned < a.bucketTS {
			// Guard against backward NTP clock step: fold into current bucket only if small, else reset.
			if a.bucketTS-aligned > 300 {
				a.resetLocked(aligned)
			}
			a.accumulateLocked(m)
			return protocol.MetricsPoint{}, false
		}
		if aligned > a.bucketTS {
			emitted = a.finalizeLocked()
			hasEmitted = true
			a.resetLocked(aligned)
		}
	} else {
		a.resetLocked(aligned)
	}

	a.accumulateLocked(m)
	return emitted, hasEmitted
}

// FlushCompleted finalizes and returns the active bucket if nowUnixSec has crossed past [bucketTS, bucketTS+30).
func (a *BucketAggregator) FlushCompleted(nowUnixSec int64) (protocol.MetricsPoint, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if !a.hasBucket || a.count == 0 {
		return protocol.MetricsPoint{}, false
	}
	if AlignBucket30s(nowUnixSec) <= a.bucketTS {
		return protocol.MetricsPoint{}, false
	}
	pt := a.finalizeLocked()
	a.hasBucket = false
	a.count = 0
	return pt, true
}

func (a *BucketAggregator) resetLocked(bucketTS int64) {
	a.hasBucket = true
	a.bucketTS = bucketTS
	a.count = 0
	a.sumCPUPct = 0
	a.sumLoad1 = 0
	a.sumLoad5 = 0
	a.sumLoad15 = 0
	a.sumMemUsed = 0
	a.lastMemTotal = 0
	a.sumSwapUsed = 0
	a.lastSwapTot = 0
	a.sumDiskUsed = 0
	a.lastDiskTot = 0
	a.sumDiskRead = 0
	a.sumDiskWrite = 0
	a.sumNetRx = 0
	a.sumNetTx = 0
	a.sumTCPConns = 0
	a.sumUDPConns = 0
	a.sumProcs = 0
}

func (a *BucketAggregator) accumulateLocked(m protocol.RealtimeMetrics) {
	a.count++
	a.sumCPUPct += m.CPUPct
	a.sumLoad1 += m.Load1
	a.sumLoad5 += m.Load5
	a.sumLoad15 += m.Load15
	a.sumMemUsed += float64(m.MemUsedBytes)
	a.lastMemTotal = m.MemTotalBytes
	a.sumSwapUsed += float64(m.SwapUsedBytes)
	a.lastSwapTot = m.SwapTotalBytes
	a.sumDiskUsed += float64(m.DiskUsedBytes)
	a.lastDiskTot = m.DiskTotalBytes
	a.sumDiskRead += float64(m.DiskReadBPS)
	a.sumDiskWrite += float64(m.DiskWriteBPS)
	a.sumNetRx += float64(m.NetRxBPS)
	a.sumNetTx += float64(m.NetTxBPS)
	a.sumTCPConns += float64(m.TCPConns)
	a.sumUDPConns += float64(m.UDPConns)
	a.sumProcs += float64(m.ProcessCount)
}

func (a *BucketAggregator) finalizeLocked() protocol.MetricsPoint {
	n := float64(a.count)
	return protocol.MetricsPoint{
		BucketTS:       a.bucketTS,
		CPUPct:         round2(clampPct(a.sumCPUPct / n)),
		Load1:          round2(max(0, a.sumLoad1/n)),
		Load5:          round2(max(0, a.sumLoad5/n)),
		Load15:         round2(max(0, a.sumLoad15/n)),
		MemUsedBytes:   roundNonNegInt64(a.sumMemUsed / n),
		MemTotalBytes:  max(0, a.lastMemTotal),
		SwapUsedBytes:  roundNonNegInt64(a.sumSwapUsed / n),
		SwapTotalBytes: max(0, a.lastSwapTot),
		DiskUsedBytes:  roundNonNegInt64(a.sumDiskUsed / n),
		DiskTotalBytes: max(0, a.lastDiskTot),
		DiskReadBPS:    roundNonNegInt64(a.sumDiskRead / n),
		DiskWriteBPS:   roundNonNegInt64(a.sumDiskWrite / n),
		NetRxBPS:       roundNonNegInt64(a.sumNetRx / n),
		NetTxBPS:       roundNonNegInt64(a.sumNetTx / n),
		TCPConns:       int(math.Round(max(0, a.sumTCPConns/n))),
		UDPConns:       int(math.Round(max(0, a.sumUDPConns/n))),
		ProcessCount:   int(math.Round(max(0, a.sumProcs/n))),
	}
}

// MetricsRingBuffer stores up to 60 minutes (120 points) of unacknowledged 30-second MetricsPoints
// in ascending BucketTS order, dropping the oldest unacked point on overflow and removing points
// only when their batch_id is acknowledged by the panel (ADR-0001, agent-ws-protocol.md §3.3, §5).
type MetricsRingBuffer struct {
	mu           sync.Mutex
	capacity     int
	maxBatchSize int
	points       []protocol.MetricsPoint
	inFlight     map[string][]int64 // batch_id -> bucket_ts slice sent on current connection
	inFlightTS   map[int64]string   // bucket_ts -> batch_id
	connGen      uint64             // monotonically increasing connection generation token
	seq          uint64
}

// NewMetricsRingBuffer creates a bounded ring buffer for 30-second MetricsPoints.
func NewMetricsRingBuffer(capacity int) *MetricsRingBuffer {
	if capacity <= 0 {
		capacity = DefaultMetricsBufferCapacity
	}
	return &MetricsRingBuffer{
		capacity:     capacity,
		maxBatchSize: protocol.MaxMetricsBatchPoints,
		points:       make([]protocol.MetricsPoint, 0, capacity),
		inFlight:     make(map[string][]int64),
		inFlightTS:   make(map[int64]string),
		connGen:      1,
	}
}

// BeginConn advances the active connection generation and clears any previous in-flight markers,
// returning the generation token that callers must pass to NextBatch.
func (b *MetricsRingBuffer) BeginConn() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.connGen++
	clear(b.inFlight)
	clear(b.inFlightTS)
	return b.connGen
}

// ConnGen returns the current active connection generation token.
func (b *MetricsRingBuffer) ConnGen() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.connGen
}

// Push inserts or updates a 30-second aligned MetricsPoint (bucket_ts % 30 == 0).
// When full, the oldest unacknowledged point is evicted along with its in-flight tracking entry.
func (b *MetricsRingBuffer) Push(pt protocol.MetricsPoint) {
	pt.BucketTS = AlignBucket30s(pt.BucketTS)

	b.mu.Lock()
	defer b.mu.Unlock()

	// Replace in-place if the same bucket_ts already exists.
	for i := range b.points {
		if b.points[i].BucketTS == pt.BucketTS {
			b.points[i] = pt
			return
		}
	}

	b.points = append(b.points, pt)
	// Keep ascending order even if points arrive slightly out-of-order.
	if len(b.points) > 1 && b.points[len(b.points)-2].BucketTS > pt.BucketTS {
		slices.SortFunc(b.points, func(x, y protocol.MetricsPoint) int {
			return cmp.Compare(x.BucketTS, y.BucketTS)
		})
	}

	for len(b.points) > b.capacity {
		evicted := b.points[0]
		b.points = slices.Delete(b.points, 0, 1)
		if batchID, wasInFlight := b.inFlightTS[evicted.BucketTS]; wasInFlight {
			delete(b.inFlightTS, evicted.BucketTS)
			b.removePointFromInFlightBatchLocked(batchID, evicted.BucketTS)
		}
	}
}

func (b *MetricsRingBuffer) removePointFromInFlightBatchLocked(batchID string, evictedTS int64) {
	tsList, exists := b.inFlight[batchID]
	if !exists {
		return
	}
	remaining := tsList[:0]
	for _, ts := range tsList {
		if ts != evictedTS {
			remaining = append(remaining, ts)
		}
	}
	if len(remaining) == 0 {
		delete(b.inFlight, batchID)
		return
	}
	b.inFlight[batchID] = remaining
}

// NextBatch packages up to 120 unsent points for the active connection generation connGen in ascending
// BucketTS order and marks them in-flight under a unique batch_id. Calls carrying a stale connGen
// (from a disconnected session racing with ResetInFlight/BeginConn) are rejected.
func (b *MetricsRingBuffer) NextBatch(connGen uint64, nowUnixSec int64) (protocol.MetricsBatchPayload, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if connGen == 0 || connGen != b.connGen {
		return protocol.MetricsBatchPayload{}, false
	}

	batchPoints := make([]protocol.MetricsPoint, 0, min(len(b.points), b.maxBatchSize))
	for _, pt := range b.points {
		if _, alreadySent := b.inFlightTS[pt.BucketTS]; alreadySent {
			continue
		}
		batchPoints = append(batchPoints, pt)
		if len(batchPoints) >= b.maxBatchSize {
			break
		}
	}
	if len(batchPoints) == 0 {
		return protocol.MetricsBatchPayload{}, false
	}

	b.seq++
	batchID := fmt.Sprintf("m-%d-%03d", nowUnixSec, b.seq)
	tsList := make([]int64, len(batchPoints))
	for i, pt := range batchPoints {
		tsList[i] = pt.BucketTS
		b.inFlightTS[pt.BucketTS] = batchID
	}
	b.inFlight[batchID] = tsList

	return protocol.MetricsBatchPayload{
		BatchID: batchID,
		Points:  batchPoints,
	}, true
}

// Ack removes all points associated with batchID from the ring buffer and returns the removed count.
func (b *MetricsRingBuffer) Ack(batchID string) int {
	b.mu.Lock()
	defer b.mu.Unlock()

	tsList, ok := b.inFlight[batchID]
	if !ok {
		return 0
	}
	delete(b.inFlight, batchID)

	ackedSet := make(map[int64]struct{}, len(tsList))
	for _, ts := range tsList {
		ackedSet[ts] = struct{}{}
		if owner, exists := b.inFlightTS[ts]; exists && owner == batchID {
			delete(b.inFlightTS, ts)
		}
	}

	removed := 0
	kept := b.points[:0]
	for _, pt := range b.points {
		if _, acked := ackedSet[pt.BucketTS]; acked {
			removed++
			continue
		}
		kept = append(kept, pt)
	}
	// Clear trailing references for GC hygiene.
	for i := len(kept); i < len(b.points); i++ {
		b.points[i] = protocol.MetricsPoint{}
	}
	b.points = kept
	return removed
}

// ResetInFlight advances connGen (invalidating any concurrent NextBatch call from the closing connection)
// and clears per-connection in-flight state so all unacknowledged points will be retransmitted after reconnecting (§5).
func (b *MetricsRingBuffer) ResetInFlight() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.connGen++
	clear(b.inFlight)
	clear(b.inFlightTS)
	return b.connGen
}

// InFlightBatchCount returns the number of active in-flight batch entries currently tracked.
func (b *MetricsRingBuffer) InFlightBatchCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.inFlight)
}

// Len returns the number of unacknowledged 30-second points currently held in the ring buffer.
func (b *MetricsRingBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.points)
}

// Snapshot returns a copy of all unacknowledged points in ascending BucketTS order (for testing/diagnostics).
func (b *MetricsRingBuffer) Snapshot() []protocol.MetricsPoint {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.points)
}

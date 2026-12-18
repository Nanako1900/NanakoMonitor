package agent

import (
	"cmp"
	"fmt"
	"slices"
	"sync"

	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

const (
	pingBufferMinutes  = 60
	pingBufferCapacity = pingBufferMinutes * maxPingTargets
)

// PingBuffer is the ping counterpart of MetricsRingBuffer: it keeps the last 60 minutes of PingRecords in
// ascending bucket order until the panel acknowledges their batch (agent-ws-protocol.md §5).
type PingBuffer struct {
	mu      sync.Mutex
	entries []pingEntry
	connGen uint64
	seq     uint64
}

type pingEntry struct {
	rec     protocol.PingRecord
	batchID string // batch it was sent in on the current connection; empty when unsent
}

// Push adds a record, evicting the oldest minutes beyond the retention window.
func (b *PingBuffer) Push(rec protocol.PingRecord) {
	b.mu.Lock()
	defer b.mu.Unlock()

	// Records arrive almost in order, so the insertion point is at or near the end.
	i := len(b.entries)
	for i > 0 && b.entries[i-1].rec.BucketTS > rec.BucketTS {
		i--
	}
	b.entries = slices.Insert(b.entries, i, pingEntry{rec: rec})

	// Count minutes instead of comparing timestamps, so that a clock step does not discard everything.
	minutes, cut := 0, 0
	for j := len(b.entries) - 1; j >= 0; j-- {
		if j == len(b.entries)-1 || b.entries[j].rec.BucketTS != b.entries[j+1].rec.BucketTS {
			minutes++
		}
		if minutes > pingBufferMinutes || len(b.entries)-j > pingBufferCapacity {
			cut = j + 1
			break
		}
	}
	b.entries = slices.Delete(b.entries, 0, cut)
}

// BeginConn marks everything unsent and returns the token NextBatch needs. Calling it when a connection
// ends invalidates that connection's token.
func (b *PingBuffer) BeginConn() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.connGen++
	for i := range b.entries {
		b.entries[i].batchID = ""
	}
	return b.connGen
}

// NextBatch packs the oldest unsent records into a batch. It returns false when nothing is left to send or
// connGen belongs to an earlier connection.
func (b *PingBuffer) NextBatch(connGen uint64, nowUnix int64) (protocol.PingBatchPayload, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if connGen != b.connGen {
		return protocol.PingBatchPayload{}, false
	}
	batch := protocol.PingBatchPayload{BatchID: fmt.Sprintf("p-%d-%03d", nowUnix, b.seq+1)}
	for i := range b.entries {
		if b.entries[i].batchID != "" {
			continue
		}
		b.entries[i].batchID = batch.BatchID
		batch.Records = append(batch.Records, b.entries[i].rec)
		if len(batch.Records) == protocol.MaxPingBatchRecords {
			break
		}
	}
	if len(batch.Records) == 0 {
		return protocol.PingBatchPayload{}, false
	}
	b.seq++
	// Within a minute, records are in completion order; sort them for a stable wire format.
	slices.SortStableFunc(batch.Records, func(x, y protocol.PingRecord) int {
		return cmp.Or(cmp.Compare(x.BucketTS, y.BucketTS), cmp.Compare(x.TargetID, y.TargetID))
	})
	return batch, true
}

// Ack drops the records of an acknowledged batch and returns how many there were.
func (b *PingBuffer) Ack(batchID string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	before := len(b.entries)
	b.entries = slices.DeleteFunc(b.entries, func(e pingEntry) bool { return batchID != "" && e.batchID == batchID })
	return before - len(b.entries)
}

// Len returns the number of unacknowledged records.
func (b *PingBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.entries)
}

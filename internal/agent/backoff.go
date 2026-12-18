package agent

import (
	"math/rand/v2"
	"time"
)

const (
	DefaultInitialBackoff = 1 * time.Second
	DefaultMaxBackoff     = 30 * time.Second
	AuthFailureMinBackoff = 30 * time.Second
	BackoffJitterFraction = 0.20 // ±20%
)

// Backoff implements exponential reconnect backoff (1s -> 2s -> 4s -> 8s -> 16s -> max 30s)
// with ±20% random jitter, raising the lower bound to 30s on HTTP 401 / credential revocation (§1.3).
type Backoff struct {
	Initial    time.Duration
	Max        time.Duration
	AuthMin    time.Duration
	JitterFrac float64
	RandFloat  func() float64

	attempt int
}

// NewBackoff returns a Backoff configured with contract §1.3 defaults.
func NewBackoff() *Backoff {
	return &Backoff{
		Initial:    DefaultInitialBackoff,
		Max:        DefaultMaxBackoff,
		AuthMin:    AuthFailureMinBackoff,
		JitterFrac: BackoffJitterFraction,
		RandFloat:  rand.Float64,
	}
}

// Next returns the next sleep duration and advances the attempt counter.
// When authRejected is true (e.g. HTTP 401, HTTP 426, or Close 4000/4001/4002), the base lower bound is raised to 30s.
func (b *Backoff) Next(authRejected bool) time.Duration {
	initial := b.Initial
	if initial <= 0 {
		initial = DefaultInitialBackoff
	}
	maxDelay := b.Max
	if maxDelay <= 0 {
		maxDelay = DefaultMaxBackoff
	}
	authMin := b.AuthMin
	if authMin <= 0 {
		authMin = AuthFailureMinBackoff
	}

	shift := min(b.attempt, 10)
	base := initial * time.Duration(1<<shift)
	if base > maxDelay || base <= 0 {
		base = maxDelay
	}
	if authRejected && base < authMin {
		base = authMin
	}
	b.attempt++

	randFn := b.RandFloat
	if randFn == nil {
		randFn = rand.Float64
	}
	u := randFn()
	if u < 0 {
		u = 0
	} else if u > 1 {
		u = 1
	}
	// Map u in [0, 1] uniformly to [1 - JitterFrac, 1 + JitterFrac] (e.g. [0.8, 1.2]).
	factor := (1.0 - b.JitterFrac) + (2.0 * b.JitterFrac * u)
	return time.Duration(float64(base) * factor)
}

// Reset resets the attempt counter to 0 after a connection completes handshake.
func (b *Backoff) Reset() {
	b.attempt = 0
}

package security

import (
	"errors"
	"sync"
	"time"
)

// Replay errors.
var (
	ErrTooOld    = errors.New("security: frame timestamp too old")
	ErrFromFuture = errors.New("security: frame timestamp is in the future")
)

// ReplayGuard rejects frames whose timestamp is outside the accepted window.
type ReplayGuard struct {
	window time.Duration
	now    func() time.Time
}

// NewReplayGuard returns a guard. A non-positive window disables the check.
func NewReplayGuard(window time.Duration, now func() time.Time) *ReplayGuard {
	if now == nil {
		now = time.Now
	}
	return &ReplayGuard{window: window, now: now}
}

// Check validates ts against the local clock.
func (g *ReplayGuard) Check(ts time.Time) error {
	if g.window <= 0 {
		return nil
	}
	now := g.now()
	if now.Sub(ts) > g.window {
		return ErrTooOld
	}
	if ts.Sub(now) > g.window {
		return ErrFromFuture
	}
	return nil
}

type bucket struct {
	tokens float64
	last   time.Time
}

// Limiter is a per-sender token bucket used to bound inbound frame rates.
type Limiter struct {
	mu      sync.Mutex
	rate    float64
	burst   float64
	now     func() time.Time
	buckets map[[8]byte]*bucket
}

// NewLimiter returns a limiter allowing rate frames per second with the given
// burst. Non-positive values disable limiting.
func NewLimiter(rate, burst float64, now func() time.Time) *Limiter {
	if now == nil {
		now = time.Now
	}
	return &Limiter{rate: rate, burst: burst, now: now, buckets: map[[8]byte]*bucket{}}
}

// Allow reports whether a frame from sender may be processed now.
func (l *Limiter) Allow(sender [8]byte) bool {
	if l.rate <= 0 || l.burst <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b, ok := l.buckets[sender]
	if !ok {
		l.buckets[sender] = &bucket{tokens: l.burst - 1, last: now}
		return true
	}
	elapsed := now.Sub(b.last).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * l.rate
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// Prune drops idle sender buckets older than maxAge.
func (l *Limiter) Prune(maxAge time.Duration) {
	if maxAge <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for k, b := range l.buckets {
		if now.Sub(b.last) > maxAge {
			delete(l.buckets, k)
		}
	}
}

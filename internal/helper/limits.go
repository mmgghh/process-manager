package helper

import (
	"sync"
	"time"
)

// Helper session and protocol limits from the security contract.
const (
	DefaultTTL                = 30 * time.Minute
	DefaultIdleTimeout        = 60 * time.Second
	HeartbeatExpectation      = 5 * time.Second
	DefaultMaxConcurrent      = 4
	DefaultRequestsPerSecond  = 32.0
	DefaultRequestBurst       = 32
	MaxSessionsPerHelper      = 1
	DefaultSessionCheckPeriod = time.Second
)

type rateLimiter struct {
	mu     sync.Mutex
	rate   float64
	burst  float64
	tokens float64
	last   time.Time
	now    func() time.Time
}

func newRateLimiter(rate float64, burst int, now func() time.Time) *rateLimiter {
	if rate <= 0 {
		rate = DefaultRequestsPerSecond
	}
	if burst <= 0 {
		burst = DefaultRequestBurst
	}
	if now == nil {
		now = time.Now
	}
	return &rateLimiter{
		rate:   rate,
		burst:  float64(burst),
		tokens: float64(burst),
		last:   now(),
		now:    now,
	}
}

func (r *rateLimiter) allow() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	elapsed := now.Sub(r.last)
	if elapsed < 0 {
		elapsed = 0
	}
	r.tokens += elapsed.Seconds() * r.rate
	if r.tokens > r.burst {
		r.tokens = r.burst
	}
	r.last = now
	if r.tokens < 1 {
		return false
	}
	r.tokens--
	return true
}

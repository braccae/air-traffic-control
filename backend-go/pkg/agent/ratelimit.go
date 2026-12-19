package agent

import (
	"sync"
	"time"
)

// rateLimiter is a token bucket: perMinute tokens refill per minute with a
// burst of one minute's budget. now is injectable so tests do not sleep.
type rateLimiter struct {
	mu        sync.Mutex
	perMinute float64
	tokens    float64
	last      time.Time
	now       func() time.Time
}

func newRateLimiter(perMinute int, now func() time.Time) *rateLimiter {
	if perMinute < 1 {
		perMinute = 1
	}
	if now == nil {
		now = time.Now
	}
	return &rateLimiter{
		perMinute: float64(perMinute),
		tokens:    float64(perMinute),
		last:      now(),
		now:       now,
	}
}

// allow consumes one token if available.
func (r *rateLimiter) allow() bool {
	if r == nil {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	elapsed := now.Sub(r.last)
	if elapsed > 0 {
		r.tokens += elapsed.Minutes() * r.perMinute
		if r.tokens > r.perMinute {
			r.tokens = r.perMinute
		}
		r.last = now
	}
	if r.tokens < 1 {
		return false
	}
	r.tokens--
	return true
}

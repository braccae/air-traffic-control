package agent

import (
	"testing"
	"time"
)

func TestRateLimiterTokenBucket(t *testing.T) {
	now := time.Unix(0, 0)
	clock := func() time.Time { return now }
	limiter := newRateLimiter(2, clock) // 2 per minute, burst 2

	if !limiter.allow() || !limiter.allow() {
		t.Fatal("expected the initial burst to be allowed")
	}
	if limiter.allow() {
		t.Fatal("expected the third request in the same instant to be denied")
	}

	// Half a minute refills one token.
	now = now.Add(30 * time.Second)
	if !limiter.allow() {
		t.Fatal("expected one token after 30s")
	}
	if limiter.allow() {
		t.Fatal("expected the refilled token to be consumed")
	}

	// Tokens never accumulate past the burst.
	now = now.Add(time.Hour)
	if !limiter.allow() || !limiter.allow() {
		t.Fatal("expected a full burst after an hour")
	}
	if limiter.allow() {
		t.Fatal("expected the burst cap to hold")
	}

	var nilLimiter *rateLimiter
	if !nilLimiter.allow() {
		t.Fatal("a nil limiter must not rate limit")
	}
}

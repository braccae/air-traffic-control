package auth

import (
	"sync"
	"testing"
	"time"
)

// newTestLimiter returns a limiter whose clock is the returned setter: calling
// the setter moves the clock by the given delta.
func newTestLimiter(t *testing.T, limit int, window time.Duration) (*attemptLimiter, func(time.Duration)) {
	t.Helper()
	now := time.Unix(1700000000, 0)
	l := newAttemptLimiter(limit, window, func() time.Time { return now })
	return l, func(d time.Duration) { now = now.Add(d) }
}

func TestAttemptLimiterDefaults(t *testing.T) {
	for _, tc := range []struct {
		name   string
		limit  int
		window time.Duration
	}{
		{"zero", 0, 0},
		{"negative", -1, -time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(1700000000, 0)
			l := newAttemptLimiter(tc.limit, tc.window, func() time.Time { return now })
			if l.limit != 8 {
				t.Fatalf("limit = %d, want 8", l.limit)
			}
			if l.window != 5*time.Minute {
				t.Fatalf("window = %v, want 5m", l.window)
			}

			for i := 0; i < 8; i++ {
				l.fail("k")
			}
			if ok, _ := l.allow("k"); ok {
				t.Fatal("allow = true at the default limit, want false")
			}
			if _, wait := l.allow("k"); wait != 5*time.Minute {
				t.Fatalf("wait = %v, want 5m", wait)
			}

			now = now.Add(time.Second)
			ok, wait := l.allow("k")
			if ok {
				t.Fatal("allow = true at the default limit, want false")
			}
			if wait != 5*time.Minute-time.Second {
				t.Fatalf("wait after 1s = %v, want %v", wait, 5*time.Minute-time.Second)
			}
		})
	}
}

func TestAttemptLimiterNilClock(t *testing.T) {
	l := newAttemptLimiter(1, time.Minute, nil)
	if l.now == nil {
		t.Fatal("now is nil, want time.Now fallback")
	}
	l.fail("k")
	ok, wait := l.allow("k")
	if ok {
		t.Fatal("allow = true at the limit, want false")
	}
	if wait <= 0 || wait > time.Minute {
		t.Fatalf("wait = %v, want in (0, 1m]", wait)
	}
}

func TestAttemptLimiterNilReceiver(t *testing.T) {
	var l *attemptLimiter
	if ok, wait := l.allow("k"); !ok || wait != 0 {
		t.Fatalf("nil allow = (%v, %v), want (true, 0)", ok, wait)
	}
	l.fail("k")
	l.success("k")
	l.cleanup()
}

func TestAttemptLimiterAllow(t *testing.T) {
	t.Run("unknown key", func(t *testing.T) {
		l, _ := newTestLimiter(t, 2, time.Minute)
		if ok, wait := l.allow("nobody"); !ok || wait != 0 {
			t.Fatalf("allow = (%v, %v), want (true, 0)", ok, wait)
		}
	})

	t.Run("under the limit", func(t *testing.T) {
		l, _ := newTestLimiter(t, 3, time.Minute)
		l.fail("k")
		l.fail("k")
		if ok, wait := l.allow("k"); !ok || wait != 0 {
			t.Fatalf("allow after 2/3 = (%v, %v), want (true, 0)", ok, wait)
		}
	})

	t.Run("at the limit", func(t *testing.T) {
		l, advance := newTestLimiter(t, 2, time.Minute)
		l.fail("k")
		l.fail("k")
		advance(10 * time.Second)
		ok, wait := l.allow("k")
		if ok {
			t.Fatal("allow = true at the limit, want false")
		}
		if want := 50 * time.Second; wait != want {
			t.Fatalf("wait = %v, want %v", wait, want)
		}
	})

	t.Run("after expiry", func(t *testing.T) {
		l, advance := newTestLimiter(t, 1, time.Minute)
		l.fail("k")
		advance(time.Minute)
		if ok, wait := l.allow("k"); !ok || wait != 0 {
			t.Fatalf("allow after expiry = (%v, %v), want (true, 0)", ok, wait)
		}
		if _, ok := l.entries["k"]; ok {
			t.Fatal("entry survived an expired allow, want it deleted")
		}
		// A following failure must start a fresh window with count 1.
		l.fail("k")
		e := l.entries["k"]
		if e == nil || e.count != 1 {
			t.Fatalf("entry after fresh failure = %+v, want count 1", e)
		}
		if want := time.Unix(1700000000, 0).Add(2 * time.Minute); !e.windowEnd.Equal(want) {
			t.Fatalf("windowEnd = %v, want %v", e.windowEnd, want)
		}
	})
}

func TestAttemptLimiterFail(t *testing.T) {
	base := time.Unix(1700000000, 0)

	t.Run("first failure creates the entry", func(t *testing.T) {
		l, _ := newTestLimiter(t, 5, time.Minute)
		l.fail("k")
		e := l.entries["k"]
		if e == nil {
			t.Fatal("no entry after first failure")
		}
		if e.count != 1 {
			t.Fatalf("count = %d, want 1", e.count)
		}
		if want := base.Add(time.Minute); !e.windowEnd.Equal(want) {
			t.Fatalf("windowEnd = %v, want %v", e.windowEnd, want)
		}
	})

	t.Run("second failure increments", func(t *testing.T) {
		l, advance := newTestLimiter(t, 5, time.Minute)
		l.fail("k")
		advance(10 * time.Second)
		l.fail("k")
		e := l.entries["k"]
		if e.count != 2 {
			t.Fatalf("count = %d, want 2", e.count)
		}
		if want := base.Add(time.Minute); !e.windowEnd.Equal(want) {
			t.Fatalf("windowEnd = %v, want %v (must not move)", e.windowEnd, want)
		}
	})

	t.Run("failure after expiry resets", func(t *testing.T) {
		l, advance := newTestLimiter(t, 5, time.Minute)
		l.fail("k")
		l.fail("k")
		advance(2 * time.Minute)
		l.fail("k")
		e := l.entries["k"]
		if e.count != 1 {
			t.Fatalf("count = %d, want 1", e.count)
		}
		if want := base.Add(3 * time.Minute); !e.windowEnd.Equal(want) {
			t.Fatalf("windowEnd = %v, want %v", e.windowEnd, want)
		}
	})
}

func TestAttemptLimiterSuccess(t *testing.T) {
	l, _ := newTestLimiter(t, 1, time.Minute)
	l.fail("k")
	if ok, _ := l.allow("k"); ok {
		t.Fatal("allow = true at the limit, want false")
	}
	l.success("k")
	if ok, wait := l.allow("k"); !ok || wait != 0 {
		t.Fatalf("allow after success = (%v, %v), want (true, 0)", ok, wait)
	}
	if _, ok := l.entries["k"]; ok {
		t.Fatal("entry survived success, want it deleted")
	}
}

func TestAttemptLimiterCleanup(t *testing.T) {
	l, advance := newTestLimiter(t, 1, time.Minute)
	l.fail("expired")
	advance(30 * time.Second)
	l.fail("live")
	advance(31 * time.Second)

	l.cleanup()

	if _, ok := l.entries["expired"]; ok {
		t.Fatal("expired entry survived cleanup")
	}
	if _, ok := l.entries["live"]; !ok {
		t.Fatal("live entry was dropped by cleanup")
	}
}

// TestAttemptLimiterConcurrent is a smoke test: with -race it proves the mutex
// guards the entry map for independent keys.
func TestAttemptLimiterConcurrent(t *testing.T) {
	l, _ := newTestLimiter(t, 4, time.Minute)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		key := string(rune('a' + g))
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				l.allow(key)
				l.fail(key)
				l.success(key)
			}
		}()
	}
	wg.Wait()
}

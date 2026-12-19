package auth

import (
	"sync"
	"time"
)

// attemptLimiter is a fixed-window failure counter keyed by client address. It
// slows down password guessing without locking a legitimate user out forever:
// the window expires on its own.
type attemptLimiter struct {
	mu      sync.Mutex
	entries map[string]*attemptEntry
	limit   int
	window  time.Duration
	now     func() time.Time
}

type attemptEntry struct {
	count     int
	windowEnd time.Time
}

func newAttemptLimiter(limit int, window time.Duration, now func() time.Time) *attemptLimiter {
	if limit <= 0 {
		limit = 8
	}
	if window <= 0 {
		window = 5 * time.Minute
	}
	if now == nil {
		now = time.Now
	}
	return &attemptLimiter{entries: make(map[string]*attemptEntry), limit: limit, window: window, now: now}
}

// allow reports whether a new attempt may run, and how long until the window
// resets when it may not.
func (l *attemptLimiter) allow(key string) (bool, time.Duration) {
	if l == nil {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[key]
	if !ok {
		return true, 0
	}
	now := l.now()
	if !now.Before(e.windowEnd) {
		delete(l.entries, key)
		return true, 0
	}
	if e.count >= l.limit {
		return false, e.windowEnd.Sub(now)
	}
	return true, 0
}

// fail records a failed attempt.
func (l *attemptLimiter) fail(key string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	e, ok := l.entries[key]
	if !ok || !now.Before(e.windowEnd) {
		l.entries[key] = &attemptEntry{count: 1, windowEnd: now.Add(l.window)}
		return
	}
	e.count++
}

// success clears the counter after a valid login.
func (l *attemptLimiter) success(key string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, key)
}

// cleanup drops expired windows so the map cannot grow without bound.
func (l *attemptLimiter) cleanup() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for k, e := range l.entries {
		if !now.Before(e.windowEnd) {
			delete(l.entries, k)
		}
	}
}

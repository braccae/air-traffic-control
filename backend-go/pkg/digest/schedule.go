package digest

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"air-traffic-control/backend/pkg/cronapi"
)

const (
	// defaultTickInterval is how often the loop checks whether the digest is
	// due. A minute-resolution cron never needs a fast tick.
	defaultTickInterval = 30 * time.Second
	// defaultSendTimeout bounds one digest send when no timeout is configured.
	defaultSendTimeout = 60 * time.Second
)

// SchedulerOptions configures a Scheduler. Expression and Sender are required;
// every other field has a default.
type SchedulerOptions struct {
	Expression   string               // required, 5-field cron or @macro
	Sender       DigestSender         // required
	Now          func() time.Time     // nil = time.Now
	TickInterval time.Duration        // <= 0 = 30s
	Timeout      time.Duration        // <= 0 = 60s, bounds one send
	Logf         func(string, ...any) // nil = log.Printf
}

// Scheduler sends the digest on a cron expression. It owns exactly one
// goroutine while running, started by Start and stopped by Stop.
type Scheduler struct {
	parsed  cronapi.ParsedCronExpression
	sender  DigestSender
	now     func() time.Time
	tick    time.Duration
	timeout time.Duration
	logf    func(string, ...any)

	mu      sync.Mutex
	next    time.Time
	running bool
	stopCh  chan struct{}
	baseCtx context.Context
	cancel  context.CancelFunc
}

// NewScheduler parses the expression and applies the defaults.
func NewScheduler(opts SchedulerOptions) (*Scheduler, error) {
	if opts.Sender == nil {
		return nil, fmt.Errorf("digest: scheduler sender is required")
	}
	parsed, err := cronapi.ParseCronExpression(opts.Expression)
	if err != nil {
		return nil, fmt.Errorf("digest: schedule %q: %w", opts.Expression, err)
	}
	s := &Scheduler{
		parsed:  parsed,
		sender:  opts.Sender,
		now:     opts.Now,
		tick:    opts.TickInterval,
		timeout: opts.Timeout,
		logf:    opts.Logf,
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.tick <= 0 {
		s.tick = defaultTickInterval
	}
	if s.timeout <= 0 {
		s.timeout = defaultSendTimeout
	}
	if s.logf == nil {
		s.logf = log.Printf
	}
	s.baseCtx, s.cancel = context.WithCancel(context.Background())
	return s, nil
}

// Start computes the next occurrence from now and runs the ticker loop.
// Calling it twice is a no-op. Missed occurrences are skipped, never
// replayed: a restart always waits for the next occurrence.
func (s *Scheduler) Start() {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return
	}
	// A Stop before Start cancelled the base context; a restart gets a fresh
	// one so a send is not born cancelled.
	if s.baseCtx == nil || s.baseCtx.Err() != nil {
		s.baseCtx, s.cancel = context.WithCancel(context.Background())
	}
	s.running = true
	s.stopCh = make(chan struct{})
	s.next = nextRun(s.parsed, s.now())
	stopCh := s.stopCh
	s.mu.Unlock()

	go s.loop(stopCh)
}

// loop ticks until Stop closes stopCh.
func (s *Scheduler) loop(stopCh <-chan struct{}) {
	ticker := time.NewTicker(s.tick)
	defer ticker.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-ticker.C:
			s.TickOnce(s.now())
		}
	}
}

// Stop closes the loop and cancels an in-flight send. It is idempotent and
// safe before Start.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
	}
	if !s.running {
		return
	}
	s.running = false
	close(s.stopCh)
	s.stopCh = nil
}

// IsRunning reports whether the loop is running.
func (s *Scheduler) IsRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// NextRun is the next occurrence; the zero time before Start.
func (s *Scheduler) NextRun() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.next
}

// TickOnce sends the digest when now is at or past the next occurrence and
// reports whether it did. The next occurrence is advanced before the send, so
// a panic, hang or failure can never re-fire the same slot, and a failed send
// is retried only at the next occurrence.
func (s *Scheduler) TickOnce(now time.Time) bool {
	s.mu.Lock()
	if s.next.IsZero() || now.Before(s.next) {
		s.mu.Unlock()
		return false
	}
	s.next = nextRun(s.parsed, now)
	sender, baseCtx, timeout, logf := s.sender, s.baseCtx, s.timeout, s.logf
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(baseCtx, timeout)
	defer cancel()
	if err := sender.SendDigest(ctx); err != nil {
		logf("digest delivery failed: %v", err)
	}
	return true
}

// nextRun is the first occurrence strictly after from, in local time like the
// cron parser. The zero time means the expression has no future occurrence.
func nextRun(parsed cronapi.ParsedCronExpression, from time.Time) time.Time {
	next := cronapi.NextCronRun(parsed, from.UnixMilli())
	if next == nil {
		return time.Time{}
	}
	return time.UnixMilli(*next)
}

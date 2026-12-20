package digest

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSender records digest sends and can fail or block until the context is
// done.
type fakeSender struct {
	mu    sync.Mutex
	calls int
	err   error
	block bool
}

func (f *fakeSender) SendDigest(ctx context.Context) error {
	f.mu.Lock()
	f.calls++
	block := f.block
	f.mu.Unlock()
	if block {
		<-ctx.Done()
		return ctx.Err()
	}
	return f.err
}

func (f *fakeSender) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// newTestScheduler builds a Scheduler with a fake sender, a fixed clock and a
// long tick so only explicit TickOnce calls fire.
func newTestScheduler(t *testing.T, now time.Time, opts SchedulerOptions) (*Scheduler, *fakeSender) {
	t.Helper()
	sender, ok := opts.Sender.(*fakeSender)
	if !ok {
		sender = &fakeSender{}
		opts.Sender = sender
	}
	if opts.Expression == "" {
		opts.Expression = "0 8 * * 1"
	}
	opts.Now = func() time.Time { return now }
	if opts.TickInterval == 0 {
		opts.TickInterval = time.Hour
	}
	sched, err := NewScheduler(opts)
	if err != nil {
		t.Fatalf("NewScheduler: %v", err)
	}
	t.Cleanup(sched.Stop)
	return sched, sender
}

func TestNewSchedulerValidation(t *testing.T) {
	if _, err := NewScheduler(SchedulerOptions{Expression: "not a cron", Sender: &fakeSender{}}); err == nil ||
		!strings.Contains(err.Error(), "not a cron") {
		t.Fatalf("NewScheduler(bad expression) error = %v, want one naming the expression", err)
	}
	if _, err := NewScheduler(SchedulerOptions{Expression: "0 8 * * 1"}); err == nil ||
		!strings.Contains(err.Error(), "sender") {
		t.Fatalf("NewScheduler(nil sender) error = %v, want a sender error", err)
	}
}

func TestNewSchedulerDefaults(t *testing.T) {
	sched, err := NewScheduler(SchedulerOptions{Expression: "@weekly", Sender: &fakeSender{}})
	if err != nil {
		t.Fatalf("NewScheduler: %v", err)
	}
	t.Cleanup(sched.Stop)

	if sched.now == nil || sched.tick != 30*time.Second || sched.timeout != 60*time.Second || sched.logf == nil {
		t.Fatalf("defaults = now %v, tick %s, timeout %s, logf %v; want the package defaults",
			sched.now != nil, sched.tick, sched.timeout, sched.logf != nil)
	}
}

func TestSchedulerNextRun(t *testing.T) {
	wednesday := time.Date(2026, 1, 7, 12, 0, 0, 0, time.Local)
	sched, _ := newTestScheduler(t, wednesday, SchedulerOptions{})
	sched.Start()

	want := time.Date(2026, 1, 12, 8, 0, 0, 0, time.Local)
	if got := sched.NextRun(); !got.Equal(want) {
		t.Fatalf("NextRun = %s, want %s", got, want)
	}
}

func TestSchedulerTickBeforeDue(t *testing.T) {
	wednesday := time.Date(2026, 1, 7, 12, 0, 0, 0, time.Local)
	sched, sender := newTestScheduler(t, wednesday, SchedulerOptions{})
	sched.Start()

	if sched.TickOnce(wednesday.Add(time.Minute)) {
		t.Fatal("TickOnce before the next run = true, want false")
	}
	if sender.count() != 0 {
		t.Fatalf("sender calls = %d, want 0", sender.count())
	}
}

func TestSchedulerTickDueAdvances(t *testing.T) {
	wednesday := time.Date(2026, 1, 7, 12, 0, 0, 0, time.Local)
	sched, sender := newTestScheduler(t, wednesday, SchedulerOptions{})
	sched.Start()

	due := sched.NextRun()
	if !sched.TickOnce(due) {
		t.Fatal("TickOnce at the due time = false, want true")
	}
	if sender.count() != 1 {
		t.Fatalf("sender calls = %d, want 1", sender.count())
	}
	want := time.Date(2026, 1, 19, 8, 0, 0, 0, time.Local)
	if got := sched.NextRun(); !got.Equal(want) {
		t.Fatalf("NextRun after the send = %s, want %s", got, want)
	}
}

func TestSchedulerTickSkipsMissedOccurrences(t *testing.T) {
	wednesday := time.Date(2026, 1, 7, 12, 0, 0, 0, time.Local)
	sched, sender := newTestScheduler(t, wednesday, SchedulerOptions{})
	sched.Start()

	// Three weeks after the first due slot: the missed runs are skipped, not
	// replayed, so one tick sends once.
	late := sched.NextRun().Add(21 * 24 * time.Hour)
	if !sched.TickOnce(late) {
		t.Fatal("TickOnce after missed runs = false, want true")
	}
	if sender.count() != 1 {
		t.Fatalf("sender calls = %d, want 1", sender.count())
	}
	if !sched.NextRun().After(late) {
		t.Fatalf("NextRun = %s, want after %s", sched.NextRun(), late)
	}
}

func TestSchedulerSenderErrorAdvancesAndLogs(t *testing.T) {
	wednesday := time.Date(2026, 1, 7, 12, 0, 0, 0, time.Local)
	var logs []string
	sched, sender := newTestScheduler(t, wednesday, SchedulerOptions{
		Sender: &fakeSender{err: errors.New("smtp down")},
		Logf:   func(format string, args ...any) { logs = append(logs, format) },
	})
	sched.Start()

	if !sched.TickOnce(sched.NextRun()) {
		t.Fatal("TickOnce = false, want true")
	}
	if sender.count() != 1 {
		t.Fatalf("sender calls = %d, want 1", sender.count())
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "digest delivery failed") {
		t.Fatalf("logs = %v, want one delivery failure", logs)
	}
	if !sched.NextRun().After(wednesday) {
		t.Fatalf("NextRun = %s, want advanced", sched.NextRun())
	}
}

func TestSchedulerTickTimeout(t *testing.T) {
	wednesday := time.Date(2026, 1, 7, 12, 0, 0, 0, time.Local)
	sched, sender := newTestScheduler(t, wednesday, SchedulerOptions{
		Sender:  &fakeSender{block: true},
		Timeout: 5 * time.Millisecond,
	})
	sched.Start()

	start := time.Now()
	if !sched.TickOnce(sched.NextRun()) {
		t.Fatal("TickOnce = false, want true")
	}
	if elapsed := time.Since(start); elapsed < 5*time.Millisecond || elapsed > 5*time.Second {
		t.Fatalf("TickOnce took %s, want it bounded by the 5ms timeout", elapsed)
	}
	if sender.count() != 1 {
		t.Fatalf("sender calls = %d, want 1", sender.count())
	}
	if !sched.NextRun().After(wednesday) {
		t.Fatalf("NextRun = %s, want advanced after a timed-out send", sched.NextRun())
	}
}

func TestSchedulerStartStop(t *testing.T) {
	wednesday := time.Date(2026, 1, 7, 12, 0, 0, 0, time.Local)
	sched, _ := newTestScheduler(t, wednesday, SchedulerOptions{})

	// Stop before Start and twice is safe.
	sched.Stop()
	sched.Stop()
	if sched.IsRunning() {
		t.Fatal("IsRunning = true after Stop")
	}

	sched.Start()
	if !sched.IsRunning() {
		t.Fatal("IsRunning = false after Start")
	}
	sched.Start()
	if !sched.IsRunning() {
		t.Fatal("IsRunning = false after a second Start")
	}

	sched.Stop()
	if sched.IsRunning() {
		t.Fatal("IsRunning = true after Stop")
	}
	sched.Stop()
	if sched.IsRunning() {
		t.Fatal("IsRunning = true after a second Stop")
	}
}

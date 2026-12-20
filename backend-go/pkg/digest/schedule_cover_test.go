package digest

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/cronapi"
)

// senderFunc adapts a function to DigestSender.
type senderFunc func(context.Context) error

func (f senderFunc) SendDigest(ctx context.Context) error { return f(ctx) }

// TestSchedulerLoopSendsOnTick covers the loop's ticker arm
// (schedule.go:114-115): once the clock reaches the next occurrence, a tick
// sends the digest. The clock is advanced through an atomic so the loop
// goroutine and the test share it race-free, and the wait for the send is
// bounded.
func TestSchedulerLoopSendsOnTick(t *testing.T) {
	wednesday := time.Date(2026, 1, 7, 12, 0, 0, 0, time.Local)
	var nowMs atomic.Int64
	nowMs.Store(wednesday.UnixMilli())
	sent := make(chan struct{}, 1)
	sched, err := NewScheduler(SchedulerOptions{
		Expression: "0 8 * * 1",
		Sender: senderFunc(func(context.Context) error {
			select {
			case sent <- struct{}{}:
			default:
			}
			return nil
		}),
		Now:          func() time.Time { return time.UnixMilli(nowMs.Load()) },
		TickInterval: time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewScheduler: %v", err)
	}
	t.Cleanup(sched.Stop)
	sched.Start()

	nowMs.Store(sched.NextRun().UnixMilli())
	select {
	case <-sent:
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler loop did not send within 5s of reaching the next occurrence")
	}
}

// TestNextRunNoFutureOccurrence covers nextRun's nil arm
// (schedule.go:176-178). An expression whose month set is empty can never
// match, so NextCronRun exhausts its search bound and returns nil, which
// nextRun maps to the zero time. A real impossible expression such as
// "0 0 31 2 *" (already covered in pkg/cronapi/cron_expression_edge_test.go)
// reaches the same arm but spends seconds walking the bound with a growing
// seen-day map; the empty month set exercises the identical nil path cheaply.
func TestNextRunNoFutureOccurrence(t *testing.T) {
	if got := nextRun(cronapi.ParsedCronExpression{}, testNow); !got.IsZero() {
		t.Fatalf("nextRun = %s, want the zero time", got)
	}
}

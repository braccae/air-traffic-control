package cronapi

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

// blockingRunner simulates a playbook that only returns once its context is
// done. It reports the observed context error so tests can assert on it.
type blockingRunner struct {
	started chan struct{}
	ctxErrs chan error
}

func newBlockingRunner() *blockingRunner {
	return &blockingRunner{
		started: make(chan struct{}, 1),
		ctxErrs: make(chan error, 1),
	}
}

func (r *blockingRunner) RunPlaybook(ctx context.Context, playbook, target string, extraVars map[string]any) (string, error) {
	r.started <- struct{}{}
	<-ctx.Done()
	err := ctx.Err()
	r.ctxErrs <- err
	return "", err
}

func setupSchedulerTest(t *testing.T, runner PlaybookRunner, configure func(*SchedulerOptions)) (*Scheduler, *hostcache.Store, string) {
	t.Helper()
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("failed to open hostcache store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	id := "cron-test-schedule"
	now := time.Now().UnixMilli()
	past := now - int64(time.Minute/time.Millisecond)
	if err := store.UpsertCronSchedule(hostcache.CronSchedule{
		ID:             id,
		Name:           "Test Schedule",
		CronExpression: "*/5 * * * *",
		Enabled:        true,
		ScopeKind:      "host",
		ScopeTarget:    "node-1",
		TaskKind:       "playbook",
		PayloadJSON:    json.RawMessage(`{"playbook":"site.yml"}`),
		CreatedAt:      now,
		UpdatedAt:      now,
		NextRunAt:      &past,
	}); err != nil {
		t.Fatalf("failed to insert schedule: %v", err)
	}

	opts := SchedulerOptions{
		Store:  store,
		Runner: runner,
		// Long interval: tests drive Tick directly instead of racing a ticker.
		TickInterval: time.Hour,
	}
	if configure != nil {
		configure(&opts)
	}
	return NewScheduler(opts), store, id
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func waitForScheduleStatus(t *testing.T, store *hostcache.Store, id, status string) hostcache.CronSchedule {
	t.Helper()
	var sched hostcache.CronSchedule
	waitFor(t, "schedule status "+status, func() bool {
		cs, found, err := store.GetCronSchedule(id)
		if err != nil || !found || cs.LastRunStatus == nil {
			return false
		}
		sched = cs
		return *cs.LastRunStatus == status
	})
	return sched
}

func TestScheduler_StopCancelsInFlightRun(t *testing.T) {
	runner := newBlockingRunner()
	sched, store, id := setupSchedulerTest(t, runner, nil)

	sched.Start()
	sched.Tick()

	select {
	case <-runner.started:
	case <-time.After(5 * time.Second):
		t.Fatal("runner did not start")
	}

	sched.Stop()

	select {
	case err := <-runner.ctxErrs:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight run was not canceled by Stop")
	}

	sched2 := waitForScheduleStatus(t, store, id, "FAILED")
	if sched2.LastRunError == nil || !strings.Contains(*sched2.LastRunError, context.Canceled.Error()) {
		t.Fatalf("expected LastRunError to contain %q, got %v", context.Canceled, sched2.LastRunError)
	}

	waitFor(t, "in-flight entry to be cleared", func() bool {
		sched.mu.Lock()
		defer sched.mu.Unlock()
		return len(sched.inFlight) == 0
	})

	// Stop must stay idempotent.
	sched.Stop()
	if sched.IsRunning() {
		t.Fatal("expected scheduler to be stopped")
	}
}

func TestScheduler_RunNowReturnsWhenCallerContextCanceled(t *testing.T) {
	runner := newBlockingRunner()
	sched, store, id := setupSchedulerTest(t, runner, nil)

	ctx, cancel := context.WithCancel(context.Background())
	type result struct {
		taskID string
		err    error
	}
	resCh := make(chan result, 1)
	go func() {
		taskID, err := sched.RunNow(ctx, id)
		resCh <- result{taskID: taskID, err: err}
	}()

	select {
	case <-runner.started:
	case <-time.After(5 * time.Second):
		t.Fatal("runner did not start")
	}

	cancel()

	select {
	case res := <-resCh:
		if !errors.Is(res.err, context.Canceled) {
			t.Fatalf("expected context.Canceled from RunNow, got %v", res.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunNow did not return after caller context was canceled")
	}

	sched2 := waitForScheduleStatus(t, store, id, "FAILED")
	if sched2.LastRunError == nil || !strings.Contains(*sched2.LastRunError, context.Canceled.Error()) {
		t.Fatalf("expected LastRunError to contain %q, got %v", context.Canceled, sched2.LastRunError)
	}
}

func TestScheduler_RunTimeoutFiresAndRecordsFailure(t *testing.T) {
	runner := newBlockingRunner()
	sched, store, id := setupSchedulerTest(t, runner, func(opts *SchedulerOptions) {
		opts.RunTimeout = 100 * time.Millisecond
	})

	sched.Start()
	defer sched.Stop()
	sched.Tick()

	select {
	case <-runner.started:
	case <-time.After(5 * time.Second):
		t.Fatal("runner did not start")
	}

	select {
	case err := <-runner.ctxErrs:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run timeout did not fire")
	}

	sched2 := waitForScheduleStatus(t, store, id, "FAILED")
	if sched2.LastRunError == nil || !strings.Contains(*sched2.LastRunError, context.DeadlineExceeded.Error()) {
		t.Fatalf("expected LastRunError to contain %q, got %v", context.DeadlineExceeded, sched2.LastRunError)
	}
}

func TestScheduler_RunTimeoutDefaultsTo30Minutes(t *testing.T) {
	sched := NewScheduler(SchedulerOptions{})
	if sched.runTimeout != 30*time.Minute {
		t.Fatalf("expected default run timeout 30m, got %v", sched.runTimeout)
	}

	// A caller deadline earlier than the run timeout is preserved.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	runCtx, runCancel := sched.boundRunContext(ctx)
	defer runCancel()
	if deadline, ok := runCtx.Deadline(); !ok || time.Until(deadline) > time.Minute {
		t.Fatalf("expected caller deadline to be preserved, got %v", deadline)
	}
}

package cronapi

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/ansqueue"
	"air-traffic-control/backend/pkg/hostcache"
)

type runnerCall struct {
	playbook  string
	target    string
	extraVars map[string]any
}

// recordingRunner captures playbook invocations and returns a fixed error.
type recordingRunner struct {
	mu    sync.Mutex
	calls []runnerCall
	err   error
}

func (r *recordingRunner) RunPlaybook(_ context.Context, playbook, target string, extraVars map[string]any) (string, error) {
	r.mu.Lock()
	r.calls = append(r.calls, runnerCall{playbook: playbook, target: target, extraVars: extraVars})
	r.mu.Unlock()
	return "task-1", r.err
}

func (r *recordingRunner) recorded() []runnerCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]runnerCall(nil), r.calls...)
}

func openTestStore(t *testing.T) *hostcache.Store {
	t.Helper()
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("open hostcache store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// insertDueSchedule stores a schedule that is already due for execution.
func insertDueSchedule(t *testing.T, store *hostcache.Store, cs hostcache.CronSchedule) {
	t.Helper()
	now := time.Now().UnixMilli()
	past := now - int64(time.Minute/time.Millisecond)
	if cs.CronExpression == "" {
		cs.CronExpression = "*/5 * * * *"
	}
	if cs.NextRunAt == nil {
		cs.NextRunAt = &past
	}
	if cs.CreatedAt == 0 {
		cs.CreatedAt = now
	}
	if cs.UpdatedAt == 0 {
		cs.UpdatedAt = now
	}
	if err := store.UpsertCronSchedule(cs); err != nil {
		t.Fatalf("insert schedule %s: %v", cs.ID, err)
	}
}

func updatePayload(t *testing.T, store *hostcache.Store, id, payload string) {
	t.Helper()
	cs, found, err := store.GetCronSchedule(id)
	if err != nil || !found {
		t.Fatalf("get schedule %s: found=%v err=%v", id, found, err)
	}
	cs.PayloadJSON = json.RawMessage(payload)
	if err := store.UpsertCronSchedule(cs); err != nil {
		t.Fatalf("update schedule %s: %v", id, err)
	}
}

func TestScheduler_StartTwiceAndStop(t *testing.T) {
	sched := NewScheduler(SchedulerOptions{TickInterval: time.Hour})
	sched.Start()
	sched.Start() // second start is a no-op
	if !sched.IsRunning() {
		t.Fatal("expected scheduler to be running")
	}
	sched.Stop()
	if sched.IsRunning() {
		t.Fatal("expected scheduler to be stopped")
	}
}

func TestScheduler_TickWithoutStore(t *testing.T) {
	sched := NewScheduler(SchedulerOptions{})
	sched.Tick() // must not panic

	if _, err := sched.RunNow(context.Background(), "any"); err == nil || err.Error() != "Store not configured" {
		t.Fatalf("RunNow without store error = %v, want %q", err, "Store not configured")
	}
}

func TestScheduler_TickStoreError(t *testing.T) {
	sched, store, _ := setupSchedulerTest(t, &recordingRunner{}, nil)
	breakCronTable(t, store)
	sched.Tick() // logs the query failure and returns
}

func TestScheduler_TickSkipsInFlightSchedule(t *testing.T) {
	runner := &recordingRunner{}
	sched, _, id := setupSchedulerTest(t, runner, nil)
	sched.mu.Lock()
	sched.inFlight[id] = true
	sched.mu.Unlock()

	sched.Tick()

	if calls := runner.recorded(); len(calls) != 0 {
		t.Fatalf("runner called %d times for an in-flight schedule, want 0", len(calls))
	}
	sched.mu.Lock()
	stillInFlight := sched.inFlight[id]
	sched.mu.Unlock()
	if !stillInFlight {
		t.Fatal("Tick must not clear an in-flight entry it skipped")
	}
}

func TestScheduler_TickInvalidCronStillExecutes(t *testing.T) {
	runner := &recordingRunner{}
	sched, store, id := setupSchedulerTest(t, runner, nil)
	cs, found, err := store.GetCronSchedule(id)
	if err != nil || !found {
		t.Fatalf("get schedule: found=%v err=%v", found, err)
	}
	cs.CronExpression = "not a cron"
	if err := store.UpsertCronSchedule(cs); err != nil {
		t.Fatalf("update schedule: %v", err)
	}

	sched.Tick() // not started: exercises the nil lifecycle context fallback

	waitForScheduleStatus(t, store, id, "OK")
	if calls := runner.recorded(); len(calls) != 1 {
		t.Fatalf("runner called %d times, want 1", len(calls))
	}
}

func TestScheduler_LoopExecutesDueSchedules(t *testing.T) {
	runner := &recordingRunner{}
	sched, store, id := setupSchedulerTest(t, runner, func(opts *SchedulerOptions) {
		opts.TickInterval = 5 * time.Millisecond
	})
	sched.Start()
	defer sched.Stop()

	waitForScheduleStatus(t, store, id, "OK")
}

func TestScheduler_RunNowNotFound(t *testing.T) {
	sched, _, _ := setupSchedulerTest(t, &recordingRunner{}, nil)
	if _, err := sched.RunNow(context.Background(), "does-not-exist"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("RunNow error = %v, want not found", err)
	}
}

func TestScheduler_RunNowNilContext(t *testing.T) {
	runner := &recordingRunner{}
	sched, _, id := setupSchedulerTest(t, runner, nil)
	taskID, err := sched.RunNow(nil, id)
	if err != nil || taskID == "" {
		t.Fatalf("RunNow(nil) = %q, %v", taskID, err)
	}
	if calls := runner.recorded(); len(calls) != 1 {
		t.Fatalf("runner called %d times, want 1", len(calls))
	}
}

func TestScheduler_ExecuteSchedule_Playbook(t *testing.T) {
	t.Run("without runner records OK", func(t *testing.T) {
		sched, store, id := setupSchedulerTest(t, nil, nil)
		if _, err := sched.RunNow(context.Background(), id); err != nil {
			t.Fatalf("RunNow: %v", err)
		}
		cs, _, _ := store.GetCronSchedule(id)
		if cs.LastRunStatus == nil || *cs.LastRunStatus != "OK" {
			t.Fatalf("last run status = %v, want OK", cs.LastRunStatus)
		}
	})

	t.Run("runner error is recorded", func(t *testing.T) {
		runner := &recordingRunner{err: errors.New("boom")}
		sched, store, id := setupSchedulerTest(t, runner, nil)
		if _, err := sched.RunNow(context.Background(), id); err == nil || err.Error() != "boom" {
			t.Fatalf("RunNow error = %v, want boom", err)
		}
		cs, _, _ := store.GetCronSchedule(id)
		if cs.LastRunStatus == nil || *cs.LastRunStatus != "FAILED" || cs.LastRunError == nil || *cs.LastRunError != "boom" {
			t.Fatalf("last run = %v / %v, want FAILED / boom", cs.LastRunStatus, cs.LastRunError)
		}
	})

	t.Run("payload limit wins over scope target", func(t *testing.T) {
		runner := &recordingRunner{}
		sched, store, id := setupSchedulerTest(t, runner, nil)
		updatePayload(t, store, id, `{"playbook":"deploy.yml","limit":"web-1","extraVars":{"a":1}}`)
		if _, err := sched.RunNow(context.Background(), id); err != nil {
			t.Fatalf("RunNow: %v", err)
		}
		calls := runner.recorded()
		if len(calls) != 1 || calls[0].playbook != "deploy.yml" || calls[0].target != "web-1" || calls[0].extraVars["a"] != float64(1) {
			t.Fatalf("unexpected runner calls: %+v", calls)
		}
	})

	t.Run("scope target is the fallback", func(t *testing.T) {
		runner := &recordingRunner{}
		sched, store, id := setupSchedulerTest(t, runner, nil)
		updatePayload(t, store, id, `{"playbook":"deploy.yml"}`)
		if _, err := sched.RunNow(context.Background(), id); err != nil {
			t.Fatalf("RunNow: %v", err)
		}
		calls := runner.recorded()
		if len(calls) != 1 || calls[0].target != "node-1" {
			t.Fatalf("unexpected runner calls: %+v", calls)
		}
	})
}

func TestScheduler_ExecuteSchedule_AnsibleSteps(t *testing.T) {
	t.Run("enqueues task with payload metadata", func(t *testing.T) {
		store := openTestStore(t)
		queueStore := ansqueue.New(store.SQLDB())
		sched := NewScheduler(SchedulerOptions{Store: store, QueueStore: queueStore})
		insertDueSchedule(t, store, hostcache.CronSchedule{
			ID: "steps-1", Name: "Steps", Enabled: true,
			ScopeKind: "host", ScopeTarget: "node-9", TaskKind: "ansible_steps",
			PayloadJSON: json.RawMessage(`{"title":"Patch","category":"security","become":true,"steps":[{"name":"upgrade","module":"ansible.builtin.dnf","parameters":{"name":"vim"}},{"name":"second","module":"ansible.builtin.command"}]}`),
		})
		if _, err := sched.RunNow(context.Background(), "steps-1"); err != nil {
			t.Fatalf("RunNow: %v", err)
		}
		tasks := queueStore.Snapshot().Tasks
		if len(tasks) != 1 {
			t.Fatalf("queued tasks = %d, want 1", len(tasks))
		}
		task := tasks[0]
		if task.Title != "Patch" || task.Category != "security" || task.TargetHostRoute != "node-9" ||
			task.PrimaryModule != "ansible.builtin.dnf" || task.Become == nil || !*task.Become {
			t.Fatalf("unexpected queued task: %+v", task)
		}
	})

	t.Run("defaults title category route and module", func(t *testing.T) {
		store := openTestStore(t)
		queueStore := ansqueue.New(store.SQLDB())
		sched := NewScheduler(SchedulerOptions{Store: store, QueueStore: queueStore})
		insertDueSchedule(t, store, hostcache.CronSchedule{
			ID: "steps-2", Name: "Nightly", Enabled: true,
			ScopeKind: "datacenter", TaskKind: "ansible_steps",
			PayloadJSON: json.RawMessage(`{}`),
		})
		if _, err := sched.RunNow(context.Background(), "steps-2"); err != nil {
			t.Fatalf("RunNow: %v", err)
		}
		tasks := queueStore.Snapshot().Tasks
		if len(tasks) != 1 {
			t.Fatalf("queued tasks = %d, want 1", len(tasks))
		}
		task := tasks[0]
		if task.Title != "Cron: Nightly" || task.Category != "system" || task.TargetHostRoute != "localhost" ||
			task.PrimaryModule != "ansible.builtin.command" {
			t.Fatalf("unexpected defaulted task: %+v", task)
		}
	})

	t.Run("enqueue failure is recorded", func(t *testing.T) {
		store := openTestStore(t)
		sched := NewScheduler(SchedulerOptions{Store: store, QueueStore: ansqueue.New(nil)})
		insertDueSchedule(t, store, hostcache.CronSchedule{
			ID: "steps-err", Name: "Broken", Enabled: true,
			ScopeKind: "host", ScopeTarget: "node-1", TaskKind: "ansible_steps",
			PayloadJSON: json.RawMessage(`{"steps":[{"name":"x","module":"ansible.builtin.command"}]}`),
		})
		_, err := sched.RunNow(context.Background(), "steps-err")
		if err == nil || !strings.Contains(err.Error(), "nil database handle") {
			t.Fatalf("RunNow error = %v, want nil database handle", err)
		}
		cs, _, _ := store.GetCronSchedule("steps-err")
		if cs.LastRunStatus == nil || *cs.LastRunStatus != "FAILED" {
			t.Fatalf("last run status = %v, want FAILED", cs.LastRunStatus)
		}
	})
}

func TestScheduler_ExecuteSchedule_BroadcastsUpdates(t *testing.T) {
	var mu sync.Mutex
	var events []map[string]any
	runner := &recordingRunner{}
	sched, _, id := setupSchedulerTest(t, runner, func(opts *SchedulerOptions) {
		opts.Broadcast = func(event map[string]any) {
			mu.Lock()
			events = append(events, event)
			mu.Unlock()
		}
	})
	if _, err := sched.RunNow(context.Background(), id); err != nil {
		t.Fatalf("RunNow: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 {
		t.Fatalf("broadcast events = %d, want 2", len(events))
	}
	for _, event := range events {
		if event["type"] != "cron_schedules_updated" {
			t.Fatalf("unexpected event: %+v", event)
		}
	}
}

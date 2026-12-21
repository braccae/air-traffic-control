package ansqueue

import (
	"context"
	"encoding/json"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

type recordingTaskStore struct{ saved []hostcache.Task }

func (r *recordingTaskStore) SaveTask(task hostcache.Task) error {
	r.saved = append(r.saved, task)
	return nil
}

func TestExecuteNextTaskLifecycleEvents(t *testing.T) {
	store := newTestStore(t)
	recorder := &recordingTaskStore{}
	var events []map[string]any
	opts := Options{
		WorkDir:   t.TempDir(),
		Exec:      successExec(),
		TaskStore: recorder,
		Broadcast: func(e map[string]any) { events = append(events, e) },
	}

	changed := minimalTask()
	changed.ID = "task-changed"
	unchanged := minimalTask()
	unchanged.ID = "task-unchanged"
	for _, task := range []Task{changed, unchanged} {
		if _, err := store.Enqueue(task); err != nil {
			t.Fatal(err)
		}
	}

	if outcome, err := store.ExecuteNextTask(context.Background(), opts); err != nil || outcome.HaltedOnError {
		t.Fatalf("first run = %+v, %v", outcome, err)
	}
	opts.Exec = staticExec(ExecResult{Stdout: `{"plays":[],"stats":{}}`}, nil)
	if outcome, err := store.ExecuteNextTask(context.Background(), opts); err != nil || outcome.HaltedOnError {
		t.Fatalf("second run = %+v, %v", outcome, err)
	}

	if len(events) != 4 {
		t.Fatalf("events = %v, want two per run", events)
	}
	if len(recorder.saved) != 4 {
		t.Fatalf("background tasks = %d, want two per run", len(recorder.saved))
	}
	if got := recorder.saved[1].ProgressEta; got != "Completed (changed)" {
		t.Errorf("changed run eta = %q", got)
	}
	if got := recorder.saved[3].ProgressEta; got != "Completed (ok)" {
		t.Errorf("unchanged run eta = %q", got)
	}
}

func TestExecuteNextTaskRecoversFromPanic(t *testing.T) {
	store := newTestStore(t)
	task := minimalTask()
	task.ID = "task-panic"
	if _, err := store.Enqueue(task); err != nil {
		t.Fatal(err)
	}

	var events []map[string]any
	recorder := &recordingTaskStore{}
	outcome, err := store.ExecuteNextTask(context.Background(), Options{
		WorkDir: t.TempDir(),
		Exec: func(context.Context, string, []string, ExecOptions) (ExecResult, error) {
			panic("kaboom")
		},
		TaskStore: recorder,
		Broadcast: func(e map[string]any) { events = append(events, e) },
	})
	if err != nil {
		t.Fatalf("ExecuteNextTask: %v", err)
	}
	if outcome.Result == nil || !outcome.Result.Failed || !outcome.HaltedOnError {
		t.Fatalf("outcome = %+v", outcome)
	}
	if got := store.Snapshot(); got.IsRunning || got.Tasks[0].Status != StatusFailed {
		t.Fatalf("store state after panic = %+v", got)
	}
	if len(recorder.saved) != 2 || recorder.saved[1].Status != "FAILED" {
		t.Fatalf("recorded background tasks = %+v", recorder.saved)
	}
	if len(events) != 2 || events[1]["type"] != "task_updated" {
		t.Fatalf("events = %v", events)
	}
}

func TestClaimNextGuards(t *testing.T) {
	store := newTestStore(t)
	task := minimalTask()
	task.ID = "task-claim"
	if _, err := store.Enqueue(task); err != nil {
		t.Fatal(err)
	}

	// The run flag blocks a second concurrent claim.
	store.mu.Lock()
	store.isRunning = true
	store.mu.Unlock()
	if _, ok, err := store.claimNext("", nil); err != nil || ok {
		t.Fatalf("claim while running = ok:%v err:%v", ok, err)
	}
	store.mu.Lock()
	store.isRunning = false
	store.mu.Unlock()

	// A requested id that is not staged selects nothing.
	if _, ok, err := store.claimNext("missing", nil); err != nil || ok {
		t.Fatalf("claim missing id = ok:%v err:%v", ok, err)
	}

	// A non-staged head is skipped, not claimed.
	store.mu.Lock()
	store.tasks[0].Status = StatusCompleted
	store.mu.Unlock()
	if _, ok, err := store.claimNext("", nil); err != nil || ok {
		t.Fatalf("claim with no staged task = ok:%v err:%v", ok, err)
	}
	store.mu.Lock()
	store.tasks[0].Status = StatusStaged
	store.mu.Unlock()

	// A task that cannot be marshalled is reported, not run.
	store.mu.Lock()
	store.tasks[0].Extra = map[string]json.RawMessage{"broken": json.RawMessage(`{`)}
	store.mu.Unlock()
	if _, _, err := store.claimNext("", nil); err == nil {
		t.Fatal("claimNext must report a marshal error")
	}
	store.mu.Lock()
	store.tasks[0].Extra = nil
	store.mu.Unlock()

	// A database error while marking the row running is reported.
	if err := store.DB().Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.claimNext("", nil); err == nil {
		t.Fatal("claimNext must report a database error")
	}

	// An uninitialised store refuses to claim.
	if _, _, err := New(nil).claimNext("", nil); err == nil {
		t.Fatal("claimNext must report an init error")
	}
}

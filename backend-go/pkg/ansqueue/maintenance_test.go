package ansqueue

import (
	"context"
	"errors"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/maintenance"
)

// fakeMaintenanceSettings is an in-memory maintenance settings store, the
// smallest implementation of maintenance.Settings.
type fakeMaintenanceSettings struct {
	values  map[string]map[string]any
	loadErr error
}

func (f *fakeMaintenanceSettings) Load(pageID string) (map[string]any, error) {
	if f.loadErr != nil {
		return nil, f.loadErr
	}
	return f.values[pageID], nil
}

func (f *fakeMaintenanceSettings) Save(pageID string, values map[string]any) error {
	if f.values == nil {
		f.values = map[string]map[string]any{}
	}
	f.values[pageID] = values
	return nil
}

// maintenanceSettingsWith stores windows under the page pkg/maintenance reads.
func maintenanceSettingsWith(windows []maintenance.Window) *fakeMaintenanceSettings {
	return &fakeMaintenanceSettings{values: map[string]map[string]any{
		"maintenance": {"windows": windows},
	}}
}

// windowBetween builds one window for hostID; times are relative to now.
func windowBetween(hostID string, startsAt, endsAt time.Time) maintenance.Window {
	return maintenance.Window{HostID: hostID, StartsAt: startsAt, EndsAt: endsAt}
}

// activeWindow covers hostID from an hour ago to an hour ahead.
func activeWindow(hostID string) maintenance.Window {
	now := time.Now()
	return windowBetween(hostID, now.Add(-time.Hour), now.Add(time.Hour))
}

// stageTask enqueues one staged task whose identity fields all name host.
func stageTask(t *testing.T, store *Store, id, host string) {
	t.Helper()
	task := minimalTask()
	task.ID = id
	task.TargetNodeID = host
	task.TargetNodeName = host
	task.TargetHostRoute = host
	if _, err := store.Enqueue(task); err != nil {
		t.Fatalf("Enqueue(%s): %v", id, err)
	}
}

// queueOptions is one automatic queue run with a succeeding fake executor.
func queueOptions(t *testing.T, maintenanceSettings maintenance.Settings) Options {
	t.Helper()
	return Options{WorkDir: t.TempDir(), Exec: successExec(), Maintenance: maintenanceSettings}
}

// TestExecuteNextTaskHoldsDrainedHost pins the core hold: an automatic run
// with an active window on the task's host claims nothing, keeps the task
// staged and reports it as remaining.
func TestExecuteNextTaskHoldsDrainedHost(t *testing.T) {
	store := newTestStore(t)
	stageTask(t, store, "task-a", "node-a")

	outcome, err := store.ExecuteNextTask(context.Background(), queueOptions(t, maintenanceSettingsWith([]maintenance.Window{activeWindow("node-a")})))
	if err != nil {
		t.Fatalf("ExecuteNextTask: %v", err)
	}
	if outcome.Result != nil {
		t.Fatalf("a drained task must not run: %+v", outcome.Result)
	}
	if outcome.RemainingCount != 1 {
		t.Fatalf("remaining = %d, want 1", outcome.RemainingCount)
	}
	snap := store.Snapshot()
	if len(snap.Tasks) != 1 || snap.Tasks[0].Status != StatusStaged {
		t.Fatalf("held task must stay staged and listed: %+v", snap.Tasks)
	}
	if snap.IsRunning {
		t.Fatal("a held claim must not leave the queue running")
	}
}

// TestExecuteNextTaskRunsOtherHostWhileOneDrained pins that a window on A does
// not stop B.
func TestExecuteNextTaskRunsOtherHostWhileOneDrained(t *testing.T) {
	store := newTestStore(t)
	stageTask(t, store, "task-b", "node-b")

	outcome, err := store.ExecuteNextTask(context.Background(), queueOptions(t, maintenanceSettingsWith([]maintenance.Window{activeWindow("node-a")})))
	if err != nil {
		t.Fatalf("ExecuteNextTask: %v", err)
	}
	if outcome.Result == nil || !outcome.Result.Success {
		t.Fatalf("B must run: %+v", outcome)
	}
	if got := store.Snapshot().Tasks[0].Status; got != StatusCompleted {
		t.Fatalf("B status = %q, want completed", got)
	}
}

// TestExecuteNextTaskSkipsDrainedHead pins that a drained task at the head of
// the queue is skipped rather than blocking the next host's task.
func TestExecuteNextTaskSkipsDrainedHead(t *testing.T) {
	store := newTestStore(t)
	stageTask(t, store, "task-a", "node-a")
	stageTask(t, store, "task-b", "node-b")

	outcome, err := store.ExecuteNextTask(context.Background(), queueOptions(t, maintenanceSettingsWith([]maintenance.Window{activeWindow("node-a")})))
	if err != nil {
		t.Fatalf("ExecuteNextTask: %v", err)
	}
	if outcome.Result == nil || outcome.RemainingCount != 1 {
		t.Fatalf("B must run and A remain: %+v", outcome)
	}
	tasks := store.Snapshot().Tasks
	if tasks[0].ID != "task-a" || tasks[0].Status != StatusStaged {
		t.Fatalf("A must stay staged: %+v", tasks[0])
	}
	if tasks[1].ID != "task-b" || tasks[1].Status != StatusCompleted {
		t.Fatalf("B must have run: %+v", tasks[1])
	}
}

// TestExecuteNextTaskInactiveWindowsDoNotHold pins the half-open interval from
// the queue's side: an expired or a future window leaves the host runnable.
func TestExecuteNextTaskInactiveWindowsDoNotHold(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name   string
		window maintenance.Window
	}{
		{"expired", windowBetween("node-a", now.Add(-2*time.Hour), now.Add(-time.Hour))},
		{"future", windowBetween("node-a", now.Add(time.Hour), now.Add(2*time.Hour))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newTestStore(t)
			stageTask(t, store, "task-a", "node-a")

			outcome, err := store.ExecuteNextTask(context.Background(), queueOptions(t, maintenanceSettingsWith([]maintenance.Window{tc.window})))
			if err != nil {
				t.Fatalf("ExecuteNextTask: %v", err)
			}
			if outcome.Result == nil || !outcome.Result.Success {
				t.Fatalf("A must run with an inactive window: %+v", outcome)
			}
		})
	}
}

// TestExecuteNextTaskExplicitTaskOverridesDrain pins the documented manual
// override: naming the drained task runs it anyway.
func TestExecuteNextTaskExplicitTaskOverridesDrain(t *testing.T) {
	store := newTestStore(t)
	stageTask(t, store, "task-a", "node-a")

	opts := queueOptions(t, maintenanceSettingsWith([]maintenance.Window{activeWindow("node-a")}))
	opts.TaskID = "task-a"
	outcome, err := store.ExecuteNextTask(context.Background(), opts)
	if err != nil {
		t.Fatalf("ExecuteNextTask: %v", err)
	}
	if outcome.Result == nil || !outcome.Result.Success {
		t.Fatalf("explicit execution must override the hold: %+v", outcome)
	}
	if got := store.Snapshot().Tasks[0].Status; got != StatusCompleted {
		t.Fatalf("A status = %q, want completed", got)
	}
}

// TestExecuteNextTaskNilMaintenanceRuns pins that without a maintenance store
// nothing is held.
func TestExecuteNextTaskNilMaintenanceRuns(t *testing.T) {
	store := newTestStore(t)
	stageTask(t, store, "task-a", "node-a")

	outcome, err := store.ExecuteNextTask(context.Background(), queueOptions(t, nil))
	if err != nil {
		t.Fatalf("ExecuteNextTask: %v", err)
	}
	if outcome.Result == nil || !outcome.Result.Success {
		t.Fatalf("A must run without a maintenance store: %+v", outcome)
	}
}

// TestExecuteNextTaskMaintenanceLoadErrorDegrades pins that an unreadable
// settings store never blocks the queue and never fails the run.
func TestExecuteNextTaskMaintenanceLoadErrorDegrades(t *testing.T) {
	store := newTestStore(t)
	stageTask(t, store, "task-a", "node-a")

	broken := &fakeMaintenanceSettings{loadErr: errors.New("settings db gone")}
	outcome, err := store.ExecuteNextTask(context.Background(), queueOptions(t, broken))
	if err != nil {
		t.Fatalf("a maintenance read error must not fail the queue: %v", err)
	}
	if outcome.Result == nil || !outcome.Result.Success {
		t.Fatalf("A must run when the windows cannot be read: %+v", outcome)
	}
}

// TestExecuteNextTaskMalformedMaintenanceValue pins the tolerant decode: a
// malformed stored value means no drain, not a blocked queue.
func TestExecuteNextTaskMalformedMaintenanceValue(t *testing.T) {
	store := newTestStore(t)
	stageTask(t, store, "task-a", "node-a")

	malformed := &fakeMaintenanceSettings{values: map[string]map[string]any{
		"maintenance": {"windows": "not-a-window-list"},
	}}
	outcome, err := store.ExecuteNextTask(context.Background(), queueOptions(t, malformed))
	if err != nil {
		t.Fatalf("ExecuteNextTask: %v", err)
	}
	if outcome.Result == nil || !outcome.Result.Success {
		t.Fatalf("A must run with a malformed stored value: %+v", outcome)
	}
}

// TestExecuteNextTaskHoldsByHostRoute pins that the route alone is enough to
// attribute a task: an empty node id/name still holds when the route is drained.
func TestExecuteNextTaskHoldsByHostRoute(t *testing.T) {
	store := newTestStore(t)
	stageTask(t, store, "task-route", "node-route")
	store.mu.Lock()
	store.tasks[0].TargetNodeID = ""
	store.tasks[0].TargetNodeName = ""
	store.mu.Unlock()

	outcome, err := store.ExecuteNextTask(context.Background(), queueOptions(t, maintenanceSettingsWith([]maintenance.Window{activeWindow("node-route")})))
	if err != nil {
		t.Fatalf("ExecuteNextTask: %v", err)
	}
	if outcome.Result != nil {
		t.Fatalf("a route-only task for a drained host must be held: %+v", outcome.Result)
	}
	if got := store.Snapshot().Tasks[0].Status; got != StatusStaged {
		t.Fatalf("status = %q, want staged", got)
	}
}

// TestExecuteNextTaskHoldsEveryHostOfWindows pins that two windows hold both
// hosts' tasks, one run at a time.
func TestExecuteNextTaskHoldsEveryHostOfWindows(t *testing.T) {
	store := newTestStore(t)
	stageTask(t, store, "task-a", "node-a")
	stageTask(t, store, "task-b", "node-b")

	opts := queueOptions(t, maintenanceSettingsWith([]maintenance.Window{activeWindow("node-a"), activeWindow("node-b")}))
	for i := 0; i < 2; i++ {
		outcome, err := store.ExecuteNextTask(context.Background(), opts)
		if err != nil {
			t.Fatalf("ExecuteNextTask #%d: %v", i, err)
		}
		if outcome.Result != nil || outcome.RemainingCount != 2 {
			t.Fatalf("run #%d = %+v, want both held", i, outcome)
		}
	}
	for _, task := range store.Snapshot().Tasks {
		if task.Status != StatusStaged {
			t.Fatalf("task %s = %q, want staged", task.ID, task.Status)
		}
	}
}

// TestTaskDrained pins the predicate itself: any non-empty identity field
// matches, and a task with no identity fields is never drained.
func TestTaskDrained(t *testing.T) {
	drained := map[string]bool{"node-a": true, "all": true}
	cases := []struct {
		name string
		task Task
		want bool
	}{
		{"node id", Task{TargetNodeID: "node-a"}, true},
		{"node name", Task{TargetNodeName: "node-a"}, true},
		{"host route", Task{TargetHostRoute: "node-a"}, true},
		{"other host", Task{TargetNodeID: "node-b", TargetNodeName: "b", TargetHostRoute: "10.0.0.5"}, false},
		{"no identity", Task{}, false},
		{"empty fields never match", Task{TargetNodeID: "", TargetNodeName: "", TargetHostRoute: ""}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := taskDrained(tc.task, drained); got != tc.want {
				t.Fatalf("taskDrained(%+v) = %v, want %v", tc.task, got, tc.want)
			}
		})
	}
}

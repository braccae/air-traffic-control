package ansqueue

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDeriveOutcomeSkipsMalformedCallbackEntries covers every defensive
// type-assertion arm: a callback JSON document whose stats/plays/tasks/hosts
// entries are not the expected object shapes must be skipped, not panic.
func TestDeriveOutcomeSkipsMalformedCallbackEntries(t *testing.T) {
	output := map[string]any{
		"stats": map[string]any{
			"node-a": "not-a-stat-object",
		},
		"plays": []any{
			"not-a-play",
			map[string]any{"tasks": "not-a-task-list"},
			map[string]any{"tasks": []any{
				"not-a-task",
				map[string]any{"hosts": "not-a-host-map"},
			}},
		},
	}
	changed, failed, errText := deriveOutcome(output, 0, "")
	if changed || failed || errText != "" {
		t.Fatalf("deriveOutcome = (%v, %v, %q), want zero values", changed, failed, errText)
	}
}

// TestParseAnsibleJSONStdoutScanErrors covers the brace-scan failure arms: an
// invalid JSON slice between braces and a document that never closes.
func TestParseAnsibleJSONStdoutScanErrors(t *testing.T) {
	if _, err := ParseAnsibleJSONStdout(`{"plays": [}`); err == nil ||
		!strings.HasPrefix(err.Error(), "Failed to parse Ansible JSON output:") {
		t.Fatalf("invalid slice err = %v", err)
	}

	if _, err := ParseAnsibleJSONStdout(`{"plays": [`); err == nil ||
		err.Error() != "Failed to parse Ansible JSON output" {
		t.Fatalf("unterminated object err = %v", err)
	}
}

// TestExecuteNextTaskReportsRunError covers the ExecuteTaskOneByOne error arm:
// a broken work directory must surface as a failed, halted outcome.
func TestExecuteNextTaskReportsRunError(t *testing.T) {
	store := newTestStore(t)
	task := minimalTask()
	task.ID = "task-run-error"
	if _, err := store.Enqueue(task); err != nil {
		t.Fatal(err)
	}

	workdir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workdir, "ansible"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	outcome, err := store.ExecuteNextTask(context.Background(), Options{WorkDir: workdir, Exec: successExec()})
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Result == nil || !outcome.Result.Failed || !outcome.HaltedOnError {
		t.Fatalf("outcome = %+v", outcome)
	}
	if !strings.Contains(outcome.Result.Error, "create playbooks dir") {
		t.Fatalf("error = %q", outcome.Result.Error)
	}
}

// TestExecuteNextTaskFallsBackToGenericError covers the empty-error fallback: a
// stats-only failure has no message, so the runner supplies one.
func TestExecuteNextTaskFallsBackToGenericError(t *testing.T) {
	store := newTestStore(t)
	task := minimalTask()
	task.ID = "task-generic-error"
	if _, err := store.Enqueue(task); err != nil {
		t.Fatal(err)
	}

	outcome, err := store.ExecuteNextTask(context.Background(), Options{
		WorkDir: t.TempDir(),
		Exec: staticExec(ExecResult{
			Stdout:   `{"plays":[],"stats":{"node-a":{"failures":1}}}`,
			ExitCode: 0,
		}, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Result == nil || outcome.Result.Error != "Ansible task execution failed" || !outcome.HaltedOnError {
		t.Fatalf("outcome = %+v", outcome)
	}
}

// TestExecuteNextTaskRecordsFailure covers the TaskStore and Broadcast hooks on
// the failure path.
func TestExecuteNextTaskRecordsFailure(t *testing.T) {
	store := newTestStore(t)
	task := minimalTask()
	task.ID = "task-failure-hooks"
	if _, err := store.Enqueue(task); err != nil {
		t.Fatal(err)
	}

	recorder := &recordingTaskStore{}
	var events []map[string]any
	outcome, err := store.ExecuteNextTask(context.Background(), Options{
		WorkDir:   t.TempDir(),
		Exec:      failureExec(),
		TaskStore: recorder,
		Broadcast: func(e map[string]any) { events = append(events, e) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Result == nil || !outcome.HaltedOnError {
		t.Fatalf("outcome = %+v", outcome)
	}
	if len(recorder.saved) != 2 || recorder.saved[1].Status != "FAILED" {
		t.Fatalf("recorded tasks = %+v", recorder.saved)
	}
	if len(events) != 2 || events[1]["type"] != "task_updated" {
		t.Fatalf("events = %v", events)
	}
}

// TestExecuteNextAlias covers the convenience wrapper.
func TestExecuteNextAlias(t *testing.T) {
	store := newTestStore(t)
	task := minimalTask()
	task.ID = "task-alias"
	if _, err := store.Enqueue(task); err != nil {
		t.Fatal(err)
	}
	outcome, err := store.ExecuteNext(context.Background(), Options{WorkDir: t.TempDir(), Exec: successExec()})
	if err != nil || outcome.Result == nil || !outcome.Result.Success {
		t.Fatalf("ExecuteNext = %+v, %v", outcome, err)
	}
}

// TestBecomeMethodForConnectionOverride covers the per-task connection
// become-method precedence.
func TestBecomeMethodForConnectionOverride(t *testing.T) {
	task := Task{Connection: &Connection{BecomeMethod: " run0 "}, BecomeMethod: "sudo"}
	if got := becomeMethodFor(task); got != "community.general.run0" {
		t.Fatalf("becomeMethodFor = %q, want community.general.run0", got)
	}
	if got := becomeMethodFor(Task{BecomeMethod: "doas"}); got != "doas" {
		t.Fatalf("becomeMethodFor fallback = %q, want doas", got)
	}
}

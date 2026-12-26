package ansqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type stubChecker struct {
	fn    func(ctx context.Context, task Task) error
	calls int
}

func (s *stubChecker) CheckTaskApproval(ctx context.Context, task Task) error {
	s.calls++
	return s.fn(ctx, task)
}

type noopInvalidator struct{ calls int }

func (n *noopInvalidator) InvalidateForTask(Task) error { n.calls++; return nil }

func TestApprovalGateNilAndPassingExecute(t *testing.T) {
	store := newTestStore(t)
	t1, t2 := minimalTask(), minimalTask()
	t1.ID, t2.ID = "task-nil-checker", "task-pass-checker"
	for _, task := range []Task{t1, t2} {
		if _, err := store.Enqueue(task); err != nil {
			t.Fatal(err)
		}
	}
	inv := &noopInvalidator{}
	outcome, err := store.ExecuteNextTask(context.Background(), Options{WorkDir: t.TempDir(), Exec: successExec(), Invalidator: inv})
	if err != nil || outcome.HaltedOnError || outcome.Result == nil || !outcome.Result.Success {
		t.Fatalf("nil checker outcome=%+v err=%v", outcome, err)
	}
	checker := &stubChecker{fn: func(context.Context, Task) error { return nil }}
	outcome, err = store.ExecuteNextTask(context.Background(), Options{WorkDir: t.TempDir(), Exec: successExec(), ApprovalChecker: checker, Invalidator: inv})
	if err != nil || outcome.HaltedOnError || outcome.Result == nil || !outcome.Result.Success || checker.calls != 1 {
		t.Fatalf("passing checker outcome=%+v err=%v calls=%d", outcome, err, checker.calls)
	}
	if inv.calls != 2 {
		t.Fatalf("invalidator calls = %d, want 2", inv.calls)
	}
}

func TestApprovalGateBlocksAndRestoresTask(t *testing.T) {
	store := newTestStore(t)
	task := minimalTask()
	task.ID = "task-blocked"
	task.ExecutedAt = 12345
	task.RiskLevel = "high"
	if _, err := store.Enqueue(task); err != nil {
		t.Fatal(err)
	}
	execCalls := 0
	inv := &noopInvalidator{}
	checker := &stubChecker{fn: func(context.Context, Task) error {
		return fmt.Errorf("%w: missing approval", ErrApprovalRequired)
	}}
	// Explicit TaskID must never bypass ApprovalChecker.
	outcome, err := store.ExecuteNextTask(context.Background(), Options{
		WorkDir: t.TempDir(),
		TaskID:  task.ID,
		Exec: func(context.Context, string, []string, ExecOptions) (ExecResult, error) {
			execCalls++
			return ExecResult{}, nil
		},
		ApprovalChecker: checker,
		Invalidator:     inv,
	})
	if !errors.Is(err, ErrApprovalRequired) {
		t.Fatalf("err = %v, want ErrApprovalRequired", err)
	}
	if !outcome.HaltedOnError || outcome.RemainingCount != 1 || outcome.Result != nil {
		t.Fatalf("outcome = %+v", outcome)
	}
	if checker.calls != 1 || execCalls != 0 || inv.calls != 0 {
		t.Fatalf("checker=%d exec=%d inv=%d", checker.calls, execCalls, inv.calls)
	}
	snap := store.Snapshot()
	if snap.IsRunning || len(snap.Tasks) != 1 || snap.Tasks[0].Status != StatusStaged || snap.Tasks[0].ExecutedAt != 12345 {
		t.Fatalf("snapshot = %+v", snap)
	}
	var dbStatus, dbJSON string
	if err := store.DB().QueryRow(`SELECT status, task_json FROM ansible_queue_tasks WHERE id = ?`, task.ID).Scan(&dbStatus, &dbJSON); err != nil {
		t.Fatal(err)
	}
	var persisted Task
	if err := json.Unmarshal([]byte(dbJSON), &persisted); err != nil {
		t.Fatal(err)
	}
	if dbStatus != string(StatusStaged) || persisted.Status != StatusStaged || persisted.ExecutedAt != 12345 {
		t.Fatalf("persisted status=%q task=%+v", dbStatus, persisted)
	}
	if hist, err := store.ListExecutions(10); err != nil || len(hist) != 0 {
		t.Fatalf("history len=%d err=%v, want 0", len(hist), err)
	}
}

func TestApprovalGateReleaseFailureClearsRunning(t *testing.T) {
	store := newTestStore(t)
	task := minimalTask()
	task.ID = "task-release-fail"
	if _, err := store.Enqueue(task); err != nil {
		t.Fatal(err)
	}
	checker := &stubChecker{fn: func(context.Context, Task) error {
		_ = store.DB().Close()
		return fmt.Errorf("%w: blocked", ErrApprovalRequired)
	}}
	outcome, err := store.ExecuteNextTask(context.Background(), Options{WorkDir: t.TempDir(), Exec: successExec(), ApprovalChecker: checker})
	if !errors.Is(err, ErrApprovalRequired) || !strings.Contains(err.Error(), "restore task") {
		t.Fatalf("err = %v, want joined approval + restore error", err)
	}
	if !outcome.HaltedOnError || store.Snapshot().IsRunning {
		t.Fatalf("outcome=%+v isRunning=%v", outcome, store.Snapshot().IsRunning)
	}

	// Removing the task mid-check is also safe and clears isRunning.
	store2 := newTestStore(t)
	task2 := minimalTask()
	task2.ID = "task-removed"
	if _, err := store2.Enqueue(task2); err != nil {
		t.Fatal(err)
	}
	_, err = store2.ExecuteNextTask(context.Background(), Options{
		WorkDir: t.TempDir(),
		Exec:    successExec(),
		ApprovalChecker: &stubChecker{fn: func(context.Context, Task) error {
			_, _ = store2.Remove(task2.ID)
			return fmt.Errorf("%w: blocked", ErrApprovalRequired)
		}},
	})
	if !errors.Is(err, ErrApprovalRequired) || store2.Snapshot().IsRunning {
		t.Fatalf("removed err=%v isRunning=%v", err, store2.Snapshot().IsRunning)
	}
}

func TestAPIExecuteApprovalStatusMapping(t *testing.T) {
	cases := []struct {
		name       string
		checkErr   error
		wantStatus int
		wantHalted bool
	}{
		{"approval required", fmt.Errorf("%w: needs approval", ErrApprovalRequired), http.StatusConflict, true},
		{"other error", errors.New("checker boom"), http.StatusInternalServerError, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newTestStore(t)
			task := minimalTask()
			task.ID = "task-api-gate"
			if _, err := store.Enqueue(task); err != nil {
				t.Fatal(err)
			}
			api, err := NewAPI(APIOptions{
				Store: store,
				RunOptions: Options{
					WorkDir:         t.TempDir(),
					Exec:            successExec(),
					ApprovalChecker: &stubChecker{fn: func(context.Context, Task) error { return tc.checkErr }},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			mux := http.NewServeMux()
			api.Register(mux)
			srv := httptest.NewServer(mux)
			defer srv.Close()

			resp, body := doRequest(t, srv, http.MethodPost, "/api/queue/execute", `{}`)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status=%d want=%d body=%v", resp.StatusCode, tc.wantStatus, body)
			}
			if body["success"] != false || body["haltedOnError"] != tc.wantHalted {
				t.Fatalf("body=%v", body)
			}
			if rem, _ := body["remainingCount"].(float64); rem != 1 {
				t.Fatalf("remainingCount=%v, want 1", body["remainingCount"])
			}
		})
	}
}

func TestTaskJSONApprovalFieldsRoundTrip(t *testing.T) {
	task := minimalTask()
	task.RiskLevel = "critical"
	task.ApprovalID = "apr_deadbeef"
	raw, err := MarshalTaskJSON(task)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m["riskLevel"] != "critical" || m["approvalId"] != "apr_deadbeef" {
		t.Fatalf("marshalled fields = %v", m)
	}
	var back Task
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.RiskLevel != "critical" || back.ApprovalID != "apr_deadbeef" || len(back.Extra) != 0 {
		t.Fatalf("round-trip task=%+v extra=%v", back, back.Extra)
	}

	empty := minimalTask()
	rawEmpty, err := MarshalTaskJSON(empty)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawEmpty), `"riskLevel"`) || strings.Contains(string(rawEmpty), `"approvalId"`) {
		t.Fatalf("empty fields should be omitted: %s", rawEmpty)
	}
}

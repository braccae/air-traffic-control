package ansqueue

import (
	"context"
	"strings"
	"testing"
)

const noisyStderr = `/work/data/ansible-venv/lib/python3.13/site-packages/ansible/_internal/_ssh/_ssh_agent.py:17: CryptographyDeprecationWarning: DSA is deprecated and support will be removed in a future release. Use a more modern signature algorithm.
  from cryptography.hazmat.primitives.asymmetric.dsa import (
[WARNING]: Error getting vault password file (default): The vault password file /work/data/.vault-password was not found
[ERROR]: The vault password file /work/data/.vault-password was not found
`

// TestCleanAnsibleError: a Python dependency warning must never lead the
// operator-facing error, and Ansible warning noise before a hard error is
// dropped too.
func TestCleanAnsibleError(t *testing.T) {
	got := cleanAnsibleError(noisyStderr)
	want := "[ERROR]: The vault password file /work/data/.vault-password was not found"
	if got != want {
		t.Fatalf("cleanAnsibleError = %q, want %q", got, want)
	}

	if got := cleanAnsibleError("warning only\n  /x.py:1: DeprecationWarning: old\n"); strings.Contains(got, "DeprecationWarning") {
		t.Errorf("warning survived: %q", got)
	}
	if got := cleanAnsibleError("plain failure\nsecond line"); got != "plain failure\nsecond line" {
		t.Errorf("plain stderr was rewritten: %q", got)
	}
	if got := cleanAnsibleError("   "); got != "" {
		t.Errorf("blank stderr = %q, want empty", got)
	}
}

// TestDeriveOutcomeStripsPythonWarning covers the queue failure path: the
// exit-code fallback error is the real message, not the Cryptography warning.
func TestDeriveOutcomeStripsPythonWarning(t *testing.T) {
	changed, failed, errText := deriveOutcome(map[string]any{"plays": []any{}}, 1, noisyStderr)
	if changed || !failed {
		t.Fatalf("changed/failed = %v/%v", changed, failed)
	}
	if strings.Contains(errText, "CryptographyDeprecationWarning") {
		t.Fatalf("error still starts with the Python warning: %q", errText)
	}
	if errText != "[ERROR]: The vault password file /work/data/.vault-password was not found" {
		t.Fatalf("error = %q", errText)
	}

	// Only a warning means no usable message: fall back to the exit code.
	_, _, errText = deriveOutcome(map[string]any{"plays": []any{}}, 2, "/x.py:1: CryptographyDeprecationWarning: DSA is deprecated\n  from dsa import (\n")
	if errText != formatExitError(2) {
		t.Fatalf("warning-only error = %q", errText)
	}
}

// TestExecuteNextTaskResultCarriesStatus: the execute result exposes the
// terminal queue status instead of a null field.
func TestExecuteNextTaskResultCarriesStatus(t *testing.T) {
	store := newTestStore(t)
	task := minimalTask()
	task.ID = "task-status-fail"
	if _, err := store.Enqueue(task); err != nil {
		t.Fatal(err)
	}
	outcome, err := store.ExecuteNextTask(context.Background(), Options{WorkDir: t.TempDir(), Exec: failureExec()})
	if err != nil {
		t.Fatalf("ExecuteNextTask: %v", err)
	}
	if outcome.Result == nil || outcome.Result.Status != StatusFailed {
		t.Fatalf("result status = %+v, want failed", outcome.Result)
	}

	okTask := minimalTask()
	okTask.ID = "task-status-ok"
	if _, err := store.Enqueue(okTask); err != nil {
		t.Fatal(err)
	}
	outcome, err = store.ExecuteNextTask(context.Background(), Options{WorkDir: t.TempDir(), Exec: successExec()})
	if err != nil {
		t.Fatalf("ExecuteNextTask: %v", err)
	}
	if outcome.Result == nil || outcome.Result.Status != StatusCompleted {
		t.Fatalf("result status = %+v, want completed", outcome.Result)
	}
}

package ansibleapi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// rlimitRestoringContext hands Run a context whose Done restores the process
// file-descriptor budget. It is the deterministic seam that lets
// PlaybookRunnerState.Run's CombinedOutput fallback spawn a process: the
// fallback only runs after cmd.StdoutPipe failed on EMFILE, and exec.Cmd.Start
// consults ctx.Done() in its pre-start select (os/exec exec.go) before it
// creates the stdout pipe for CombinedOutput. Restoring the limit from Done
// therefore frees exactly the window needed for the fallback to succeed.
type rlimitRestoringContext struct {
	context.Context
	done    chan struct{}
	restore func()
	once    sync.Once
}

func (c *rlimitRestoringContext) Done() <-chan struct{} {
	c.once.Do(c.restore)
	return c.done
}

// TestPlaybookRunnerFallbackSuccessArms covers the successful half of the
// CombinedOutput fallback in PlaybookRunnerState.Run (playbooks.go:498-499,
// 502-503, 511-512, 513-514 and 515-516):
//
//   - 498-499: non-blank stdout lines are appended to the log slice.
//   - 502-503: more than 300 log lines are truncated from the front.
//   - 511-512 / 513-514: a successful check-mode run reports the dry-run ETA.
//   - 511-512 / 515-516: a successful normal run reports the completion ETA.
//
// The fallback is only entered when exec.Cmd.StdoutPipe fails, which on Linux
// is forced by exhausting RLIMIT_NOFILE; the context above restores the limit
// before CombinedOutput starts the process.
func TestPlaybookRunnerFallbackSuccessArms(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	if _, err := CreatePlaybook(env.playbooksDir, "fallback-success.yml", "---\n- hosts: all\n"); err != nil {
		t.Fatalf("CreatePlaybook: %v", err)
	}
	// Warm the SQLite pool while file descriptors are still available so the
	// runner's SaveTask calls reuse an open connection instead of needing one.
	if _, err := env.store.GetTask("warmup"); err != nil {
		t.Fatalf("warm up the SQLite pool: %v", err)
	}

	binDir := t.TempDir()
	script := "#!/bin/sh\ni=0\nwhile [ $i -lt 310 ]; do\n  echo \"line $i\"\n  i=$((i+1))\ndone\n"
	if err := os.WriteFile(filepath.Join(binDir, "ansible-playbook"), []byte(script), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("ANSIBLE_VENV_PATH", t.TempDir())

	for _, tc := range []struct {
		name      string
		checkMode bool
		wantEta   string
	}{
		{"check mode", true, "Completed dry-run (0 failed)"},
		{"normal mode", false, "Completed successfully"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var original syscall.Rlimit
			if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &original); err != nil {
				t.Fatalf("Getrlimit: %v", err)
			}
			exhausted := original
			exhausted.Cur = 0
			if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &exhausted); err != nil {
				t.Fatalf("Setrlimit: %v", err)
			}
			var once sync.Once
			restore := func() {
				once.Do(func() { _ = syscall.Setrlimit(syscall.RLIMIT_NOFILE, &original) })
			}
			defer restore()

			ctx := &rlimitRestoringContext{
				Context: context.Background(),
				done:    make(chan struct{}),
				restore: restore,
			}
			events := make(chan map[string]any, 32)
			runner := NewPlaybookRunner(env.tempDir, env.store, func(ev map[string]any) {
				select {
				case events <- ev:
				default:
				}
			})
			runner.playbooksDir = env.playbooksDir

			taskID, _, err := runner.Run(ctx, RunRequest{Playbook: "fallback-success.yml", CheckMode: tc.checkMode})
			if err != nil {
				restore()
				t.Fatalf("Run: %v", err)
			}

			var final map[string]any
			timeout := time.After(10 * time.Second)
		wait:
			for {
				select {
				case ev := <-events:
					if ev["type"] == "playbook_log" {
						final = ev
						break wait
					}
				case <-timeout:
					restore()
					t.Fatal("the fallback never broadcast playbook_log")
				}
			}
			restore()

			if final["status"] != "OK" {
				t.Errorf("fallback status = %v, want OK", final["status"])
			}
			if final["progressEta"] != tc.wantEta {
				t.Errorf("fallback progressEta = %v, want %q", final["progressEta"], tc.wantEta)
			}
			if out, _ := final["output"].(string); !strings.Contains(out, "line 309") {
				t.Errorf("fallback output does not contain the last script line: %q", out)
			}

			task, err := env.store.GetTask(taskID)
			if err != nil || task == nil {
				t.Fatalf("GetTask(%s) = %+v, %v", taskID, task, err)
			}
			var logs []string
			if err := json.Unmarshal(task.Logs, &logs); err != nil {
				t.Fatalf("Unmarshal logs: %v", err)
			}
			// 1 start line + 310 script lines, capped at the 300-line bound.
			if len(logs) != 300 {
				t.Errorf("logs kept %d lines, want the 300-line bound", len(logs))
			}
			if last := logs[len(logs)-1]; last != "line 309" {
				t.Errorf("last log line = %q, want line 309", last)
			}
			for i, line := range logs {
				if strings.TrimSpace(line) == "" {
					t.Errorf("log line %d is blank; blank lines must be skipped", i)
				}
			}
		})
	}
}

// Remaining zero blocks in the package profile and why no input reaches them.
// Re-taken under the main build lock; line numbers are from
// /tmp/opencode/pkg-ansibleapi-subq-1645.cover on origin/main (2647bb1).
//
//   - api.go:191 (case int in the forks switch) and api.go:209 (case int in
//     the timeout switch): rawSettings comes from json.Decoder into
//     map[string]any, and encoding/json decodes every JSON number as float64.
//     The handler is only registered on the HTTP mux, so no caller can pass a
//     Go int; the float64 case always wins for numbers and default rejects
//     everything else.
//   - api.go:547-553 (SetDisabled error), api.go:1338-1340 (SetDisabled error),
//     api.go:1430-1432 (Unpin error) and api.go:1459-1461 (SetAutoUpdate
//     error): *collections.Manager.SetDisabled, Unpin and SetAutoUpdate always
//     return nil (collections/state.go), and saveStateLocked only logs a
//     persistence failure. API.collectionManager() returns the concrete
//     manager, not an interface, so there is nothing to substitute.
//   - modules.go:255-256 (GetAnsibleModuleSpec deadline) and
//     playbooks.go:320-321 (CheckPlaybookSyntax deadline): both follow
//     runBoundedCombined(mediumCommandTimeout, ...), a 60s const with no seam
//     (bounded_exec.go). Forcing the deadline would make the suite wait a
//     full minute, so the arm is left to the annotated error path below it.

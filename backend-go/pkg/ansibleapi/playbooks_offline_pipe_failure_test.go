package ansibleapi

import (
	"context"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestPlaybookRunnerRunFallsBackWhenStdoutPipeFails forces exec.Cmd.StdoutPipe
// to fail by exhausting the process file-descriptor budget, so Run takes its
// CombinedOutput fallback. The fallback must still record a FAILED task and
// broadcast the final playbook_log even though no process could be spawned.
//
// The limit is process-wide, so it is lowered for the shortest possible
// window and restored before any assertion that can fail.
func TestPlaybookRunnerRunFallsBackWhenStdoutPipeFails(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	if _, err := CreatePlaybook(env.playbooksDir, "pipe-failure.yml", "---\n- hosts: all\n"); err != nil {
		t.Fatalf("CreatePlaybook: %v", err)
	}
	// Warm the SQLite pool so the fallback's SaveTask reuses an open
	// connection instead of needing a file descriptor it cannot get.
	if _, err := env.store.GetTask("warmup"); err != nil {
		t.Fatalf("warm up the SQLite pool: %v", err)
	}

	var original syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &original); err != nil {
		t.Fatalf("Getrlimit: %v", err)
	}
	exhausted := original
	exhausted.Cur = 0
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &exhausted); err != nil {
		t.Fatalf("Setrlimit: %v", err)
	}
	restored := false
	restore := func() {
		if restored {
			return
		}
		restored = true
		if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &original); err != nil {
			t.Errorf("restore RLIMIT_NOFILE: %v", err)
		}
	}
	defer restore()

	done := make(chan struct{}, 1)
	runner := NewPlaybookRunner(env.tempDir, env.store, func(ev map[string]any) {
		env.events.broadcast(ev)
		if ev["type"] == "playbook_log" {
			select {
			case done <- struct{}{}:
			default:
			}
		}
	})
	runner.playbooksDir = env.playbooksDir

	if _, _, err := runner.Run(context.Background(), RunRequest{Playbook: "pipe-failure.yml"}); err != nil {
		restore()
		t.Fatalf("Run: %v", err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		restore()
		t.Fatal("the fallback never broadcast playbook_log")
	}
	restore()

	var status, progressEta string
	for _, ev := range env.events.snapshot() {
		if ev["type"] != "playbook_log" {
			continue
		}
		status, _ = ev["status"].(string)
		progressEta, _ = ev["progressEta"].(string)
	}
	if status != "FAILED" {
		t.Errorf("fallback status = %q, want FAILED", status)
	}
	if !strings.HasPrefix(progressEta, "Failed") {
		t.Errorf("fallback progressEta = %q, want a Failed prefix", progressEta)
	}
}

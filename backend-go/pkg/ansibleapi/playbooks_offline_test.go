package ansibleapi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

// TestPlaybookCRUDErrorPaths covers the filesystem failures of the playbook
// helpers: unsafe names, a file where the directory belongs, dangling symlinks,
// a directory posing as a playbook and a non-empty directory on delete.
func TestPlaybookCRUDErrorPaths(t *testing.T) {
	dir := t.TempDir()

	if _, err := ReadPlaybook(dir, "../bad.yml"); err == nil {
		t.Error("ReadPlaybook accepted a traversal name")
	}

	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := CreatePlaybook(filepath.Join(blocker, "sub"), "new.yml", "x"); err == nil {
		t.Error("CreatePlaybook succeeded when MkdirAll must fail")
	}

	linkDir := t.TempDir()
	if err := os.Symlink(filepath.Join(linkDir, "missing", "target"), filepath.Join(linkDir, "link.yml")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if _, err := CreatePlaybook(linkDir, "link.yml", "x"); err == nil {
		t.Error("CreatePlaybook succeeded through a dangling symlink")
	}

	if _, err := UpdatePlaybook(dir, "../bad.yml", "x"); err == nil {
		t.Error("UpdatePlaybook accepted a traversal name")
	}
	if err := os.MkdirAll(filepath.Join(dir, "as-dir.yml"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if _, err := UpdatePlaybook(dir, "as-dir.yml", "x"); err == nil {
		t.Error("UpdatePlaybook wrote over a directory")
	}

	if _, err := DeletePlaybook(dir, "../bad.yml"); err == nil {
		t.Error("DeletePlaybook accepted a traversal name")
	}
	if err := os.MkdirAll(filepath.Join(dir, "non-empty.yml", "child"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if _, err := DeletePlaybook(dir, "non-empty.yml"); err == nil {
		t.Error("DeletePlaybook removed a non-empty directory")
	}
}

// TestCheckPlaybookSyntaxOfflineBranches covers the temp-file creation error
// and the PATH fallback when the managed venv has no ansible-playbook.
func TestCheckPlaybookSyntaxOfflineBranches(t *testing.T) {
	repo := t.TempDir()
	t.Setenv("ANSIBLE_VENV_PATH", t.TempDir())
	t.Setenv("PATH", t.TempDir())

	if _, err := CheckPlaybookSyntax(repo, filepath.Join(repo, "missing"), "site.yml", "---\n"); err == nil || !strings.Contains(err.Error(), "temp file") {
		t.Fatalf("CheckPlaybookSyntax() error = %v, want the temp-file error", err)
	}

	playbooksDir := t.TempDir()
	pathDir := t.TempDir()
	script := "#!/bin/sh\necho \"syntax ok from path\"\n"
	if err := os.WriteFile(filepath.Join(pathDir, "ansible-playbook"), []byte(script), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	t.Setenv("PATH", pathDir)

	out, err := CheckPlaybookSyntax(repo, playbooksDir, "site.yml", "")
	if err != nil || !strings.Contains(out, "syntax ok from path") {
		t.Fatalf("CheckPlaybookSyntax() = %q, %v; want the PATH fallback output", out, err)
	}
}

// TestPlaybookRunnerRunFallbackBranches drives Run with no configured
// playbooks dir, no venv binary, an existing callback plugin dir, blank output
// lines and more than 500 log lines, ending in check-mode success.
func TestPlaybookRunnerRunFallbackBranches(t *testing.T) {
	env := setupAnsibleTestEnv(t)

	playbooksDir := filepath.Join(env.tempDir, "ansible", "playbooks")
	if err := os.MkdirAll(playbooksDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if _, err := CreatePlaybook(playbooksDir, "fallback.yml", "---\n- hosts: all\n"); err != nil {
		t.Fatalf("CreatePlaybook: %v", err)
	}
	callbackDir := filepath.Join(env.tempDir, "ansible", "plugins", "callback")
	if err := os.MkdirAll(callbackDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	pathDir := t.TempDir()
	script := `#!/bin/sh
echo ""
echo "PLAY [demo] ***"
echo "TASK [ping] ***"
echo "PLAY RECAP ***"
i=0
while [ $i -lt 510 ]; do
  echo "line $i"
  i=$((i+1))
done
echo "callback=$ANSIBLE_CALLBACK_PLUGINS"
`
	if err := os.WriteFile(filepath.Join(pathDir, "ansible-playbook"), []byte(script), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	t.Setenv("PATH", pathDir)
	t.Setenv("ANSIBLE_VENV_PATH", t.TempDir())

	runner := NewPlaybookRunner(env.tempDir, env.store, env.events.broadcast)
	runner.playbooksDir = "" // exercise the repoRoot fallback

	taskID, _, err := runner.Run(context.Background(), RunRequest{Playbook: "fallback.yml", CheckMode: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	task := waitForTaskStatus(t, env.store, taskID, "OK")
	if task.ProgressEta != "Completed dry-run (0 failed)" {
		t.Errorf("ProgressEta = %q, want the check-mode completion", task.ProgressEta)
	}

	var logs []string
	if err := json.Unmarshal(task.Logs, &logs); err != nil {
		t.Fatalf("Unmarshal logs: %v", err)
	}
	if len(logs) > 500 {
		t.Errorf("logs kept %d lines, want the 500-line bound", len(logs))
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "line 509") {
		t.Error("the newest log lines were trimmed away instead of the oldest")
	}
	if !strings.Contains(joined, "callback="+callbackDir) {
		t.Errorf("ANSIBLE_CALLBACK_PLUGINS was not exported: %s", joined)
	}
}

// TestPlaybookRunnerCancelPersistedTask covers Cancel when the running task is
// already in the store and must be reloaded before being marked cancelled.
func TestPlaybookRunnerCancelPersistedTask(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	runner := NewPlaybookRunner(env.tempDir, env.store, env.events.broadcast)

	const taskID = "task-cancel-persisted"
	if err := env.store.SaveTask(hostcache.Task{
		ID:       taskID,
		Status:   "RUNNING",
		Progress: 10,
		Logs:     json.RawMessage(`[]`),
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	cmd, _, cancel := boundedHelperCommand(time.Minute, "hang")
	defer cancel()
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	runner.processes[taskID] = cmd

	if !runner.Cancel(taskID) {
		t.Fatal("Cancel() = false, want true")
	}
	_ = cmd.Wait()

	task, err := env.store.GetTask(taskID)
	if err != nil || task == nil || task.Status != "FAILED" || task.ProgressEta != "Cancelled by user" {
		t.Fatalf("cancelled task = %+v, %v", task, err)
	}

	// A task that never existed still gets a minimal record from Cancel.
	otherID := "task-cancel-unknown"
	cmd2, _, cancel2 := boundedHelperCommand(time.Minute, "hang")
	defer cancel2()
	if err := cmd2.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	runner.processes[otherID] = cmd2
	if !runner.Cancel(otherID) {
		t.Fatal("Cancel() = false for the second process")
	}
	_ = cmd2.Wait()
	other, err := env.store.GetTask(otherID)
	if err != nil || other == nil || other.ID != otherID || other.Status != "FAILED" {
		t.Fatalf("synthetic cancelled task = %+v, %v", other, err)
	}
}

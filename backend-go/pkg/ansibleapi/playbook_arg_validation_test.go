package ansibleapi

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlaybookRunnerRejectsUnsafeTags(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	runner := NewPlaybookRunner(env.tempDir, env.store, env.events.broadcast)
	runner.playbooksDir = env.playbooksDir
	if _, err := CreatePlaybook(env.playbooksDir, "safe.yml", "---\n- hosts: all\n  tasks: []\n"); err != nil {
		t.Fatalf("CreatePlaybook: %v", err)
	}

	marker := filepath.Join(env.tempDir, "spawned")
	binDir := filepath.Join(env.tempDir, "data", "ansible-venv", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	script := "#!/bin/sh\ntouch '" + marker + "'\necho \"args: $@\"\n"
	if err := os.WriteFile(filepath.Join(binDir, "ansible-playbook"), []byte(script), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("ANSIBLE_VENV_PATH", filepath.Join(env.tempDir, "data", "ansible-venv"))

	for _, bad := range []string{"@/etc/passwd", "a\nb"} {
		if _, _, err := runner.Run(context.Background(), RunRequest{Playbook: "safe.yml", Tags: bad}); err == nil || !strings.Contains(err.Error(), "Invalid tags") {
			t.Errorf("Run(Tags=%q) error = %v, want Invalid tags", bad, err)
		}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("ansible-playbook was spawned for unsafe tags: %v", err)
	}

	id, _, err := runner.Run(context.Background(), RunRequest{Playbook: "safe.yml", Tags: "deploy,!never"})
	if err != nil {
		t.Fatalf("Run with safe tags: %v", err)
	}
	task := waitForTaskStatus(t, env.store, id, "OK")
	var logs []string
	if err := json.Unmarshal(task.Logs, &logs); err != nil {
		t.Fatalf("Unmarshal logs: %v", err)
	}
	if joined := strings.Join(logs, "\n"); !strings.Contains(joined, "--tags deploy,!never") {
		t.Errorf("logs missing safe tag list: %s", joined)
	}
}

func TestPlaybookHandlersRejectUnsafeQueueArgs(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	if _, err := CreatePlaybook(env.playbooksDir, "queued.yml", "---\n- hosts: all\n"); err != nil {
		t.Fatalf("CreatePlaybook: %v", err)
	}

	invalid := []map[string]any{
		{"target": "@/etc/passwd"},
		{"target": "web-01\n--check"},
		{"tags": "@/etc/passwd"},
		{"tags": "a\nb"},
		{"extraVars": "@/etc/passwd"},
		{"extraVars": "a=1\nb=2"},
		{"extraVars": "   "},
	}
	for _, body := range invalid {
		status, res := doJSON(t, env.server, http.MethodPost, "/api/playbooks/queued.yml/queue", body)
		if status != http.StatusBadRequest || res["success"] != false || res["error"] == nil {
			t.Errorf("queue handler %v: status=%d res=%v, want 400 success=false error", body, status, res)
		}

		payload := map[string]any{"mode": "queue"}
		for k, v := range body {
			payload[k] = v
		}
		status, res = doJSON(t, env.server, http.MethodPost, "/api/playbook/run", payload)
		if status != http.StatusBadRequest || res["success"] != false || res["error"] == nil {
			t.Errorf("run queue handler %v: status=%d res=%v, want 400 success=false error", payload, status, res)
		}
	}

	if snap := env.queueStore.Snapshot(); len(snap.Tasks) != 0 {
		t.Fatalf("invalid requests were enqueued: %+v", snap.Tasks)
	}
}

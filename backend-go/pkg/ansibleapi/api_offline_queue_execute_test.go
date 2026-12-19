package ansibleapi

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// TestPlaybookQueueExecutePath drives the synchronous execute branch of the
// queue endpoint: a missing inventory script falls back to none, the queued
// playbook really runs through ansqueue with a stub ansible-playbook, and the
// execution outcome plus the post-run broadcast are returned.
func TestPlaybookQueueExecutePath(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	// ansqueue resolves the playbook under <workdir>/ansible/playbooks, so use
	// that same directory for the handler's existence check.
	playbooksDir := filepath.Join(env.tempDir, "ansible", "playbooks")
	if err := os.MkdirAll(playbooksDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	env.api.playbooksDir = playbooksDir
	if _, err := CreatePlaybook(playbooksDir, "execute-me.yml", "---\n- hosts: all\n  tasks: []\n"); err != nil {
		t.Fatalf("CreatePlaybook: %v", err)
	}

	venv := t.TempDir()
	binDir := filepath.Join(venv, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	script := "#!/bin/sh\nprintf '%s' '{\"plays\":[],\"stats\":{}}'\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "ansible-playbook"), []byte(script), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	t.Setenv("ANSIBLE_VENV_PATH", venv)

	status, res := doJSON(t, env.server, http.MethodPost, "/api/playbooks/execute-me.yml/queue", map[string]any{"execute": true})
	if status != http.StatusOK || res["success"] != true {
		t.Fatalf("execute queue: %d %v", status, res)
	}
	if res["remainingCount"] != float64(0) || res["haltedOnError"] != false {
		t.Errorf("unexpected queue outcome fields: %v", res)
	}
	if result, ok := res["result"].(map[string]any); !ok || result["success"] != true {
		t.Errorf("execution result = %v, want success", res["result"])
	}
	if got := countEvents(env.events, "queue_execution_finished"); got != 1 {
		t.Errorf("queue_execution_finished broadcasts = %d, want 1", got)
	}
}

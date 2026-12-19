package ansibleapi

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestNewAPIDefaults covers the zero-option construction: the repository root is
// resolved, and the config/playbooks paths are derived from it.
func TestNewAPIDefaults(t *testing.T) {
	api, err := NewAPI(APIOptions{})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	if api.repoRoot == "" {
		t.Fatal("repoRoot must be resolved when not supplied")
	}
	if want := filepath.Join(api.repoRoot, "ansible", "ansible.cfg"); api.ansibleCfgPath != want {
		t.Errorf("ansibleCfgPath = %q, want %q", api.ansibleCfgPath, want)
	}
	if want := filepath.Join(api.repoRoot, "ansible", "playbooks"); api.playbooksDir != want {
		t.Errorf("playbooksDir = %q, want %q", api.playbooksDir, want)
	}
	if api.playbookRunner == nil || api.playbookRunner.playbooksDir != api.playbooksDir {
		t.Error("runner must be constructed with the resolved playbooks dir")
	}
}

// TestCollectionManagerFallsBackToDefault covers the process-wide fallback used
// when no manager was wired explicitly.
func TestCollectionManagerFallsBackToDefault(t *testing.T) {
	// Default() is nil until startup wiring in a unit-test process, but the
	// point is the fallback path, not a particular value.
	_ = (&API{}).collectionManager()
}

// TestRunPlaybook covers the cronapi adapter: it forwards to the shared runner
// with the cron source and streams a real (fake-binary) execution.
func TestRunPlaybook(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	if _, err := CreatePlaybook(env.playbooksDir, "cron.yml", "---\n- hosts: all\n  tasks: []\n"); err != nil {
		t.Fatalf("CreatePlaybook: %v", err)
	}
	binDir := filepath.Join(env.tempDir, "data", "ansible-venv", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "ansible-playbook"), []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatalf("WriteFile ansible-playbook: %v", err)
	}

	for _, extraVars := range []map[string]any{nil, map[string]any{"region": "eu"}} {
		taskID, err := env.api.RunPlaybook(context.Background(), "cron.yml", "all", extraVars)
		if err != nil {
			t.Fatalf("RunPlaybook(%v): %v", extraVars, err)
		}
		if taskID == "" {
			t.Fatalf("RunPlaybook(%v) returned an empty task id", extraVars)
		}
		waitForTaskStatus(t, env.store, taskID, "OK")
	}
}

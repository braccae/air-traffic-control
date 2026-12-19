package ansibleapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestPlaybooksHandlerBranches covers the list error, the filename projection,
// the create conflict and the method guard of the collection endpoint.
func TestPlaybooksHandlerBranches(t *testing.T) {
	env := setupAnsibleTestEnv(t)

	// A direct call with a sub-path is delegated to the item handler.
	rec := httptest.NewRecorder()
	env.api.handlePlaybooks(rec, httptest.NewRequest(http.MethodGet, "/api/playbooks/missing.yml", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("delegated item status = %d, want 404", rec.Code)
	}

	// A file where the directory is expected makes ReadDir fail.
	notADir := filepath.Join(env.tempDir, "not-a-dir")
	if err := os.WriteFile(notADir, []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	origDir := env.api.playbooksDir
	env.api.playbooksDir = notADir
	if status, _ := doJSON(t, env.server, http.MethodGet, "/api/playbooks", nil); status != http.StatusInternalServerError {
		t.Fatalf("list with an unreadable dir status = %d, want 500", status)
	}
	env.api.playbooksDir = origDir

	if _, err := CreatePlaybook(env.playbooksDir, "listed.yml", "---\n- hosts: all\n"); err != nil {
		t.Fatalf("CreatePlaybook: %v", err)
	}
	status, res := doJSON(t, env.server, http.MethodGet, "/api/playbooks", nil)
	if status != http.StatusOK {
		t.Fatalf("list status = %d", status)
	}
	files, _ := res["playbooks"].([]any)
	if len(files) != 1 || files[0] != "listed.yml" {
		t.Fatalf("playbooks = %v, want [listed.yml]", files)
	}

	if status, _ := doJSON(t, env.server, http.MethodPost, "/api/playbooks", "{bad"); status != http.StatusBadRequest {
		t.Fatalf("malformed create body status = %d, want 400", status)
	}
	if status, _ := doJSON(t, env.server, http.MethodPost, "/api/playbooks", map[string]any{"name": "listed.yml"}); status != http.StatusConflict {
		t.Fatalf("duplicate create status = %d, want 409", status)
	}
	if status, _ := doJSON(t, env.server, http.MethodPut, "/api/playbooks", nil); status != http.StatusMethodNotAllowed {
		t.Fatalf("PUT collection status = %d, want 405", status)
	}
}

// TestPlaybookItemBranches covers invalid names, malformed updates and the
// not-found status for update/delete.
func TestPlaybookItemBranches(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	if _, err := CreatePlaybook(env.playbooksDir, "item.yml", "---\n- hosts: all\n"); err != nil {
		t.Fatalf("CreatePlaybook: %v", err)
	}

	if status, _ := doJSON(t, env.server, http.MethodGet, "/api/playbooks/bad%20name.yml", nil); status != http.StatusBadRequest {
		t.Fatalf("invalid name status = %d, want 400", status)
	}
	if status, _ := doJSON(t, env.server, http.MethodPut, "/api/playbooks/item.yml", "{bad"); status != http.StatusBadRequest {
		t.Fatalf("malformed update body status = %d, want 400", status)
	}
	if status, _ := doJSON(t, env.server, http.MethodPut, "/api/playbooks/missing.yml", map[string]any{"content": "x"}); status != http.StatusNotFound {
		t.Fatalf("update missing status = %d, want 404", status)
	}
	if status, _ := doJSON(t, env.server, http.MethodDelete, "/api/playbooks/missing.yml", nil); status != http.StatusNotFound {
		t.Fatalf("delete missing status = %d, want 404", status)
	}
	if status, _ := doJSON(t, env.server, http.MethodPatch, "/api/playbooks/item.yml", nil); status != http.StatusMethodNotAllowed {
		t.Fatalf("PATCH item status = %d, want 405", status)
	}
}

// TestPlaybookParseAndSyntaxBranches covers the guards, the default playbook
// name and a failing syntax check.
func TestPlaybookParseAndSyntaxBranches(t *testing.T) {
	env := setupAnsibleTestEnv(t)

	if status, _ := doJSON(t, env.server, http.MethodGet, "/api/playbooks/parse", nil); status != http.StatusMethodNotAllowed {
		t.Fatalf("GET parse status = %d, want 405", status)
	}
	if status, _ := doJSON(t, env.server, http.MethodPost, "/api/playbooks/parse", "{bad"); status != http.StatusBadRequest {
		t.Fatalf("malformed parse body status = %d, want 400", status)
	}
	if status, _ := doJSON(t, env.server, http.MethodGet, "/api/playbook/syntax-check", nil); status != http.StatusMethodNotAllowed {
		t.Fatalf("GET syntax-check status = %d, want 405", status)
	}
	if status, _ := doJSON(t, env.server, http.MethodPost, "/api/playbook/syntax-check", map[string]any{"playbook": "../evil.yml"}); status != http.StatusBadRequest {
		t.Fatalf("invalid syntax-check name status = %d, want 400", status)
	}

	// No ansible-playbook anywhere: the default site.yml name is still applied
	// and the missing binary becomes a 400.
	t.Setenv("PATH", t.TempDir())
	t.Setenv("ANSIBLE_VENV_PATH", t.TempDir())
	if status, _ := doJSON(t, env.server, http.MethodPost, "/api/playbook/syntax-check", map[string]any{}); status != http.StatusBadRequest {
		t.Fatalf("syntax-check without a binary status = %d, want 400", status)
	}

	// A failing ansible-playbook surfaces its output as a 400.
	venv := t.TempDir()
	t.Setenv("ANSIBLE_VENV_PATH", venv)
	binDir := filepath.Join(venv, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "ansible-playbook"), []byte("#!/bin/sh\necho 'syntax error' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	status, res := doJSON(t, env.server, http.MethodPost, "/api/playbook/syntax-check", map[string]any{"playbook": "site.yml", "content": "---\n"})
	if status != http.StatusBadRequest || res["success"] != false {
		t.Fatalf("failing syntax-check: %d %v", status, res)
	}
}

// TestPlaybookQueueHandlerBranches covers the validation, missing playbook,
// missing queue store, empty target, enqueue failure and execute paths.
func TestPlaybookQueueHandlerBranches(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	if _, err := CreatePlaybook(env.playbooksDir, "queued.yml", "---\n- hosts: all\n"); err != nil {
		t.Fatalf("CreatePlaybook: %v", err)
	}

	if status, _ := doJSON(t, env.server, http.MethodPost, "/api/playbooks/bad%20name.yml/queue", nil); status != http.StatusBadRequest {
		t.Fatalf("invalid queue name status = %d, want 400", status)
	}
	if status, _ := doJSON(t, env.server, http.MethodPost, "/api/playbooks/missing.yml/queue", nil); status != http.StatusNotFound {
		t.Fatalf("missing queue playbook status = %d, want 404", status)
	}
	if status, _ := doJSON(t, env.server, http.MethodPost, "/api/playbooks/queued.yml/queue", map[string]any{"target": ""}); status != http.StatusBadRequest {
		t.Fatalf("empty target status = %d, want 400", status)
	}

	env.api.queueStore = nil
	if status, _ := doJSON(t, env.server, http.MethodPost, "/api/playbooks/queued.yml/queue", map[string]any{}); status != http.StatusServiceUnavailable {
		t.Fatalf("queue without a store status = %d, want 503", status)
	}
}

// TestPlaybookQueueEnqueueFailure covers the enqueue error path by closing the
// backing database.
func TestPlaybookQueueEnqueueFailure(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	if _, err := CreatePlaybook(env.playbooksDir, "queued.yml", "---\n- hosts: all\n"); err != nil {
		t.Fatalf("CreatePlaybook: %v", err)
	}
	if err := env.store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if status, _ := doJSON(t, env.server, http.MethodPost, "/api/playbooks/queued.yml/queue", map[string]any{}); status != http.StatusInternalServerError {
		t.Fatalf("enqueue on a closed store status = %d, want 500", status)
	}
}

// TestPlaybookRunHandlerBranches covers the method guard, request defaults and
// the error status mapping, plus the queue-mode enqueue failure.
func TestPlaybookRunHandlerBranches(t *testing.T) {
	env := setupAnsibleTestEnv(t)

	if status, _ := doJSON(t, env.server, http.MethodGet, "/api/playbook/run", nil); status != http.StatusMethodNotAllowed {
		t.Fatalf("GET run status = %d, want 405", status)
	}
	// Empty body: defaults to site.yml/all, which does not exist here.
	if status, _ := doJSON(t, env.server, http.MethodPost, "/api/playbook/run", map[string]any{}); status != http.StatusNotFound {
		t.Fatalf("default run status = %d, want 404", status)
	}
	if status, _ := doJSON(t, env.server, http.MethodPost, "/api/playbook/run", map[string]any{"playbook": "../evil.yml"}); status != http.StatusBadRequest {
		t.Fatalf("traversal run status = %d, want 400", status)
	}

	if err := env.store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if status, _ := doJSON(t, env.server, http.MethodPost, "/api/playbook/run", map[string]any{"mode": "queue"}); status != http.StatusInternalServerError {
		t.Fatalf("queue run on a closed store status = %d, want 500", status)
	}
}

// TestPlaybookCancelHandlerBranches covers the method guard and the successful
// cancellation of an injected running process.
func TestPlaybookCancelHandlerBranches(t *testing.T) {
	env := setupAnsibleTestEnv(t)

	if status, _ := doJSON(t, env.server, http.MethodGet, "/api/playbook/cancel", nil); status != http.StatusMethodNotAllowed {
		t.Fatalf("GET cancel status = %d, want 405", status)
	}

	cmd, _, cancel := boundedHelperCommand(time.Minute, "hang")
	defer cancel()
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	const taskID = "task-api-cancel"
	env.api.playbookRunner.processes[taskID] = cmd

	status, res := doJSON(t, env.server, http.MethodPost, "/api/playbook/cancel", map[string]any{"taskId": taskID})
	if status != http.StatusOK || res["success"] != true {
		t.Fatalf("cancel: %d %v", status, res)
	}
	_ = cmd.Wait()
}

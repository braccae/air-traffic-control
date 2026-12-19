package ansibleapi

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// TestAPIHandlerBranches exercises the handler paths that need no external
// Ansible binary: config updates, the collection lifecycle backed by the
// manager test seam, module catalog/spec from a fake ansible-doc, and group
// vars persistence.
func TestAPIHandlerBranches(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	mgr := wireCollectionManager(t, env)
	mgr.SetGalaxyRunner(func(_ context.Context, args ...string) (string, error) {
		if len(args) >= 2 && args[1] == "list" {
			return "{}", nil
		}
		return "ok", nil
	})

	if status, res := doJSON(t, env.server, http.MethodGet, "/api/ansible/collections/catalog", nil); status != http.StatusOK || res["success"] != true {
		t.Errorf("catalog: %d %v", status, res)
	}
	if status, res := doJSON(t, env.server, http.MethodGet, "/api/ansible/collections/updates", nil); status != http.StatusOK || res["updatesAvailable"] != float64(0) {
		t.Errorf("updates: %d %v", status, res)
	}
	if status, res := doJSON(t, env.server, http.MethodPost, "/api/ansible/collections/update", map[string]any{"collection": "acme.widgets"}); status != http.StatusOK || res["success"] != true {
		t.Errorf("update: %d %v", status, res)
	}
	if status, res := doJSON(t, env.server, http.MethodPost, "/api/ansible/collections/enable", map[string]any{"collection": "acme.widgets"}); status != http.StatusOK || res["success"] != true {
		t.Errorf("enable: %d %v", status, res)
	}
	if status, res := doJSON(t, env.server, http.MethodPost, "/api/ansible/collections/pin", map[string]any{"collection": "acme.widgets", "version": "1.2.3"}); status != http.StatusOK {
		t.Errorf("pin: %d %v", status, res)
	}
	if status, res := doJSON(t, env.server, http.MethodPost, "/api/ansible/collections/unpin", map[string]any{"collection": "acme.widgets"}); status != http.StatusOK {
		t.Errorf("unpin: %d %v", status, res)
	}
	if status, res := doJSON(t, env.server, http.MethodPost, "/api/ansible/collections/auto-update", map[string]any{"enabled": true}); status != http.StatusOK || res["autoUpdate"] != true {
		t.Errorf("auto-update: %d %v", status, res)
	}

	if status, res := doJSON(t, env.server, http.MethodPut, "/api/ansible/config", map[string]any{"settings": map[string]any{"forks": 5, "timeout": 12}}); status != http.StatusOK || res["success"] != true {
		t.Errorf("config: %d %v", status, res)
	}

	fakeDocBinary(t, `if [ "$1" = "-t" ]; then
  printf 'ping  Ping hosts\n'
  exit 0
fi
cat <<'EOF'
{"ping": {"doc": {"short_description": "Ping hosts"}}}
EOF`)
	if status, res := doJSON(t, env.server, http.MethodGet, "/api/ansible/modules", nil); status != http.StatusOK || res["total"] != float64(1) {
		t.Errorf("modules: %d %v", status, res)
	}
	if status, res := doJSON(t, env.server, http.MethodGet, "/api/ansible/modules/ping/spec", nil); status != http.StatusOK || res["success"] != true {
		t.Errorf("module spec: %d %v", status, res)
	}

	if status, res := doJSON(t, env.server, http.MethodPut, "/api/group-vars", map[string]any{"file": "group_vars/web.yml", "vars": map[string]any{"port": 8080}}); status != http.StatusOK || res["success"] != true {
		t.Errorf("group vars: %d %v", status, res)
	}

	// Syntax checks run a fake ansible-playbook from the managed venv path.
	venvBin := filepath.Join(env.tempDir, "data", "ansible-venv", "bin")
	if err := os.MkdirAll(venvBin, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(venvBin, "ansible-playbook"), []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if status, res := doJSON(t, env.server, http.MethodPost, "/api/playbook/syntax-check", map[string]any{"playbook": "site.yml"}); status != http.StatusOK || res["success"] != true {
		t.Errorf("syntax-check: %d %v", status, res)
	}

	// Validation and method guards on the remaining handlers.
	for _, tc := range []struct {
		method, path string
		body         any
		want         int
	}{
		{http.MethodPost, "/api/playbook/cancel", map[string]any{}, http.StatusBadRequest},
		{http.MethodPost, "/api/playbooks", map[string]any{"name": "../bad.yml"}, http.StatusBadRequest},
		{http.MethodPost, "/api/ansible/collections/pin", "{bad", http.StatusBadRequest},
		{http.MethodPost, "/api/ansible/collections/auto-update", "{bad", http.StatusBadRequest},
		{http.MethodPost, "/api/ansible/inventory", nil, http.StatusMethodNotAllowed},
		{http.MethodPost, "/api/ansible/environment", nil, http.StatusMethodNotAllowed},
		{http.MethodDelete, "/api/ansible/collections/not-a-collection", nil, http.StatusBadRequest},
	} {
		if status, _ := doJSON(t, env.server, tc.method, tc.path, tc.body); status != tc.want {
			t.Errorf("%s %s: status = %d, want %d", tc.method, tc.path, status, tc.want)
		}
	}
}

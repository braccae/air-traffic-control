package ansibleapi

import (
	"net/http"
	"testing"
)

// TestModulesHandlerErrorBranches covers the method guard and the catalog
// failure when no ansible-doc can be resolved.
func TestModulesHandlerErrorBranches(t *testing.T) {
	env := setupAnsibleTestEnv(t)

	if status, _ := doJSON(t, env.server, http.MethodPost, "/api/ansible/modules", nil); status != http.StatusMethodNotAllowed {
		t.Fatalf("POST modules status = %d, want 405", status)
	}

	ClearModuleCaches()
	t.Cleanup(ClearModuleCaches)
	t.Setenv("ANSIBLE_DOC_PATH", "")
	t.Setenv("PATH", t.TempDir())
	t.Setenv("ANSIBLE_VENV_PATH", t.TempDir())

	status, res := doJSON(t, env.server, http.MethodGet, "/api/ansible/modules", nil)
	if status != http.StatusServiceUnavailable || res["success"] != false {
		t.Fatalf("modules without ansible-doc: %d %v", status, res)
	}
}

// TestModuleSubtreeBranches covers the method/path guards and the not-found vs
// unavailable mapping of ansible-doc failures.
func TestModuleSubtreeBranches(t *testing.T) {
	env := setupAnsibleTestEnv(t)

	if status, _ := doJSON(t, env.server, http.MethodPost, "/api/ansible/modules/ping/spec", nil); status != http.StatusMethodNotAllowed {
		t.Fatalf("POST spec status = %d, want 405", status)
	}
	if status, _ := doJSON(t, env.server, http.MethodGet, "/api/ansible/modules/ping", nil); status != http.StatusNotFound {
		t.Fatalf("missing /spec suffix status = %d, want 404", status)
	}

	// ansible-doc reports a missing module: mapped to 404.
	fakeDocBinary(t, `echo "ERROR! module nope not found" >&2
exit 1`)
	if status, _ := doJSON(t, env.server, http.MethodGet, "/api/ansible/modules/nope/spec", nil); status != http.StatusNotFound {
		t.Fatalf("unknown module status = %d, want 404", status)
	}

	// Any other ansible-doc failure stays a 503.
	fakeDocBinary(t, `echo "ansible-doc exploded" >&2
exit 2`)
	if status, res := doJSON(t, env.server, http.MethodGet, "/api/ansible/modules/broken/spec", nil); status != http.StatusServiceUnavailable || res["success"] != false {
		t.Fatalf("broken ansible-doc: %d %v", status, res)
	}
}

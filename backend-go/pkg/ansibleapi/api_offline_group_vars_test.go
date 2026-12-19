package ansibleapi

import (
	"net/http"
	"testing"
)

// TestInventoryHandlerStoreError covers the 500 branch when the host cache
// cannot produce an inventory.
func TestInventoryHandlerStoreError(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	// A row whose node_json cannot be decoded makes GetAllHosts fail.
	if _, err := env.store.SQLDB().Exec(`INSERT INTO hosts
		(id, name, short_name, group_name, ip, port, ssh_user, tailscale_ip, tailscale_host, status, node_json, updated_at)
		VALUES ('bad', 'bad', '', '', '', 22, '', '', '', 'offline', '{not-json', 0)`); err != nil {
		t.Fatalf("insert malformed host: %v", err)
	}

	status, res := doJSON(t, env.server, http.MethodGet, "/api/ansible/inventory", nil)
	if status != http.StatusInternalServerError {
		t.Fatalf("inventory status = %d, want 500 (%v)", status, res)
	}
	if _, ok := res["error"]; !ok {
		t.Errorf("expected an error payload, got %v", res)
	}
}

// TestGroupVarsHandlerValidationBranches covers malformed bodies, the missing
// delete parameter and the method guard.
func TestGroupVarsHandlerValidationBranches(t *testing.T) {
	env := setupAnsibleTestEnv(t)

	if status, _ := doJSON(t, env.server, http.MethodPut, "/api/group-vars", "{bad"); status != http.StatusBadRequest {
		t.Fatalf("malformed PUT body status = %d, want 400", status)
	}
	if status, _ := doJSON(t, env.server, http.MethodDelete, "/api/group-vars", nil); status != http.StatusBadRequest {
		t.Fatalf("DELETE without a file status = %d, want 400", status)
	}
	if status, _ := doJSON(t, env.server, http.MethodPatch, "/api/group-vars", nil); status != http.StatusMethodNotAllowed {
		t.Fatalf("PATCH status = %d, want 405", status)
	}
}

// TestGroupVarsHandlerStoreErrors covers the read, write and delete failure
// branches after the backing table disappears.
func TestGroupVarsHandlerStoreErrors(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	if _, err := env.store.SQLDB().Exec(`DROP TABLE group_vars_cache`); err != nil {
		t.Fatalf("drop group_vars_cache: %v", err)
	}

	if status, _ := doJSON(t, env.server, http.MethodGet, "/api/group-vars", nil); status != http.StatusInternalServerError {
		t.Fatalf("GET with a broken store status = %d, want 500", status)
	}
	if status, _ := doJSON(t, env.server, http.MethodPut, "/api/group-vars", map[string]any{"file": "group_vars/x.yml", "content": "x: 1\n"}); status != http.StatusInternalServerError {
		t.Fatalf("PUT with a broken store status = %d, want 500", status)
	}
	if status, _ := doJSON(t, env.server, http.MethodDelete, "/api/group-vars?file=group_vars/x.yml", nil); status != http.StatusInternalServerError {
		t.Fatalf("DELETE with a broken store status = %d, want 500", status)
	}
}

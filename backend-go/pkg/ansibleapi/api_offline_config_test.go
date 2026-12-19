package ansibleapi

import (
	"net/http"
	"testing"
)

// TestConfigHandlerValidationBranches drives the PUT validation ladder that the
// existing happy-path test does not reach, plus the method guard.
func TestConfigHandlerValidationBranches(t *testing.T) {
	env := setupAnsibleTestEnv(t)

	for _, tc := range []struct {
		name string
		body any
		want int
	}{
		{"malformed json", "{bad", http.StatusBadRequest},
		{"unknown become method", map[string]any{"becomeMethod": "magic"}, http.StatusBadRequest},
		{"non numeric forks", map[string]any{"forks": "many"}, http.StatusBadRequest},
		{"non numeric timeout", map[string]any{"timeout": "slow"}, http.StatusBadRequest},
		{"timeout out of range", map[string]any{"timeout": 0}, http.StatusBadRequest},
		{"non string vault password file", map[string]any{"vaultPasswordFile": 42}, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if status, res := doJSON(t, env.server, http.MethodPut, "/api/ansible/config", tc.body); status != tc.want {
				t.Fatalf("status = %d, want %d (%v)", status, tc.want, res)
			}
		})
	}

	// A null vaultPasswordFile clears the setting instead of rejecting it.
	if status, res := doJSON(t, env.server, http.MethodPut, "/api/ansible/config", map[string]any{"vaultPasswordFile": nil}); status != http.StatusOK || res["success"] != true {
		t.Fatalf("clearing vaultPasswordFile: %d %v", status, res)
	}

	if status, _ := doJSON(t, env.server, http.MethodPatch, "/api/ansible/config", nil); status != http.StatusMethodNotAllowed {
		t.Fatalf("PATCH status = %d, want 405", status)
	}
}

// TestConfigHandlerUnreadableConfigPath covers the read error on GET and the
// write error on PUT: both surface as a 500 instead of a silent default.
func TestConfigHandlerUnreadableConfigPath(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	// A directory can be neither read as a file nor replaced atomically.
	env.api.ansibleCfgPath = env.tempDir

	if status, res := doJSON(t, env.server, http.MethodGet, "/api/ansible/config", nil); status != http.StatusInternalServerError || res["success"] != false {
		t.Fatalf("GET with a directory config path: %d %v", status, res)
	}
	if status, res := doJSON(t, env.server, http.MethodPut, "/api/ansible/config", map[string]any{"forks": 5}); status != http.StatusInternalServerError || res["success"] != false {
		t.Fatalf("PUT with a directory config path: %d %v", status, res)
	}
}

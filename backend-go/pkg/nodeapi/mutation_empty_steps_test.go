package nodeapi_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// TestFirewallMasqueradeEmptyStepsReportsApplied covers the successful queue
// execution branch: an invalid zone makes the plugin compiler fail, so the
// staged task has no steps, ansible runs an empty play successfully, and the
// handler reports the task as applied.
func TestFirewallMasqueradeEmptyStepsReportsApplied(t *testing.T) {
	h := setupMutationTestHarness(t)
	h.runner.setRunFn(firewallRunner("", nil))

	vaultFile := filepath.Join(t.TempDir(), "vault-password")
	if err := os.WriteFile(vaultFile, []byte("test-vault-password\n"), 0o600); err != nil {
		t.Fatalf("write vault password: %v", err)
	}
	t.Setenv("ANSIBLE_VAULT_PASSWORD_FILE", vaultFile)

	resp, data := doJSONRequest(t, h.ts.URL+"/api/nodes/node-1/firewall/masquerade", http.MethodPost, map[string]any{
		"enabled": true, "plugin": "firewalld", "zone": "not a valid zone!",
	})
	if resp.StatusCode != http.StatusOK || data["applied"] != true {
		t.Fatalf("masquerade with empty steps = %d %+v", resp.StatusCode, data)
	}
}

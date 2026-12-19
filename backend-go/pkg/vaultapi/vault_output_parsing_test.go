package vaultapi

import (
	"context"
	"strings"
	"testing"
)

func TestEncryptVaultStringStripsLeadingOutput(t *testing.T) {
	clearVaultEnv(t)
	installFakeAnsibleVault(t, `printf 'ansible-vault noise\nmy_var: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  31323334\n'`)

	got, err := EncryptVaultString(context.Background(), t.TempDir(), "secret", "my_var", EncryptOptions{Password: "pass"})
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if !strings.HasPrefix(got, "my_var: !vault |") || strings.Contains(got, "noise") {
		t.Fatalf("unexpected output: %q", got)
	}
}

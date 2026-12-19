package vaultapi

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/ansibleapi"
)

func TestGetVaultExecutionEnvWithoutPath(t *testing.T) {
	t.Setenv("PATH", "")
	repo := t.TempDir()
	env := envSliceToMap(GetVaultExecutionEnv(repo, nil))
	want := filepath.Join(ansibleapi.GetAnsibleVenvPath(repo), "bin")
	if env["PATH"] != want {
		t.Errorf("PATH = %q, want %q", env["PATH"], want)
	}
}

func TestEncryptVaultStringPasswordFromEnv(t *testing.T) {
	clearVaultEnv(t)
	installFakeAnsibleVault(t, `printf 'v: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  31323334\n'`)
	got, err := EncryptVaultString(context.Background(), t.TempDir(), "secret", "v", EncryptOptions{
		Env: map[string]string{"ANSIBLE_VAULT_PASSWORD": "env-pass"},
	})
	if err != nil || !strings.HasPrefix(got, "v: !vault |") {
		t.Fatalf("got %q, err %v", got, err)
	}
}

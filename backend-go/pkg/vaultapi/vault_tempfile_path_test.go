package vaultapi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// deepPath builds an existing directory whose absolute path is exactly n
// bytes long. Linux caps a pathname at PATH_MAX-1 (4095) bytes, so a file name
// appended to a path this deep crosses the limit while the directory itself is
// still addressable.
func deepPath(t *testing.T, n int) string {
	t.Helper()
	dir := t.TempDir()
	for len(dir) < n {
		chunk := n - len(dir) - 1
		if chunk > 200 {
			chunk = 200
		}
		dir = filepath.Join(dir, strings.Repeat("d", chunk))
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatalf("mkdir deep path: %v", err)
		}
	}
	if len(dir) != n {
		t.Fatalf("deep path length = %d, want %d", len(dir), n)
	}
	return dir
}

func TestDecryptVaultStringPayloadWriteError(t *testing.T) {
	clearVaultEnv(t)
	repo := t.TempDir()
	installFakeAnsibleVault(t, `exit 0`)

	// The password file path fits (4094 bytes), the slightly longer payload
	// file path does not (4097 bytes).
	t.Setenv("TMPDIR", deepPath(t, 4065))

	if _, err := DecryptVaultString(context.Background(), repo, "$ANSIBLE_VAULT;1.1;AES256\n31323334", DecryptOptions{Password: "pass"}); err == nil {
		t.Fatal("expected the oversized payload temp path to fail")
	}
}

func TestMaterializeVaultVarsFileWriteError(t *testing.T) {
	store := newVaultStore(t)
	if err := store.UpsertVaultVariable("good", "good: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  31323334"); err != nil {
		t.Fatal(err)
	}

	// MkdirTemp's path stays at 4095 bytes or less, but appending /vault.yml
	// always crosses PATH_MAX.
	t.Setenv("TMPDIR", deepPath(t, 4068))

	if _, err := MaterializeVaultVarsFile(store); err == nil {
		t.Fatal("expected the oversized materialized file path to fail")
	}
}

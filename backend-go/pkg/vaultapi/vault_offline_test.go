package vaultapi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/ansibleapi"
	"air-traffic-control/backend/pkg/hostcache"
)

// clearVaultEnv neutralizes ambient Ansible vault credentials so these tests
// never pick up a real token from the developer's shell.
func clearVaultEnv(t *testing.T) {
	t.Helper()
	t.Setenv("ANSIBLE_VAULT_PASSWORD", "")
	t.Setenv("ANSIBLE_VAULT_PASSWORD_FILE", "")
}

// installFakeAnsibleVault puts a shell script named ansible-vault first on PATH
// so the package's exec calls stay offline, rootless and deterministic.
func installFakeAnsibleVault(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ansible-vault"), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatalf("write fake ansible-vault: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func envSliceToMap(env []string) map[string]string {
	out := make(map[string]string, len(env))
	for _, kv := range env {
		if parts := strings.SplitN(kv, "=", 2); len(parts) == 2 {
			out[parts[0]] = parts[1]
		}
	}
	return out
}

func newVaultStore(t *testing.T) *hostcache.Store {
	t.Helper()
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestVaultHelpers(t *testing.T) {
	for name, want := range map[string]bool{
		"ok": true, "_private1": true, "A1_b": true,
		"": false, "1leading": false, "has-dash": false, "has space": false, "has.dot": false,
	} {
		if got := IsValidVaultVariableName(name); got != want {
			t.Errorf("IsValidVaultVariableName(%q) = %v, want %v", name, got, want)
		}
	}

	for name, want := range map[string]string{
		"":      VaultValueMask,
		"   ":   VaultValueMask,
		" key ": VaultValueMask + " (vault: key)",
	} {
		if got := MaskVaultValue(name); got != want {
			t.Errorf("MaskVaultValue(%q) = %q, want %q", name, got, want)
		}
	}

	if got := ExtractVaultVariableName("plain: value"); got != "" {
		t.Errorf("expected empty name, got %q", got)
	}
	if got := ExtractVaultVariableName("my.var-1: !vault |\n  $ANSIBLE_VAULT;1.1;AES256"); got != "my.var-1" {
		t.Errorf("unexpected name %q", got)
	}
}

func TestResolveVaultPasswordSource(t *testing.T) {
	clearVaultEnv(t)

	t.Run("absolute file wins", func(t *testing.T) {
		passFile := filepath.Join(t.TempDir(), "vault-pass")
		if err := os.WriteFile(passFile, []byte("  file-secret \n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got := ResolveVaultPasswordSource("", ResolveOptions{VaultPasswordFile: passFile})
		if got.Source != "file" || !got.HasPassword || got.Password != "file-secret" || got.FilePath != passFile {
			t.Fatalf("unexpected source: %+v", got)
		}
	})

	t.Run("ansible.cfg relative file resolves against cfg dir", func(t *testing.T) {
		repo := t.TempDir()
		cfgDir := filepath.Join(repo, "ansible")
		if err := os.MkdirAll(cfgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cfgDir, "ansible.cfg"), []byte("[defaults]\nvault_password_file = vault-pass\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cfgDir, "vault-pass"), []byte("cfg-secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		got := ResolveVaultPasswordSource(repo, ResolveOptions{})
		if got.Source != "file" || got.Password != "cfg-secret" || got.FilePath != filepath.Join(cfgDir, "vault-pass") {
			t.Fatalf("unexpected source: %+v", got)
		}
	})

	t.Run("missing file falls through to env password", func(t *testing.T) {
		t.Setenv("ANSIBLE_VAULT_PASSWORD", "env-secret")
		got := ResolveVaultPasswordSource("", ResolveOptions{VaultPasswordFile: "definitely-missing-pass"})
		if got.Source != "env" || !got.HasPassword || got.Password != "env-secret" {
			t.Fatalf("unexpected source: %+v", got)
		}
	})

	t.Run("opts env map overrides process env", func(t *testing.T) {
		t.Setenv("ANSIBLE_VAULT_PASSWORD", "process-secret")
		got := ResolveVaultPasswordSource("", ResolveOptions{Env: map[string]string{"ANSIBLE_VAULT_PASSWORD": "map-secret"}})
		if got.Source != "env" || got.Password != "map-secret" {
			t.Fatalf("unexpected source: %+v", got)
		}
	})

	t.Run("env password file is joined to repoRoot", func(t *testing.T) {
		repo := t.TempDir()
		passFile := filepath.Join(repo, "env-pass")
		if err := os.WriteFile(passFile, []byte("env-file-secret\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ANSIBLE_VAULT_PASSWORD_FILE", "env-pass")
		got := ResolveVaultPasswordSource(repo, ResolveOptions{})
		if got.Source != "file" || got.Password != "env-file-secret" || got.FilePath != passFile {
			t.Fatalf("unexpected source: %+v", got)
		}
	})

	t.Run("no source at all uses ask_password", func(t *testing.T) {
		t.Setenv("ANSIBLE_VAULT_PASSWORD_FILE", filepath.Join(t.TempDir(), "missing"))
		got := ResolveVaultPasswordSource("", ResolveOptions{})
		if got.Source != "ask_password" || got.HasPassword {
			t.Fatalf("unexpected source: %+v", got)
		}
	})
}

func TestGetVaultExecutionEnv(t *testing.T) {
	for _, key := range []string{"ANSIBLE_VAULT_PASSWORD_FILE", "ANSIBLE_VAULT_IDENTITY_LIST", "DEFAULT_VAULT_PASSWORD_FILE", "ANSIBLE_CONFIG"} {
		t.Setenv(key, "stale")
	}
	t.Setenv("PATH", "/usr/bin")

	repo := t.TempDir()
	env := envSliceToMap(GetVaultExecutionEnv(repo, map[string]string{"EXTRA": "1"}))
	for _, key := range []string{"ANSIBLE_VAULT_PASSWORD_FILE", "ANSIBLE_VAULT_IDENTITY_LIST", "DEFAULT_VAULT_PASSWORD_FILE", "ANSIBLE_CONFIG"} {
		if _, ok := env[key]; ok {
			t.Errorf("expected %s to be stripped", key)
		}
	}
	venv := ansibleapi.GetAnsibleVenvPath(repo)
	if env["VIRTUAL_ENV"] != venv {
		t.Errorf("VIRTUAL_ENV = %q, want %q", env["VIRTUAL_ENV"], venv)
	}
	if want := filepath.Join(venv, "bin") + string(os.PathListSeparator) + "/usr/bin"; env["PATH"] != want {
		t.Errorf("PATH = %q, want %q", env["PATH"], want)
	}
	if env["EXTRA"] != "1" {
		t.Errorf("EXTRA = %q, want 1", env["EXTRA"])
	}
}

func TestExtractRawVaultPayload(t *testing.T) {
	if _, err := ExtractRawVaultPayload("no vault here"); err == nil || !strings.Contains(err.Error(), "INVALID_VAULT_PAYLOAD") {
		t.Fatalf("expected INVALID_VAULT_PAYLOAD, got %v", err)
	}

	// YAML tags are stripped and parsing stops at the first non-hex line.
	raw, err := ExtractRawVaultPayload("- name: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  00ff\n  trailing: yaml\n")
	if err != nil || raw != "$ANSIBLE_VAULT;1.1;AES256\n00ff" {
		t.Fatalf("raw = %q, err = %v", raw, err)
	}

	// A header immediately followed by a non-hex line yields only the header.
	if raw, err := ExtractRawVaultPayload("$ANSIBLE_VAULT;1.1;AES256\nnot-hex"); err != nil || raw != "$ANSIBLE_VAULT;1.1;AES256" {
		t.Fatalf("raw = %q, err = %v", raw, err)
	}
}

func TestEncryptVaultStringOffline(t *testing.T) {
	clearVaultEnv(t)
	repo := t.TempDir()

	if _, err := EncryptVaultString(context.Background(), repo, "secret", "my_var", EncryptOptions{}); err == nil || !strings.Contains(err.Error(), "PASSWORD_REQUIRED") {
		t.Fatalf("expected PASSWORD_REQUIRED, got %v", err)
	}

	installFakeAnsibleVault(t, `printf 'my_var: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  31323334\n'`)
	got, err := EncryptVaultString(context.Background(), repo, "secret", "", EncryptOptions{Password: "pass"})
	if err != nil || !strings.HasPrefix(got, "my_var: !vault |") {
		t.Fatalf("got %q, err %v", got, err)
	}

	installFakeAnsibleVault(t, `echo "vault boom" >&2; exit 3`)
	if _, err := EncryptVaultString(context.Background(), repo, "secret", "v", EncryptOptions{Password: "pass"}); err == nil ||
		!strings.Contains(err.Error(), "encrypt_string failed") || !strings.Contains(err.Error(), "vault boom") {
		t.Fatalf("expected command failure, got %v", err)
	}

	installFakeAnsibleVault(t, `echo "plain output"`)
	if _, err := EncryptVaultString(context.Background(), repo, "secret", "v", EncryptOptions{Password: "pass"}); err == nil ||
		!strings.Contains(err.Error(), "failed to parse encrypted vault block") {
		t.Fatalf("expected parse failure, got %v", err)
	}

	t.Setenv("TMPDIR", filepath.Join(repo, "missing-tmp"))
	if _, err := EncryptVaultString(context.Background(), repo, "secret", "v", EncryptOptions{Password: "pass"}); err == nil {
		t.Fatalf("expected temp password file write failure")
	}
}

func TestEncryptVaultStringContextTimeout(t *testing.T) {
	clearVaultEnv(t)
	installFakeAnsibleVault(t, `exec sleep 5`)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	if _, err := EncryptVaultString(ctx, t.TempDir(), "secret", "v", EncryptOptions{Password: "pass"}); err == nil {
		t.Fatalf("expected a timeout error")
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("context timeout was not enforced, took %v", elapsed)
	}
}

func TestDecryptVaultStringOffline(t *testing.T) {
	clearVaultEnv(t)
	repo := t.TempDir()
	payload := "v: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  31323334"

	if _, err := DecryptVaultString(context.Background(), repo, "no header", DecryptOptions{Password: "pass"}); err == nil ||
		!strings.Contains(err.Error(), "INVALID_VAULT_PAYLOAD") {
		t.Fatalf("expected INVALID_VAULT_PAYLOAD, got %v", err)
	}
	if _, err := DecryptVaultString(context.Background(), repo, payload, DecryptOptions{}); err == nil ||
		!strings.Contains(err.Error(), "PASSWORD_REQUIRED") {
		t.Fatalf("expected PASSWORD_REQUIRED, got %v", err)
	}

	installFakeAnsibleVault(t, `last=""; for arg in "$@"; do last="$arg"; done; printf 'decrypted-secret' > "$last"`)
	if got, err := DecryptVaultString(context.Background(), repo, payload, DecryptOptions{Password: "pass"}); err != nil || got != "decrypted-secret" {
		t.Fatalf("got %q, err %v", got, err)
	}

	installFakeAnsibleVault(t, `echo "decrypt boom" >&2; exit 4`)
	if _, err := DecryptVaultString(context.Background(), repo, payload, DecryptOptions{Password: "pass"}); err == nil ||
		!strings.Contains(err.Error(), "ansible-vault decrypt failed") || !strings.Contains(err.Error(), "decrypt boom") {
		t.Fatalf("expected command failure, got %v", err)
	}

	// A "successful" command that removes the payload file exercises the
	// post-decrypt read error path.
	installFakeAnsibleVault(t, `last=""; for arg in "$@"; do last="$arg"; done; rm -f "$last"`)
	if _, err := DecryptVaultString(context.Background(), repo, payload, DecryptOptions{Password: "pass"}); err == nil {
		t.Fatalf("expected payload read failure")
	}

	t.Setenv("TMPDIR", filepath.Join(repo, "missing-tmp"))
	if _, err := DecryptVaultString(context.Background(), repo, payload, DecryptOptions{Password: "pass"}); err == nil {
		t.Fatalf("expected temp password file write failure")
	}
}

func TestMaterializeVaultVarsFileBranches(t *testing.T) {
	if got, err := MaterializeVaultVarsFile(nil); got != nil || err != nil {
		t.Fatalf("nil store: got %+v, err %v", got, err)
	}

	store := newVaultStore(t)
	if got, err := MaterializeVaultVarsFile(store); got != nil || err != nil {
		t.Fatalf("empty store: got %+v, err %v", got, err)
	}

	if err := store.UpsertVaultVariable("broken", "not a vault block"); err != nil {
		t.Fatal(err)
	}
	if got, err := MaterializeVaultVarsFile(store); got != nil || err != nil {
		t.Fatalf("no valid entries: got %+v, err %v", got, err)
	}

	if err := store.UpsertVaultVariable("good", "good: !vault |\n  $ANSIBLE_VAULT;1.1;AES256\n  31323334"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing-tmp"))
	if _, err := MaterializeVaultVarsFile(store); err == nil {
		t.Fatalf("expected MkdirTemp failure")
	}
}

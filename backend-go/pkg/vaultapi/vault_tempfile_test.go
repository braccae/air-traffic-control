package vaultapi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteTempVaultFile(t *testing.T) {
	cases := []struct {
		name    string
		pattern string
		prefix  string
		content string
	}{
		{
			name:    "password",
			pattern: "vault-pass-*",
			prefix:  "vault-pass-",
			content: "s3cr3t-pass",
		},
		{
			name:    "payload",
			pattern: "vault-payload-*",
			prefix:  "vault-payload-",
			content: "$ANSIBLE_VAULT;1.1;AES256\n31323334",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			first, err := writeTempVaultFile(tc.pattern, []byte(tc.content))
			if err != nil {
				t.Fatalf("writeTempVaultFile() error = %v", err)
			}
			defer os.Remove(first)

			second, err := writeTempVaultFile(tc.pattern, []byte(tc.content))
			if err != nil {
				t.Fatalf("writeTempVaultFile() second error = %v", err)
			}
			defer os.Remove(second)

			if first == second {
				t.Fatalf("expected unique temp file names, both were %q", first)
			}
			for _, name := range []string{first, second} {
				if filepath.Dir(name) != os.TempDir() {
					t.Errorf("temp file dir = %q, want %q", filepath.Dir(name), os.TempDir())
				}
				base := filepath.Base(name)
				if !strings.HasPrefix(base, tc.prefix) {
					t.Errorf("temp file base = %q, want prefix %q", base, tc.prefix)
				}
				if strings.HasPrefix(base, ".") {
					t.Errorf("temp file base = %q, must not use legacy dot-prefixed name", base)
				}
				if suffix := strings.TrimPrefix(base, tc.prefix); suffix == "" {
					t.Errorf("temp file base = %q, want a generated unique suffix", base)
				}
			}

			info, err := os.Stat(first)
			if err != nil {
				t.Fatalf("stat temp file: %v", err)
			}
			if perm := info.Mode().Perm(); perm != 0o600 {
				t.Errorf("temp file mode = %o, want 600", perm)
			}
			data, err := os.ReadFile(first)
			if err != nil {
				t.Fatalf("read temp file: %v", err)
			}
			if string(data) != tc.content {
				t.Errorf("temp file content = %q, want %q", string(data), tc.content)
			}
		})
	}
}

func TestEncryptDecryptVaultTempFiles(t *testing.T) {
	clearVaultEnv(t)
	repo := t.TempDir()
	captureDir := t.TempDir()
	t.Setenv("VAULT_CAPTURE_DIR", captureDir)

	installFakeAnsibleVault(t, `
if [ "$1" = "encrypt_string" ]; then
  pass="$3"
  printf '%s' "$(stat -c '%a' "$pass")" > "$VAULT_CAPTURE_DIR/pass-mode"
  cat "$pass" > "$VAULT_CAPTURE_DIR/pass-content"
  printf '%s' "$pass" > "$VAULT_CAPTURE_DIR/pass-path"
  printf '!vault |\n          $ANSIBLE_VAULT;1.1;AES256\n          31323334\n'
  exit 0
fi
if [ "$1" = "decrypt" ]; then
  pass="$3"
  payload="$4"
  printf '%s' "$(stat -c '%a' "$pass")" > "$VAULT_CAPTURE_DIR/pass-mode"
  cat "$pass" > "$VAULT_CAPTURE_DIR/pass-content"
  printf '%s' "$pass" > "$VAULT_CAPTURE_DIR/pass-path"
  printf '%s' "$(stat -c '%a' "$payload")" > "$VAULT_CAPTURE_DIR/payload-mode"
  cat "$payload" > "$VAULT_CAPTURE_DIR/payload-content"
  printf '%s' "$payload" > "$VAULT_CAPTURE_DIR/payload-path"
  printf 'decrypted-secret' > "$payload"
  exit 0
fi
exit 1
`)

	readCapture := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(captureDir, name))
		if err != nil {
			t.Fatalf("read capture %s: %v", name, err)
		}
		return string(data)
	}

	encrypted, err := EncryptVaultString(context.Background(), repo, "plain-secret", "secret", EncryptOptions{Password: "hunter2"})
	if err != nil {
		t.Fatalf("EncryptVaultString() error = %v", err)
	}
	if !strings.Contains(encrypted, "$ANSIBLE_VAULT;") {
		t.Fatalf("EncryptVaultString() = %q, want vault payload", encrypted)
	}

	passPath := readCapture("pass-path")
	if base := filepath.Base(passPath); !strings.HasPrefix(base, "vault-pass-") || strings.HasPrefix(base, ".") {
		t.Errorf("encrypt password temp file = %q, want non-dot vault-pass-* name", base)
	}
	if mode := readCapture("pass-mode"); mode != "600" {
		t.Errorf("encrypt password temp file mode = %s, want 600", mode)
	}
	if content := readCapture("pass-content"); content != "hunter2" {
		t.Errorf("encrypt password temp file content = %q, want %q", content, "hunter2")
	}
	if _, err := os.Stat(passPath); !os.IsNotExist(err) {
		t.Errorf("encrypt password temp file %q should be removed after return, stat err = %v", passPath, err)
	}

	decrypted, err := DecryptVaultString(context.Background(), repo, encrypted, DecryptOptions{Password: "hunter2"})
	if err != nil {
		t.Fatalf("DecryptVaultString() error = %v", err)
	}
	if decrypted != "decrypted-secret" {
		t.Errorf("DecryptVaultString() = %q, want %q", decrypted, "decrypted-secret")
	}

	passPath = readCapture("pass-path")
	if base := filepath.Base(passPath); !strings.HasPrefix(base, "vault-pass-") || strings.HasPrefix(base, ".") {
		t.Errorf("decrypt password temp file = %q, want non-dot vault-pass-* name", base)
	}
	if mode := readCapture("pass-mode"); mode != "600" {
		t.Errorf("decrypt password temp file mode = %s, want 600", mode)
	}
	if content := readCapture("pass-content"); content != "hunter2" {
		t.Errorf("decrypt password temp file content = %q, want %q", content, "hunter2")
	}

	payloadPath := readCapture("payload-path")
	if base := filepath.Base(payloadPath); !strings.HasPrefix(base, "vault-payload-") || strings.HasPrefix(base, ".") {
		t.Errorf("decrypt payload temp file = %q, want non-dot vault-payload-* name", base)
	}
	if mode := readCapture("payload-mode"); mode != "600" {
		t.Errorf("decrypt payload temp file mode = %s, want 600", mode)
	}
	if content := readCapture("payload-content"); !strings.Contains(content, "$ANSIBLE_VAULT;") {
		t.Errorf("decrypt payload temp file content = %q, want raw vault payload", content)
	}

	for _, p := range []string{passPath, payloadPath} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("decrypt temp file %q should be removed after return, stat err = %v", p, err)
		}
	}
}

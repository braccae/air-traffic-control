package tailscale

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"air-traffic-control/backend/pkg/plugin"
)

// TestAuthMethodsForHostDecryptsVaultKeyWithPassphrase covers the passphrase
// branch for a vault-held private key.
func TestAuthMethodsForHostDecryptsVaultKeyWithPassphrase(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	block, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "", []byte("s3cret-pass"))
	if err != nil {
		t.Fatalf("marshal encrypted key: %v", err)
	}
	withVault(t, "ssh_key", string(pem.EncodeToMemory(block)))

	methods, fingerprint, err := authMethodsForHost(plugin.HostFacts{
		Overrides: map[string]string{"vaultSecretId": "ssh_key", "passphrase": "s3cret-pass"},
	})
	if err != nil {
		t.Fatalf("authMethodsForHost: %v", err)
	}
	if len(methods) == 0 {
		t.Fatal("no auth method offered for a decryptable vault key")
	}
	if !strings.HasPrefix(fingerprint, "vault:ssh_key:") {
		t.Fatalf("fingerprint = %q", fingerprint)
	}
}

// TestAuthMethodsForHostReportsUnparsableVaultKey covers the loud failure for a
// vault value that looks like a private key but cannot be parsed.
func TestAuthMethodsForHostReportsUnparsableVaultKey(t *testing.T) {
	withVault(t, "ssh_key", "-----BEGIN OPENSSH PRIVATE KEY-----\nnot-a-key\n-----END OPENSSH PRIVATE KEY-----\n")

	_, _, err := authMethodsForHost(plugin.HostFacts{
		Overrides: map[string]string{"vaultSecretId": "ssh_key"},
	})
	if err == nil {
		t.Fatal("authMethodsForHost accepted an unparsable vault key")
	}
	if !strings.Contains(err.Error(), "not a usable SSH private key") {
		t.Fatalf("error = %q", err)
	}
}

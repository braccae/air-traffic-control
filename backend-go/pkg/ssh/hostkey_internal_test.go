package ssh

import (
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// testCallbackAddr is the client-visible address used by the config tests.
const testCallbackAddr = "127.0.0.1:2222"

func testCallbackRemote() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 2222}
}

func testCallbackSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	return signer
}

func testKnownHostsEntry(addr string, key ssh.PublicKey) string {
	return knownhosts.Line([]string{knownhosts.Normalize(addr)}, key) + "\n"
}

// TestHostKeyCallbackForConfigEmptyPolicyIsLegacyIgnore proves an unset policy
// keeps the historical unverified behavior, even with no HOME and a
// known_hosts file that holds a different key.
func TestHostKeyCallbackForConfigEmptyPolicyIsLegacyIgnore(t *testing.T) {
	t.Setenv("HOME", "")
	file := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(file, []byte(testKnownHostsEntry(testCallbackAddr, testCallbackSigner(t).PublicKey())), 0o600); err != nil {
		t.Fatalf("write known_hosts: %v", err)
	}

	clientCfg, _, err := buildClientConfig(Config{KnownHostsFile: file}, nil)
	if err != nil {
		t.Fatalf("buildClientConfig: %v", err)
	}
	if err := clientCfg.HostKeyCallback(testCallbackAddr, testCallbackRemote(), testCallbackSigner(t).PublicKey()); err != nil {
		t.Fatalf("an empty policy must keep the legacy ignore behavior: %v", err)
	}
}

// TestHostKeyCallbackForConfigExplicitIgnoreNeverReadsKnownHosts proves the
// ignore branch is self-contained: a malformed file cannot fail it.
func TestHostKeyCallbackForConfigExplicitIgnoreNeverReadsKnownHosts(t *testing.T) {
	file := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(file, []byte("not a known_hosts line\n"), 0o600); err != nil {
		t.Fatalf("write known_hosts: %v", err)
	}

	clientCfg, _, err := buildClientConfig(Config{HostKeyPolicy: HostKeyPolicyIgnore, KnownHostsFile: file}, nil)
	if err != nil {
		t.Fatalf("explicit ignore must not read known_hosts: %v", err)
	}
	if err := clientCfg.HostKeyCallback(testCallbackAddr, testCallbackRemote(), testCallbackSigner(t).PublicKey()); err != nil {
		t.Fatalf("explicit ignore must accept any key: %v", err)
	}
}

// TestHostKeyCallbackForConfigStrictMissingFileFails proves a construction
// error is returned instead of silently falling back to ignore.
func TestHostKeyCallbackForConfigStrictMissingFileFails(t *testing.T) {
	file := filepath.Join(t.TempDir(), ".ssh", "known_hosts")

	_, _, err := buildClientConfig(Config{HostKeyPolicy: HostKeyPolicyStrict, KnownHostsFile: file}, nil)
	if err == nil || !strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("expected a clear missing known_hosts error, got %v", err)
	}
}

// TestHostKeyCallbackForConfigAcceptNewDefaultsToHome proves an empty
// KnownHostsFile resolves to ~/.ssh/known_hosts and that the append lands
// there with OpenSSH permissions.
func TestHostKeyCallbackForConfigAcceptNewDefaultsToHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	key := testCallbackSigner(t)

	clientCfg, _, err := buildClientConfig(Config{HostKeyPolicy: HostKeyPolicyAcceptNew}, nil)
	if err != nil {
		t.Fatalf("buildClientConfig: %v", err)
	}
	if err := clientCfg.HostKeyCallback(testCallbackAddr, testCallbackRemote(), key.PublicKey()); err != nil {
		t.Fatalf("accept-new callback: %v", err)
	}

	file := filepath.Join(home, ".ssh", "known_hosts")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("expected the default known_hosts at %s: %v", file, err)
	}
	if string(data) != testKnownHostsEntry(testCallbackAddr, key.PublicKey()) {
		t.Errorf("unexpected known_hosts content %q", data)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatalf("stat known_hosts: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("known_hosts mode = %04o, want 0600", perm)
	}
}

// TestHostKeyCallbackForConfigUnknownPolicyFallsBackToAcceptNew pins the
// documented fallback for a typo or a value from a newer settings page.
func TestHostKeyCallbackForConfigUnknownPolicyFallsBackToAcceptNew(t *testing.T) {
	file := filepath.Join(t.TempDir(), "known_hosts")
	key := testCallbackSigner(t)

	clientCfg, _, err := buildClientConfig(Config{HostKeyPolicy: "bogus", KnownHostsFile: file}, nil)
	if err != nil {
		t.Fatalf("buildClientConfig: %v", err)
	}
	if err := clientCfg.HostKeyCallback(testCallbackAddr, testCallbackRemote(), key.PublicKey()); err != nil {
		t.Fatalf("unknown policy should behave like accept-new: %v", err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read known_hosts: %v", err)
	}
	if string(data) != testKnownHostsEntry(testCallbackAddr, key.PublicKey()) {
		t.Errorf("unexpected known_hosts content %q", data)
	}
}

// TestHostKeyCallbackForConfigMalformedKnownHosts proves a bad file is a clear
// construction error.
func TestHostKeyCallbackForConfigMalformedKnownHosts(t *testing.T) {
	file := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(file, []byte("this is not a known_hosts line\n"), 0o600); err != nil {
		t.Fatalf("write known_hosts: %v", err)
	}

	_, _, err := buildClientConfig(Config{HostKeyPolicy: HostKeyPolicyStrict, KnownHostsFile: file}, nil)
	if err == nil || !strings.Contains(err.Error(), file) {
		t.Fatalf("expected a malformed known_hosts error naming %s, got %v", file, err)
	}
}

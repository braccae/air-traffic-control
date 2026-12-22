package ssh_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"air-traffic-control/backend/pkg/plugin"
	sshplugin "air-traffic-control/backend/plugins/connection/ssh"
)

// TestMain isolates HOME for the whole package. Several tests (old and new)
// connect with the default accept-new policy, and without this they would
// append ephemeral mock server keys to the developer's real ~/.ssh/known_hosts.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "atc-ssh-home-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to create temporary HOME: %v\n", err)
		os.Exit(1)
	}
	prevHome, hadHome := os.LookupEnv("HOME")
	if err := os.Setenv("HOME", home); err != nil {
		fmt.Fprintf(os.Stderr, "failed to set temporary HOME: %v\n", err)
		os.Exit(1)
	}

	code := m.Run()

	if hadHome {
		_ = os.Setenv("HOME", prevHome)
	} else {
		_ = os.Unsetenv("HOME")
	}
	_ = os.RemoveAll(home)
	os.Exit(code)
}

// hostKeySigner generates an ed25519 SSH key signer for mock host keys and CAs.
func hostKeySigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("failed to generate ed25519 key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("failed to create signer: %v", err)
	}
	return signer
}

// knownHostsEntry renders the exact known_hosts line for addr and key.
func knownHostsEntry(addr string, key ssh.PublicKey) string {
	return knownhosts.Line([]string{knownhosts.Normalize(addr)}, key) + "\n"
}

// certAuthorityEntry renders an @cert-authority line for addr and CA key.
func certAuthorityEntry(addr string, caKey ssh.PublicKey) string {
	return "@cert-authority " + knownhosts.Normalize(addr) + " " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(caKey))) + "\n"
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write %s: %v", path, err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read %s: %v", path, err)
	}
	return string(data)
}

// mockFacts builds HostFacts for a mock server address plus extra overrides.
func mockFacts(addr string, overrides map[string]string) plugin.HostFacts {
	host, port, _ := net.SplitHostPort(addr)
	all := map[string]string{
		"port":     port,
		"user":     "testuser",
		"password": "secret",
	}
	for k, v := range overrides {
		all[k] = v
	}
	return plugin.HostFacts{
		NodeID:    "node-hostkey",
		OSFamily:  "linux",
		HostRoute: host,
		Overrides: all,
	}
}

// dial starts a fresh Plugin (so no cached client short-circuits the handshake)
// and connects to the mock server with the given overrides.
func dial(t *testing.T, addr string, overrides map[string]string) (*ssh.Client, error) {
	t.Helper()
	p := sshplugin.New()
	client, err := p.GetClient(mockFacts(addr, overrides))
	if err == nil {
		t.Cleanup(func() { _ = client.Close() })
	}
	return client, err
}

func requireErrContains(t *testing.T, err error, want ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected an error containing %q, got nil", want)
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("expected error to contain %q, got %v", w, err)
		}
	}
}

// (a) strict + matching known_hosts entry connects.
func TestHostKeyPolicy_StrictKnownHost(t *testing.T) {
	srv := startMockSSHServerControlled(t, false)
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "known_hosts")
	writeFile(t, file, knownHostsEntry(srv.Addr(), srv.signer.PublicKey()))

	if _, err := dial(t, srv.Addr(), map[string]string{
		"hostKeyPolicy":  sshplugin.HostKeyPolicyStrict,
		"knownHostsFile": file,
	}); err != nil {
		t.Fatalf("strict with a matching known_hosts entry should connect: %v", err)
	}
}

// (b) strict + unknown host errors and writes nothing.
func TestHostKeyPolicy_StrictUnknownHost(t *testing.T) {
	srv := startMockSSHServerControlled(t, false)
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "known_hosts")
	writeFile(t, file, "")

	_, err := dial(t, srv.Addr(), map[string]string{
		"hostKeyPolicy":  sshplugin.HostKeyPolicyStrict,
		"knownHostsFile": file,
	})
	requireErrContains(t, err, srv.Addr(), file)

	if got := readFile(t, file); got != "" {
		t.Errorf("strict must never write to known_hosts, file now contains %q", got)
	}
}

// (c) strict + changed key errors.
func TestHostKeyPolicy_StrictChangedKey(t *testing.T) {
	srv := startMockSSHServerControlled(t, false)
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "known_hosts")
	writeFile(t, file, knownHostsEntry(srv.Addr(), hostKeySigner(t).PublicKey()))

	_, err := dial(t, srv.Addr(), map[string]string{
		"hostKeyPolicy":  sshplugin.HostKeyPolicyStrict,
		"knownHostsFile": file,
	})
	requireErrContains(t, err, srv.Addr(), file, "verification failed")
}

// (d) strict + missing known_hosts file reports a clear, actionable error.
func TestHostKeyPolicy_StrictMissingKnownHostsFile(t *testing.T) {
	srv := startMockSSHServerControlled(t, false)
	defer srv.Close()
	file := filepath.Join(t.TempDir(), ".ssh", "known_hosts")

	_, err := dial(t, srv.Addr(), map[string]string{
		"hostKeyPolicy":  sshplugin.HostKeyPolicyStrict,
		"knownHostsFile": file,
	})
	requireErrContains(t, err, file, "does not exist", "accept-new")
}

// (e) accept-new + unknown host connects and persists the normalized address
// with a 0600 file; a later handshake against a different key fails.
func TestHostKeyPolicy_AcceptNewPersistsUnknownHost(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	srv := startMockSSHServerControlled(t, false)
	defer srv.Close()

	if _, err := dial(t, srv.Addr(), map[string]string{
		"hostKeyPolicy": sshplugin.HostKeyPolicyAcceptNew,
	}); err != nil {
		t.Fatalf("accept-new should connect to an unknown host: %v", err)
	}

	file := filepath.Join(home, ".ssh", "known_hosts")
	want := knownHostsEntry(srv.Addr(), srv.signer.PublicKey())
	if got := readFile(t, file); got != want {
		t.Errorf("unexpected known_hosts content:\n got %q\nwant %q", got, want)
	}
	if !strings.Contains(want, knownhosts.Normalize(srv.Addr())) {
		t.Fatalf("test bug: expected line %q to contain normalized address %q", want, knownhosts.Normalize(srv.Addr()))
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatalf("failed to stat known_hosts: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("expected known_hosts mode 0600, got %04o", perm)
	}
	dirInfo, err := os.Stat(filepath.Dir(file))
	if err != nil {
		t.Fatalf("failed to stat .ssh directory: %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Errorf("expected .ssh directory mode 0700, got %04o", perm)
	}

	// The recorded key no longer matches what the server presents.
	changedKey := hostKeySigner(t).PublicKey()
	writeFile(t, file, knownHostsEntry(srv.Addr(), changedKey))
	before := readFile(t, file)

	_, err = dial(t, srv.Addr(), map[string]string{
		"hostKeyPolicy": sshplugin.HostKeyPolicyAcceptNew,
	})
	requireErrContains(t, err, srv.Addr(), "verification failed")

	if after := readFile(t, file); after != before {
		t.Errorf("accept-new must not rewrite known_hosts on a changed key:\nbefore %q\nafter  %q", before, after)
	}
}

// (f) accept-new + changed key errors and leaves the file untouched.
func TestHostKeyPolicy_AcceptNewChangedKey(t *testing.T) {
	srv := startMockSSHServerControlled(t, false)
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "known_hosts")
	writeFile(t, file, knownHostsEntry(srv.Addr(), hostKeySigner(t).PublicKey()))
	before := readFile(t, file)

	_, err := dial(t, srv.Addr(), map[string]string{
		"hostKeyPolicy":  sshplugin.HostKeyPolicyAcceptNew,
		"knownHostsFile": file,
	})
	requireErrContains(t, err, srv.Addr(), file, "verification failed")

	if after := readFile(t, file); after != before {
		t.Errorf("accept-new must not rewrite known_hosts on a changed key:\nbefore %q\nafter  %q", before, after)
	}
}

// (g) accept-new + unwritable known_hosts fails the connection instead of
// silently accepting the key.
func TestHostKeyPolicy_AcceptNewUnwritableKnownHosts(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	srv := startMockSSHServerControlled(t, false)
	defer srv.Close()

	dir := t.TempDir()
	file := filepath.Join(dir, "known_hosts")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("failed to chmod %s: %v", dir, err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	_, err := dial(t, srv.Addr(), map[string]string{
		"hostKeyPolicy":  sshplugin.HostKeyPolicyAcceptNew,
		"knownHostsFile": file,
	})
	requireErrContains(t, err, srv.Addr(), file, "could not be saved")

	if _, statErr := os.Stat(file); !os.IsNotExist(statErr) {
		t.Errorf("expected no known_hosts file to be created, stat error: %v", statErr)
	}
}

// (h) ignore + changed key still connects (explicitly insecure).
func TestHostKeyPolicy_IgnoreAcceptsChangedKey(t *testing.T) {
	srv := startMockSSHServerControlled(t, false)
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "known_hosts")
	writeFile(t, file, knownHostsEntry(srv.Addr(), hostKeySigner(t).PublicKey()))

	if _, err := dial(t, srv.Addr(), map[string]string{
		"hostKeyPolicy":  sshplugin.HostKeyPolicyIgnore,
		"knownHostsFile": file,
	}); err != nil {
		t.Fatalf("ignore should accept a changed host key: %v", err)
	}
}

// (i) empty and unknown policy values behave like accept-new.
func TestHostKeyPolicy_EmptyAndUnknownFallBackToAcceptNew(t *testing.T) {
	for _, policy := range []string{"", "   ", "bogus"} {
		t.Run(fmt.Sprintf("policy %q", policy), func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			srv := startMockSSHServerControlled(t, false)
			defer srv.Close()

			if _, err := dial(t, srv.Addr(), map[string]string{
				"hostKeyPolicy": policy,
			}); err != nil {
				t.Fatalf("policy %q should behave like accept-new: %v", policy, err)
			}

			file := filepath.Join(home, ".ssh", "known_hosts")
			if got := readFile(t, file); got != knownHostsEntry(srv.Addr(), srv.signer.PublicKey()) {
				t.Errorf("expected accept-new persistence for policy %q, got %q", policy, got)
			}
		})
	}
}

// (i continued) the datacenter-wide setting is honored, and a per-host
// override wins over it.
func TestHostKeyPolicy_SettingsStoreAndOverridePrecedence(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	installSettingsStore(t, map[string]any{sshplugin.FieldHostKeyPolicy: sshplugin.HostKeyPolicyStrict})
	srv := startMockSSHServerControlled(t, false)
	defer srv.Close()

	// strict from the settings store: no known_hosts file -> clear error.
	_, err := dial(t, srv.Addr(), nil)
	requireErrContains(t, err, "does not exist")

	// A per-host override wins over the strict setting.
	file := filepath.Join(t.TempDir(), "known_hosts")
	writeFile(t, file, knownHostsEntry(srv.Addr(), srv.signer.PublicKey()))
	if _, err := dial(t, srv.Addr(), map[string]string{
		"hostKeyPolicy":  sshplugin.HostKeyPolicyAcceptNew,
		"knownHostsFile": file,
	}); err != nil {
		t.Fatalf("per-host accept-new override should win over the strict setting: %v", err)
	}
}

// (j) @cert-authority lines accept host certificates in strict mode, and only
// for the CA that actually signed the certificate.
func TestHostKeyPolicy_CertificateAuthority(t *testing.T) {
	caSigner := hostKeySigner(t)
	hostSigner := hostKeySigner(t)

	cert := &ssh.Certificate{
		Key:             hostSigner.PublicKey(),
		CertType:        ssh.HostCert,
		ValidPrincipals: []string{"127.0.0.1"},
		ValidAfter:      uint64(time.Now().Add(-time.Minute).Unix()),
		ValidBefore:     uint64(time.Now().Add(time.Hour).Unix()),
	}
	if err := cert.SignCert(rand.Reader, caSigner); err != nil {
		t.Fatalf("failed to sign host certificate: %v", err)
	}
	certSigner, err := ssh.NewCertSigner(cert, hostSigner)
	if err != nil {
		t.Fatalf("failed to create certificate signer: %v", err)
	}

	srv := startMockSSHServerWithSigner(t, false, certSigner)
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "known_hosts")

	writeFile(t, file, certAuthorityEntry(srv.Addr(), caSigner.PublicKey()))
	if _, err := dial(t, srv.Addr(), map[string]string{
		"hostKeyPolicy":  sshplugin.HostKeyPolicyStrict,
		"knownHostsFile": file,
	}); err != nil {
		t.Fatalf("strict should accept a host certificate signed by the trusted CA: %v", err)
	}

	writeFile(t, file, certAuthorityEntry(srv.Addr(), hostKeySigner(t).PublicKey()))
	_, err = dial(t, srv.Addr(), map[string]string{
		"hostKeyPolicy":  sshplugin.HostKeyPolicyStrict,
		"knownHostsFile": file,
	})
	requireErrContains(t, err, srv.Addr())
}

// (k) a malformed known_hosts line is a clear error, never a panic.
func TestHostKeyPolicy_MalformedKnownHosts(t *testing.T) {
	srv := startMockSSHServerControlled(t, false)
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "known_hosts")
	writeFile(t, file, "this is not a known_hosts line\n")

	_, err := dial(t, srv.Addr(), map[string]string{
		"hostKeyPolicy":  sshplugin.HostKeyPolicyStrict,
		"knownHostsFile": file,
	})
	requireErrContains(t, err, file)
}

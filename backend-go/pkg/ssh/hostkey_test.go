package ssh_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	atcssh "air-traffic-control/backend/pkg/ssh"
)

// testHostAddr is the client-visible address used by the callback tests; the
// matching remote address keeps knownhosts' host:port parsing happy.
const testHostAddr = "127.0.0.1:2222"

var testRemote = &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 2222}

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

func newHostKeyCallback(t *testing.T, policy, file string) ssh.HostKeyCallback {
	t.Helper()
	cb, err := atcssh.HostKeyCallback(policy, file, &sync.Mutex{})
	if err != nil {
		t.Fatalf("HostKeyCallback(%q, %q): %v", policy, file, err)
	}
	return cb
}

// strict + matching known_hosts entry accepts the key.
func TestHostKeyCallbackStrictKnownHost(t *testing.T) {
	key := hostKeySigner(t)
	file := filepath.Join(t.TempDir(), "known_hosts")
	writeFile(t, file, knownHostsEntry(testHostAddr, key.PublicKey()))

	cb := newHostKeyCallback(t, atcssh.HostKeyPolicyStrict, file)
	if err := cb(testHostAddr, testRemote, key.PublicKey()); err != nil {
		t.Fatalf("strict with a matching known_hosts entry should accept the key: %v", err)
	}
}

// strict + unknown host rejects the key and writes nothing.
func TestHostKeyCallbackStrictUnknownHost(t *testing.T) {
	file := filepath.Join(t.TempDir(), "known_hosts")
	writeFile(t, file, "")

	cb := newHostKeyCallback(t, atcssh.HostKeyPolicyStrict, file)
	err := cb(testHostAddr, testRemote, hostKeySigner(t).PublicKey())
	requireErrContains(t, err, testHostAddr, file)

	if got := readFile(t, file); got != "" {
		t.Errorf("strict must never write to known_hosts, file now contains %q", got)
	}
}

// strict + changed key rejects it.
func TestHostKeyCallbackStrictChangedKey(t *testing.T) {
	file := filepath.Join(t.TempDir(), "known_hosts")
	writeFile(t, file, knownHostsEntry(testHostAddr, hostKeySigner(t).PublicKey()))

	cb := newHostKeyCallback(t, atcssh.HostKeyPolicyStrict, file)
	err := cb(testHostAddr, testRemote, hostKeySigner(t).PublicKey())
	requireErrContains(t, err, testHostAddr, file, "verification failed")
}

// strict + missing known_hosts file reports a clear, actionable error.
func TestHostKeyCallbackStrictMissingKnownHostsFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), ".ssh", "known_hosts")

	_, err := atcssh.HostKeyCallback(atcssh.HostKeyPolicyStrict, file, &sync.Mutex{})
	requireErrContains(t, err, file, "does not exist", "accept-new")
}

// accept-new + unknown host accepts the key and persists the normalized
// address with a 0600 file inside a 0700 directory.
func TestHostKeyCallbackAcceptNewPersistsUnknownHost(t *testing.T) {
	key := hostKeySigner(t)
	file := filepath.Join(t.TempDir(), ".ssh", "known_hosts")

	cb := newHostKeyCallback(t, atcssh.HostKeyPolicyAcceptNew, file)
	if err := cb(testHostAddr, testRemote, key.PublicKey()); err != nil {
		t.Fatalf("accept-new should accept an unknown host: %v", err)
	}

	want := knownHostsEntry(testHostAddr, key.PublicKey())
	if got := readFile(t, file); got != want {
		t.Errorf("unexpected known_hosts content:\n got %q\nwant %q", got, want)
	}
	if !strings.Contains(want, knownhosts.Normalize(testHostAddr)) {
		t.Fatalf("test bug: expected line %q to contain normalized address %q", want, knownhosts.Normalize(testHostAddr))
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
}

// accept-new + changed key rejects it and leaves the file untouched.
func TestHostKeyCallbackAcceptNewChangedKey(t *testing.T) {
	file := filepath.Join(t.TempDir(), "known_hosts")
	writeFile(t, file, knownHostsEntry(testHostAddr, hostKeySigner(t).PublicKey()))
	before := readFile(t, file)

	cb := newHostKeyCallback(t, atcssh.HostKeyPolicyAcceptNew, file)
	err := cb(testHostAddr, testRemote, hostKeySigner(t).PublicKey())
	requireErrContains(t, err, testHostAddr, file, "verification failed")

	if after := readFile(t, file); after != before {
		t.Errorf("accept-new must not rewrite known_hosts on a changed key:\nbefore %q\nafter  %q", before, after)
	}
}

// accept-new + unwritable known_hosts fails the connection instead of
// silently accepting the key.
func TestHostKeyCallbackAcceptNewUnwritableKnownHosts(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "known_hosts")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("failed to chmod %s: %v", dir, err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	cb := newHostKeyCallback(t, atcssh.HostKeyPolicyAcceptNew, file)
	err := cb(testHostAddr, testRemote, hostKeySigner(t).PublicKey())
	requireErrContains(t, err, testHostAddr, file, "could not be saved")

	if _, statErr := os.Stat(file); !os.IsNotExist(statErr) {
		t.Errorf("expected no known_hosts file to be created, stat error: %v", statErr)
	}
}

// ignore accepts a changed key (explicitly insecure) and needs no file.
func TestHostKeyCallbackIgnoreAcceptsChangedKey(t *testing.T) {
	file := filepath.Join(t.TempDir(), "known_hosts")
	writeFile(t, file, knownHostsEntry(testHostAddr, hostKeySigner(t).PublicKey()))

	cb := newHostKeyCallback(t, atcssh.HostKeyPolicyIgnore, file)
	if err := cb(testHostAddr, testRemote, hostKeySigner(t).PublicKey()); err != nil {
		t.Fatalf("ignore should accept a changed host key: %v", err)
	}
}

// Empty and unknown policy values behave like accept-new at the callback level.
func TestHostKeyCallbackEmptyAndUnknownFallBackToAcceptNew(t *testing.T) {
	for _, policy := range []string{"", "   ", "bogus"} {
		t.Run(fmt.Sprintf("policy %q", policy), func(t *testing.T) {
			key := hostKeySigner(t)
			file := filepath.Join(t.TempDir(), "known_hosts")

			cb := newHostKeyCallback(t, policy, file)
			if err := cb(testHostAddr, testRemote, key.PublicKey()); err != nil {
				t.Fatalf("policy %q should behave like accept-new: %v", policy, err)
			}

			if got, want := readFile(t, file), knownHostsEntry(testHostAddr, key.PublicKey()); got != want {
				t.Errorf("expected accept-new persistence for policy %q, got %q", policy, got)
			}
		})
	}
}

// @cert-authority lines accept host certificates, and only for the CA that
// actually signed the certificate.
func TestHostKeyCallbackCertificateAuthority(t *testing.T) {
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

	file := filepath.Join(t.TempDir(), "known_hosts")
	writeFile(t, file, certAuthorityEntry(testHostAddr, caSigner.PublicKey()))

	cb := newHostKeyCallback(t, atcssh.HostKeyPolicyStrict, file)
	if err := cb(testHostAddr, testRemote, certSigner.PublicKey()); err != nil {
		t.Fatalf("strict should accept a host certificate signed by the trusted CA: %v", err)
	}

	writeFile(t, file, certAuthorityEntry(testHostAddr, hostKeySigner(t).PublicKey()))
	cb = newHostKeyCallback(t, atcssh.HostKeyPolicyStrict, file)
	requireErrContains(t, cb(testHostAddr, testRemote, certSigner.PublicKey()), testHostAddr)
}

// A malformed known_hosts line is a clear error, never a panic.
func TestHostKeyCallbackMalformedKnownHosts(t *testing.T) {
	file := filepath.Join(t.TempDir(), "known_hosts")
	writeFile(t, file, "this is not a known_hosts line\n")

	_, err := atcssh.HostKeyCallback(atcssh.HostKeyPolicyStrict, file, &sync.Mutex{})
	requireErrContains(t, err, file)
}

// The datacenter-wide settings names are defined once in pkg/ssh; the SSH
// connection plugin aliases these exact constants.
func TestSettingsConstants(t *testing.T) {
	if atcssh.SettingsPageID != "connection/ssh" {
		t.Errorf("SettingsPageID = %q, want %q", atcssh.SettingsPageID, "connection/ssh")
	}
	if atcssh.SettingHostKeyPolicy != "hostKeyPolicy" {
		t.Errorf("SettingHostKeyPolicy = %q, want %q", atcssh.SettingHostKeyPolicy, "hostKeyPolicy")
	}
}

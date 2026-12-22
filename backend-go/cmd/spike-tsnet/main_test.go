package main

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

	atcssh "air-traffic-control/backend/pkg/ssh"
)

// testHostAddr is the client-visible address used by the callback tests; the
// matching remote address keeps knownhosts' host:port parsing happy.
const testHostAddr = "127.0.0.1:2222"

var testRemote = &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 2222}

// testSigner generates an ed25519 SSH key signer for mock host keys.
func testSigner(t *testing.T) ssh.Signer {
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

func TestParseHostKeyPolicy(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "accept-new", input: atcssh.HostKeyPolicyAcceptNew, want: atcssh.HostKeyPolicyAcceptNew},
		{name: "strict", input: atcssh.HostKeyPolicyStrict, want: atcssh.HostKeyPolicyStrict},
		{name: "ignore", input: atcssh.HostKeyPolicyIgnore, want: atcssh.HostKeyPolicyIgnore},
		{name: "empty defaults to accept-new", input: "", want: atcssh.HostKeyPolicyAcceptNew},
		{name: "whitespace defaults to accept-new", input: "   ", want: atcssh.HostKeyPolicyAcceptNew},
		{name: "surrounding whitespace is trimmed", input: " strict ", want: atcssh.HostKeyPolicyStrict},
		{name: "invalid", input: "bogus", wantErr: true},
		{name: "case sensitive", input: "ACCEPT-NEW", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseHostKeyPolicy(tt.input)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("parseHostKeyPolicy(%q) = %q, expected an error", tt.input, got)
				}
				if !strings.Contains(err.Error(), tt.input) {
					t.Errorf("error should name the invalid value %q, got %v", tt.input, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseHostKeyPolicy(%q): %v", tt.input, err)
			}
			if got != tt.want {
				t.Errorf("parseHostKeyPolicy(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestResolveKnownHostsFileDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	got, err := resolveKnownHostsFile("")
	if err != nil {
		t.Fatalf("resolveKnownHostsFile(\"\"): %v", err)
	}
	want := filepath.Join(home, ".ssh", "known_hosts")
	if got != want {
		t.Errorf("resolveKnownHostsFile(\"\") = %q, want %q", got, want)
	}
}

func TestResolveKnownHostsFileOverride(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	override := filepath.Join(t.TempDir(), "custom_known_hosts")

	got, err := resolveKnownHostsFile(override)
	if err != nil {
		t.Fatalf("resolveKnownHostsFile(%q): %v", override, err)
	}
	if got != override {
		t.Errorf("resolveKnownHostsFile(%q) = %q, want the override unchanged", override, got)
	}
}

func TestResolveKnownHostsFileMissingHome(t *testing.T) {
	t.Setenv("HOME", "")

	got, err := resolveKnownHostsFile("")
	if err == nil {
		t.Fatalf("resolveKnownHostsFile(\"\") = %q, expected an error for a missing home directory", got)
	}
	if !strings.Contains(err.Error(), "known_hosts") {
		t.Errorf("error should mention known_hosts, got %v", err)
	}
}

func TestBuildHostKeyCallbackAcceptNew(t *testing.T) {
	file := filepath.Join(t.TempDir(), ".ssh", "known_hosts")

	cb, err := buildHostKeyCallback(atcssh.HostKeyPolicyAcceptNew, file)
	if err != nil {
		t.Fatalf("buildHostKeyCallback(accept-new, %q): %v", file, err)
	}

	server := testSigner(t)
	if err := cb(testHostAddr, testRemote, server.PublicKey()); err != nil {
		t.Fatalf("accept-new should accept an unknown host: %v", err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("accept-new should persist the new host key: %v", err)
	}
	if want := knownHostsEntry(testHostAddr, server.PublicKey()); string(data) != want {
		t.Errorf("unexpected known_hosts content:\n got %q\nwant %q", data, want)
	}

	// A second connection (fresh callback, like a new process) trusts the
	// persisted key but must reject a different key for the same host.
	cb, err = buildHostKeyCallback(atcssh.HostKeyPolicyAcceptNew, file)
	if err != nil {
		t.Fatalf("buildHostKeyCallback(accept-new, %q) for the second connection: %v", file, err)
	}
	if err := cb(testHostAddr, testRemote, server.PublicKey()); err != nil {
		t.Fatalf("accept-new should accept the persisted host key: %v", err)
	}
	if err := cb(testHostAddr, testRemote, testSigner(t).PublicKey()); err == nil {
		t.Fatal("accept-new must reject a changed host key")
	}
	if after, err := os.ReadFile(file); err != nil || string(after) != string(data) {
		t.Errorf("accept-new must not rewrite known_hosts on a changed key (err=%v)", err)
	}
}

func TestBuildHostKeyCallbackStrictRejectsUnknownHost(t *testing.T) {
	file := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatalf("failed to create known_hosts: %v", err)
	}

	cb, err := buildHostKeyCallback(atcssh.HostKeyPolicyStrict, file)
	if err != nil {
		t.Fatalf("buildHostKeyCallback(strict, %q): %v", file, err)
	}
	if err := cb(testHostAddr, testRemote, testSigner(t).PublicKey()); err == nil {
		t.Fatal("strict must reject an unknown host")
	}
}

func TestBuildHostKeyCallbackIgnore(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	cb, err := buildHostKeyCallback(atcssh.HostKeyPolicyIgnore, "")
	if err != nil {
		t.Fatalf("buildHostKeyCallback(ignore, \"\"): %v", err)
	}
	if err := cb(testHostAddr, testRemote, testSigner(t).PublicKey()); err != nil {
		t.Fatalf("ignore should accept any host key: %v", err)
	}
}

func TestBuildHostKeyCallbackInvalidPolicy(t *testing.T) {
	if _, err := buildHostKeyCallback("bogus", ""); err == nil {
		t.Fatal("an invalid policy must be an error, not a silent fallback")
	}
}

func TestBuildHostKeyCallbackMissingHome(t *testing.T) {
	t.Setenv("HOME", "")

	if _, err := buildHostKeyCallback(atcssh.HostKeyPolicyAcceptNew, ""); err == nil {
		t.Fatal("a missing home directory must fail instead of dialing unverified")
	}
}

func TestLoopbackClientConfigPinsServerKey(t *testing.T) {
	server := testSigner(t)
	cfg := loopbackClientConfig(server.PublicKey())

	if cfg.HostKeyCallback == nil {
		t.Fatal("loopback client config must set a host key callback")
	}
	if err := cfg.HostKeyCallback(testHostAddr, testRemote, server.PublicKey()); err != nil {
		t.Fatalf("loopback callback should accept the server's own key: %v", err)
	}
	if err := cfg.HostKeyCallback(testHostAddr, testRemote, testSigner(t).PublicKey()); err == nil {
		t.Fatal("loopback callback must reject a key the mock server does not present")
	}
}

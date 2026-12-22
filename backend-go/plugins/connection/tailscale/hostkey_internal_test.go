package tailscale

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"air-traffic-control/backend/pkg/plugin"
	atcssh "air-traffic-control/backend/pkg/ssh"
)

// testHostAddr is the client-visible host address used by the callback tests.
const testHostAddr = "127.0.0.1:2222"

func testRemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 2222}
}

func testSigner(t *testing.T) ssh.Signer {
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

func knownHostsLine(addr string, key ssh.PublicKey) string {
	return knownhosts.Line([]string{knownhosts.Normalize(addr)}, key) + "\n"
}

// TestResolveHostKeyPolicy pins the precedence shared with the SSH connection
// plugin: per-host override, then the connection/ssh setting, then accept-new.
func TestResolveHostKeyPolicy(t *testing.T) {
	cases := []struct {
		name      string
		overrides map[string]string
		stored    map[string]any
		want      string
	}{
		{name: "default is accept-new", want: atcssh.HostKeyPolicyAcceptNew},
		{
			name:      "strict override wins over a stored setting",
			overrides: map[string]string{atcssh.OverrideHostKeyPolicy: atcssh.HostKeyPolicyStrict},
			stored:    map[string]any{hostKeyPolicyField: atcssh.HostKeyPolicyIgnore},
			want:      atcssh.HostKeyPolicyStrict,
		},
		{
			name:      "ignore override wins",
			overrides: map[string]string{atcssh.OverrideHostKeyPolicy: atcssh.HostKeyPolicyIgnore},
			want:      atcssh.HostKeyPolicyIgnore,
		},
		{
			name:      "unknown override falls back to accept-new",
			overrides: map[string]string{atcssh.OverrideHostKeyPolicy: "bogus"},
			stored:    map[string]any{hostKeyPolicyField: atcssh.HostKeyPolicyStrict},
			want:      atcssh.HostKeyPolicyAcceptNew,
		},
		{
			name:   "stored setting is used without an override",
			stored: map[string]any{hostKeyPolicyField: atcssh.HostKeyPolicyStrict},
			want:   atcssh.HostKeyPolicyStrict,
		},
		{
			name:   "unknown stored setting falls back to accept-new",
			stored: map[string]any{hostKeyPolicyField: "bogus"},
			want:   atcssh.HostKeyPolicyAcceptNew,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.stored != nil {
				store := withSettingsStore(t)
				if err := store.Save(hostKeySettingsPageID, tc.stored); err != nil {
					t.Fatalf("save settings: %v", err)
				}
			}
			got := resolveHostKeyPolicy(plugin.HostFacts{Overrides: tc.overrides})
			if got != tc.want {
				t.Fatalf("resolveHostKeyPolicy = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestResolveKnownHostsFile covers the override, the ~/.ssh default and a
// missing home directory, which must be an error rather than an unverified dial.
func TestResolveKnownHostsFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	got, err := resolveKnownHostsFile(plugin.HostFacts{})
	if err != nil {
		t.Fatalf("resolveKnownHostsFile: %v", err)
	}
	if want := filepath.Join(home, ".ssh", "known_hosts"); got != want {
		t.Fatalf("default known_hosts = %q, want %q", got, want)
	}

	override := filepath.Join(t.TempDir(), "custom_known_hosts")
	got, err = resolveKnownHostsFile(plugin.HostFacts{Overrides: map[string]string{
		atcssh.OverrideKnownHostsFile: override,
	}})
	if err != nil {
		t.Fatalf("resolveKnownHostsFile with override: %v", err)
	}
	if got != override {
		t.Fatalf("override known_hosts = %q, want %q", got, override)
	}

	t.Setenv("HOME", "")
	if _, err := resolveKnownHostsFile(plugin.HostFacts{}); err == nil {
		t.Fatal("a missing home directory must be an error, not an unverified default")
	}
}

// TestHostKeyCallbackDefaultAcceptNewAppends proves the default path records an
// unknown key in ~/.ssh/known_hosts with OpenSSH permissions, then accepts it.
func TestHostKeyCallbackDefaultAcceptNewAppends(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	signer := testSigner(t)

	cb, err := hostKeyCallbackForHost(plugin.HostFacts{})
	if err != nil {
		t.Fatalf("hostKeyCallbackForHost: %v", err)
	}
	if err := cb(testHostAddr, testRemoteAddr(), signer.PublicKey()); err != nil {
		t.Fatalf("accept-new must accept and record an unknown key: %v", err)
	}

	file := filepath.Join(home, ".ssh", "known_hosts")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read default known_hosts: %v", err)
	}
	if want := knownHostsLine(testHostAddr, signer.PublicKey()); string(data) != want {
		t.Errorf("known_hosts content = %q, want %q", data, want)
	}
	if info, err := os.Stat(file); err != nil {
		t.Fatalf("stat known_hosts: %v", err)
	} else if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("known_hosts mode = %04o, want 0600", perm)
	}
	if info, err := os.Stat(filepath.Dir(file)); err != nil {
		t.Fatalf("stat .ssh: %v", err)
	} else if perm := info.Mode().Perm(); perm != 0o700 {
		t.Errorf(".ssh mode = %04o, want 0700", perm)
	}

	if err := cb(testHostAddr, testRemoteAddr(), signer.PublicKey()); err != nil {
		t.Fatalf("a recorded key must pass on the next connection: %v", err)
	}
}

// TestHostKeyCallbackAcceptNewRejectsChangedKey is the man-in-the-middle case:
// a different key for a known host is rejected and nothing is written. It fails
// if the callback ever degrades to ssh.InsecureIgnoreHostKey.
func TestHostKeyCallbackAcceptNewRejectsChangedKey(t *testing.T) {
	file := filepath.Join(t.TempDir(), "known_hosts")
	trusted := testSigner(t)
	line := knownHostsLine(testHostAddr, trusted.PublicKey())
	if err := os.WriteFile(file, []byte(line), 0o600); err != nil {
		t.Fatalf("write known_hosts: %v", err)
	}

	cb, err := hostKeyCallbackForHost(plugin.HostFacts{Overrides: map[string]string{
		atcssh.OverrideKnownHostsFile: file,
	}})
	if err != nil {
		t.Fatalf("hostKeyCallbackForHost: %v", err)
	}
	if err := cb(testHostAddr, testRemoteAddr(), testSigner(t).PublicKey()); err == nil {
		t.Fatal("a changed host key must be rejected")
	}

	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read known_hosts: %v", err)
	}
	if string(data) != line {
		t.Errorf("a rejected key must not be written: known_hosts = %q, want %q", data, line)
	}
}

// TestHostKeyCallbackStrictRejectsUnknownKey proves strict does not trust an
// unseen host even when known_hosts exists.
func TestHostKeyCallbackStrictRejectsUnknownKey(t *testing.T) {
	file := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(file, []byte(knownHostsLine("other-host:22", testSigner(t).PublicKey())), 0o600); err != nil {
		t.Fatalf("write known_hosts: %v", err)
	}

	cb, err := hostKeyCallbackForHost(plugin.HostFacts{Overrides: map[string]string{
		atcssh.OverrideHostKeyPolicy:  atcssh.HostKeyPolicyStrict,
		atcssh.OverrideKnownHostsFile: file,
	}})
	if err != nil {
		t.Fatalf("hostKeyCallbackForHost: %v", err)
	}
	if err := cb(testHostAddr, testRemoteAddr(), testSigner(t).PublicKey()); err == nil {
		t.Fatal("strict must reject an unknown host key")
	}
}

// TestHostKeyCallbackIgnoreAcceptsAnyKey keeps the explicit escape hatch
// self-contained: it never reads known_hosts, so a malformed file cannot fail it.
func TestHostKeyCallbackIgnoreAcceptsAnyKey(t *testing.T) {
	file := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(file, []byte("not a known_hosts line\n"), 0o600); err != nil {
		t.Fatalf("write known_hosts: %v", err)
	}

	cb, err := hostKeyCallbackForHost(plugin.HostFacts{Overrides: map[string]string{
		atcssh.OverrideHostKeyPolicy:  atcssh.HostKeyPolicyIgnore,
		atcssh.OverrideKnownHostsFile: file,
	}})
	if err != nil {
		t.Fatalf("ignore must not read known_hosts: %v", err)
	}
	if err := cb(testHostAddr, testRemoteAddr(), testSigner(t).PublicKey()); err != nil {
		t.Fatalf("ignore must accept any key: %v", err)
	}
}

// TestHostKeyCallbackMalformedKnownHostsFailsClosed proves a bad file is a
// construction error instead of a silent fallback to ignore.
func TestHostKeyCallbackMalformedKnownHostsFailsClosed(t *testing.T) {
	file := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(file, []byte("not a known_hosts line\n"), 0o600); err != nil {
		t.Fatalf("write known_hosts: %v", err)
	}

	_, err := hostKeyCallbackForHost(plugin.HostFacts{Overrides: map[string]string{
		atcssh.OverrideKnownHostsFile: file,
	}})
	if err == nil || !strings.Contains(err.Error(), file) {
		t.Fatalf("expected a malformed known_hosts error naming %s, got %v", file, err)
	}
}

// TestGetClientFailsClosedOnHostKeyError wires the helper into GetClient: a
// callback that cannot be built aborts before dialing.
func TestGetClientFailsClosedOnHostKeyError(t *testing.T) {
	file := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(file, []byte("not a known_hosts line\n"), 0o600); err != nil {
		t.Fatalf("write known_hosts: %v", err)
	}

	p := New()
	p.SetDialer(failingDialer{err: errors.New("must not dial")})

	_, err := p.GetClient(plugin.HostFacts{
		HostRoute: "100.64.0.1",
		Overrides: map[string]string{atcssh.OverrideKnownHostsFile: file},
	})
	if err == nil || !strings.Contains(err.Error(), "host key verification") {
		t.Fatalf("GetClient error = %v, want the host key construction failure", err)
	}
	if strings.Contains(err.Error(), "must not dial") {
		t.Fatal("GetClient dialed although the host key callback could not be built")
	}
}

package ssh_test

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"air-traffic-control/backend/pkg/plugin"
	atcssh "air-traffic-control/backend/pkg/ssh"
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

// knownHostsEntry renders the exact known_hosts line for addr and key.
func knownHostsEntry(addr string, key ssh.PublicKey) string {
	return knownhosts.Line([]string{knownhosts.Normalize(addr)}, key) + "\n"
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write %s: %v", path, err)
	}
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

// The plugin's settings names are aliases of the shared pkg/ssh definitions,
// so the datacenter-wide page and field cannot drift between SSH clients.
func TestHostKeySettingsAliases(t *testing.T) {
	if sshplugin.SettingsPageID != atcssh.SettingsPageID {
		t.Errorf("SettingsPageID = %q, want %q", sshplugin.SettingsPageID, atcssh.SettingsPageID)
	}
	if sshplugin.FieldHostKeyPolicy != atcssh.SettingHostKeyPolicy {
		t.Errorf("FieldHostKeyPolicy = %q, want %q", sshplugin.FieldHostKeyPolicy, atcssh.SettingHostKeyPolicy)
	}
}

// The datacenter-wide setting is honored, and a per-host override wins over
// it. The callback semantics themselves live in pkg/ssh/hostkey_test.go.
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

package ssh_test

import (
	"net"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/secrets"
	sshplugin "air-traffic-control/backend/plugins/connection/ssh"
)

// TestGetClient_BuildClientConfigError covers the early return when credential
// resolution fails before any network connection is attempted.
func TestGetClient_BuildClientConfigError(t *testing.T) {
	prev := secrets.Default()
	secrets.SetDefault(nil)
	t.Cleanup(func() { secrets.SetDefault(prev) })

	p := sshplugin.New()
	_, err := p.GetClient(plugin.HostFacts{
		HostRoute: "127.0.0.1",
		Overrides: map[string]string{"vaultSecretId": "missing_secret"},
	})
	if err == nil || !strings.Contains(err.Error(), "resolver is not configured") {
		t.Fatalf("expected the vault resolver error to surface from GetClient, got %v", err)
	}
}

// TestGetClient_HandshakeWithoutCredentials covers the diagnostic hint added
// when the SSH handshake fails and the client offered no auth method at all.
func TestGetClient_HandshakeWithoutCredentials(t *testing.T) {
	addr, cleanup := startMockSSHServer(t, false)
	defer cleanup()

	t.Setenv("SSH_AUTH_SOCK", filepath.Join(t.TempDir(), "missing.sock"))
	installSettingsStore(t, map[string]any{sshplugin.FieldAgentForwarding: false})

	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("failed to split mock server address %q: %v", addr, err)
	}
	p := sshplugin.New()
	_, err = p.GetClient(plugin.HostFacts{
		HostRoute: host,
		Overrides: map[string]string{"port": port},
	})
	if err == nil || !strings.Contains(err.Error(), "no credential offered") {
		t.Fatalf("expected the no-credential handshake hint, got %v", err)
	}
	if !strings.Contains(err.Error(), "vaultSecretId") || !strings.Contains(err.Error(), "tailscale-ssh") {
		t.Errorf("expected the hint to name the available credential paths, got %v", err)
	}
}

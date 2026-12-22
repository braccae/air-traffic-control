package nodeapi

import (
	"path/filepath"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/ssh"
)

// TestNodeSSHConfigHostKeyDefaults pins the node SSH defaults: host keys are
// verified with accept-new against ~/.ssh/known_hosts, never ignored.
func TestNodeSSHConfigHostKeyDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	cfg := nodeSSHConfig(NewObject(), "192.0.2.10", 22, "core", "", "", time.Second)
	if cfg.HostKeyPolicy != ssh.HostKeyPolicyAcceptNew {
		t.Errorf("HostKeyPolicy = %q, want %q", cfg.HostKeyPolicy, ssh.HostKeyPolicyAcceptNew)
	}
	if want := filepath.Join(home, ".ssh", "known_hosts"); cfg.KnownHostsFile != want {
		t.Errorf("KnownHostsFile = %q, want %q", cfg.KnownHostsFile, want)
	}
}

// TestNodeSSHConfigHostKeyOverrides pins per-key precedence: pluginOverrides
// wins over the legacy overrides map, which wins over the defaults.
func TestNodeSSHConfigHostKeyOverrides(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	node := NewObject()
	if err := node.SetJSON("overrides", map[string]string{
		"hostKeyPolicy":  "strict",
		"knownHostsFile": "/legacy/known_hosts",
	}); err != nil {
		t.Fatalf("SetJSON(overrides): %v", err)
	}
	if err := node.SetJSON("pluginOverrides", map[string]string{
		"hostKeyPolicy": "ignore",
	}); err != nil {
		t.Fatalf("SetJSON(pluginOverrides): %v", err)
	}

	cfg := nodeSSHConfig(node, "192.0.2.10", 2222, "core", "", "", time.Second)
	if cfg.HostKeyPolicy != ssh.HostKeyPolicyIgnore {
		t.Errorf("HostKeyPolicy = %q, want the pluginOverrides value %q", cfg.HostKeyPolicy, ssh.HostKeyPolicyIgnore)
	}
	if cfg.KnownHostsFile != "/legacy/known_hosts" {
		t.Errorf("KnownHostsFile = %q, want the legacy overrides value", cfg.KnownHostsFile)
	}
	if cfg.Host != "192.0.2.10" || cfg.Port != 2222 || cfg.User != "core" || cfg.Timeout != time.Second {
		t.Errorf("unexpected transport fields: %+v", cfg)
	}
}

// TestSSHTestConfigHostKeyDefaults pins the /api/ssh/test defaults to the same
// accept-new policy as the node SSH paths.
func TestSSHTestConfigHostKeyDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	cfg := newSSHTestConfig(sshTestRequest{
		Host:          "192.0.2.10",
		Port:          22,
		SSHUser:       "core",
		VaultSecretID: " vault_ref ",
		AuthMethod:    " ssh ",
	}, 3*time.Second)
	if cfg.HostKeyPolicy != ssh.HostKeyPolicyAcceptNew {
		t.Errorf("HostKeyPolicy = %q, want %q", cfg.HostKeyPolicy, ssh.HostKeyPolicyAcceptNew)
	}
	if want := filepath.Join(home, ".ssh", "known_hosts"); cfg.KnownHostsFile != want {
		t.Errorf("KnownHostsFile = %q, want %q", cfg.KnownHostsFile, want)
	}
	if cfg.VaultSecretID != "vault_ref" || cfg.AuthMethod != "ssh" || cfg.Timeout != 3*time.Second {
		t.Errorf("unexpected transport fields: %+v", cfg)
	}
}

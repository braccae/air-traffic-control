package nodeapi

import (
	"path/filepath"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/ssh"
)

// installSettingsStore points the process-wide settings store at a temporary
// SQLite database seeded with the given connection/ssh values, restoring the
// previous store when the test finishes.
func installSettingsStore(t *testing.T, values map[string]any) {
	t.Helper()
	prev := plugin.GlobalSettingsStore()
	store, err := plugin.NewSettingsStore(filepath.Join(t.TempDir(), "settings.db"))
	if err != nil {
		t.Fatalf("failed to open settings store: %v", err)
	}
	if err := store.Save(ssh.SettingsPageID, values); err != nil {
		_ = store.Close()
		t.Fatalf("failed to seed settings store: %v", err)
	}
	plugin.SetGlobalSettingsStore(store)
	t.Cleanup(func() {
		plugin.SetGlobalSettingsStore(prev)
		_ = store.Close()
	})
}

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

// TestNodeSSHConfigHostKeyStoredPolicy pins the datacenter-wide precedence:
// with no node override the stored connection/ssh policy applies to both the
// node runner and /api/ssh/test, while a per-node override still wins and the
// known_hosts file keeps its override-or-default resolution.
func TestNodeSSHConfigHostKeyStoredPolicy(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	installSettingsStore(t, map[string]any{ssh.SettingHostKeyPolicy: ssh.HostKeyPolicyStrict})

	cfg := nodeSSHConfig(NewObject(), "192.0.2.10", 22, "core", "", "", time.Second)
	if cfg.HostKeyPolicy != ssh.HostKeyPolicyStrict {
		t.Errorf("HostKeyPolicy = %q, want the stored %q", cfg.HostKeyPolicy, ssh.HostKeyPolicyStrict)
	}
	if want := filepath.Join(home, ".ssh", "known_hosts"); cfg.KnownHostsFile != want {
		t.Errorf("KnownHostsFile = %q, want %q", cfg.KnownHostsFile, want)
	}

	testCfg := newSSHTestConfig(sshTestRequest{Host: "192.0.2.10", SSHUser: "core"}, time.Second)
	if testCfg.HostKeyPolicy != ssh.HostKeyPolicyStrict {
		t.Errorf("/api/ssh/test HostKeyPolicy = %q, want the stored %q", testCfg.HostKeyPolicy, ssh.HostKeyPolicyStrict)
	}

	for _, override := range []string{ssh.HostKeyPolicyAcceptNew, ssh.HostKeyPolicyIgnore} {
		node := NewObject()
		if err := node.SetJSON("pluginOverrides", map[string]string{
			ssh.OverrideHostKeyPolicy:  override,
			ssh.OverrideKnownHostsFile: "/custom/known_hosts",
		}); err != nil {
			t.Fatalf("SetJSON(pluginOverrides): %v", err)
		}
		cfg := nodeSSHConfig(node, "192.0.2.10", 22, "core", "", "", time.Second)
		if cfg.HostKeyPolicy != override {
			t.Errorf("override %q: HostKeyPolicy = %q, want the override to win", override, cfg.HostKeyPolicy)
		}
		if cfg.KnownHostsFile != "/custom/known_hosts" {
			t.Errorf("override %q: KnownHostsFile = %q, want the override to win", override, cfg.KnownHostsFile)
		}
	}
}

// TestNodeSSHConfigHostKeyInvalidValuesFailSafe pins the plugin's fail-safe:
// a non-empty invalid override resolves to accept-new without falling through
// to the stored strict value, and an invalid stored value resolves to
// accept-new as well.
func TestNodeSSHConfigHostKeyInvalidValuesFailSafe(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	installSettingsStore(t, map[string]any{ssh.SettingHostKeyPolicy: ssh.HostKeyPolicyStrict})

	node := NewObject()
	if err := node.SetJSON("overrides", map[string]string{ssh.OverrideHostKeyPolicy: "bogus"}); err != nil {
		t.Fatalf("SetJSON(overrides): %v", err)
	}
	if cfg := nodeSSHConfig(node, "192.0.2.10", 22, "core", "", "", time.Second); cfg.HostKeyPolicy != ssh.HostKeyPolicyAcceptNew {
		t.Errorf("invalid override: HostKeyPolicy = %q, want %q (not the stored strict)", cfg.HostKeyPolicy, ssh.HostKeyPolicyAcceptNew)
	}

	installSettingsStore(t, map[string]any{ssh.SettingHostKeyPolicy: "bogus"})
	if cfg := nodeSSHConfig(NewObject(), "192.0.2.10", 22, "core", "", "", time.Second); cfg.HostKeyPolicy != ssh.HostKeyPolicyAcceptNew {
		t.Errorf("invalid stored value: HostKeyPolicy = %q, want %q", cfg.HostKeyPolicy, ssh.HostKeyPolicyAcceptNew)
	}
	if cfg := newSSHTestConfig(sshTestRequest{}, time.Second); cfg.HostKeyPolicy != ssh.HostKeyPolicyAcceptNew {
		t.Errorf("invalid stored value: /api/ssh/test HostKeyPolicy = %q, want %q", cfg.HostKeyPolicy, ssh.HostKeyPolicyAcceptNew)
	}
}

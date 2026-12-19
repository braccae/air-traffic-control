package ssh_test

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	sshplugin "air-traffic-control/backend/plugins/connection/ssh"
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
	if err := store.Save(sshplugin.SettingsPageID, values); err != nil {
		_ = store.Close()
		t.Fatalf("failed to seed settings store: %v", err)
	}
	plugin.SetGlobalSettingsStore(store)
	t.Cleanup(func() {
		plugin.SetGlobalSettingsStore(prev)
		_ = store.Close()
	})
}

func TestBuildClientConfig_OutOfRangePersistedDefaultsFallBack(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", startAgentSocket(t))

	for _, port := range []any{0, 70000} {
		t.Run("port "+fmt.Sprint(port), func(t *testing.T) {
			installSettingsStore(t, map[string]any{
				sshplugin.FieldDefaultPort:        port,
				sshplugin.FieldConnectTimeoutSecs: 0,
			})

			cfg, err := sshplugin.BuildClientConfig(plugin.HostFacts{})
			if err != nil {
				t.Fatalf("BuildClientConfig failed: %v", err)
			}
			if want := time.Duration(sshplugin.DefaultTimeoutSeconds) * time.Second; cfg.Timeout != want {
				t.Errorf("expected non-positive timeout setting to fall back to %v, got %v", want, cfg.Timeout)
			}

			data, err := sshplugin.New().Read(context.Background(), &fakeSSHRunner{output: "OpenSSH_9.6p1"}, plugin.HostFacts{HostRoute: "host-a"})
			if err != nil {
				t.Fatalf("Read failed: %v", err)
			}
			info := data.(map[string]any)["ssh"].(map[string]any)
			if info["port"] != sshplugin.DefaultPort {
				t.Errorf("expected out-of-range persisted port %v to fall back to %d, got %v", port, sshplugin.DefaultPort, info["port"])
			}
		})
	}
}

func TestBuildClientConfig_ValidPersistedDefaultsAreHonored(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", startAgentSocket(t))
	installSettingsStore(t, map[string]any{
		sshplugin.FieldDefaultPort:        2222,
		sshplugin.FieldConnectTimeoutSecs: 3,
		sshplugin.FieldDefaultUser:        "ops",
	})

	cfg, err := sshplugin.BuildClientConfig(plugin.HostFacts{})
	if err != nil {
		t.Fatalf("BuildClientConfig failed: %v", err)
	}
	if cfg.User != "ops" {
		t.Errorf("expected persisted user %q, got %q", "ops", cfg.User)
	}
	if want := 3 * time.Second; cfg.Timeout != want {
		t.Errorf("expected persisted timeout %v, got %v", want, cfg.Timeout)
	}

	data, err := sshplugin.New().Read(context.Background(), &fakeSSHRunner{output: "OpenSSH_9.6p1"}, plugin.HostFacts{HostRoute: "host-a"})
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	info := data.(map[string]any)["ssh"].(map[string]any)
	if info["port"] != 2222 {
		t.Errorf("expected persisted port 2222, got %v", info["port"])
	}
}

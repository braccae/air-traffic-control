package proxmox

import (
	"path/filepath"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestConfigFromFactsFallsBackWhenDefaultPortIsNonPositive(t *testing.T) {
	old := plugin.GlobalSettingsStore()
	store, err := plugin.NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("open settings store: %v", err)
	}
	t.Cleanup(func() {
		plugin.SetGlobalSettingsStore(old)
		_ = store.Close()
	})
	plugin.SetGlobalSettingsStore(store)
	if err := store.Save(SettingsPageID, map[string]any{FieldDefaultAPIPort: "0"}); err != nil {
		t.Fatalf("save default port: %v", err)
	}

	cfg := configFromFacts(plugin.HostFacts{HostRoute: "10.0.0.1"})
	if cfg.Port != DefaultAPIPort {
		t.Errorf("non-positive default port must fall back to %d, got %d", DefaultAPIPort, cfg.Port)
	}
}

package local_test

import (
	"path/filepath"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	localplugin "air-traffic-control/backend/plugins/connection/local"
)

// installGlobalSettingsStore wires a temporary SQLite settings store as the
// process-wide store and restores the previous one when the test ends.
func installGlobalSettingsStore(t *testing.T) *plugin.SettingsStore {
	t.Helper()
	old := plugin.GlobalSettingsStore()
	store, err := plugin.NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("failed to open temporary settings store: %v", err)
	}
	plugin.SetGlobalSettingsStore(store)
	t.Cleanup(func() {
		plugin.SetGlobalSettingsStore(old)
		_ = store.Close()
	})
	return store
}

func TestSettingsPage_ReturnsCategorizedPage(t *testing.T) {
	p := localplugin.New()
	page := p.SettingsPage()

	if page.ID != localplugin.SettingsPageID {
		t.Errorf("page ID = %q, want %q", page.ID, localplugin.SettingsPageID)
	}
	want := map[string]bool{
		localplugin.FieldDefaultShell:        false,
		localplugin.FieldCommandTimeoutSecs:  false,
		localplugin.FieldWorkingDir:          false,
		localplugin.FieldAllowRemoteOverride: false,
		localplugin.FieldEnvironmentVaultVar: false,
	}
	for _, f := range page.Fields {
		if _, ok := want[f.Name]; ok {
			want[f.Name] = true
		}
	}
	for name, found := range want {
		if !found {
			t.Errorf("expected settings page to declare field %q", name)
		}
	}
}

func TestEffectiveShellAndTimeout_FromGlobalStore(t *testing.T) {
	store := installGlobalSettingsStore(t)
	save := func(values map[string]any) {
		t.Helper()
		if err := store.Save(localplugin.SettingsPageID, values); err != nil {
			t.Fatalf("failed to save settings: %v", err)
		}
	}

	save(map[string]any{
		localplugin.FieldDefaultShell:       "bash",
		localplugin.FieldCommandTimeoutSecs: 45,
	})
	if got := localplugin.EffectiveShell(); got != "bash" {
		t.Errorf("EffectiveShell() = %q, want %q", got, "bash")
	}
	if got := localplugin.EffectiveTimeout(); got != 45*time.Second {
		t.Errorf("EffectiveTimeout() = %v, want 45s", got)
	}

	// Unknown shells fall back to the default shell.
	save(map[string]any{localplugin.FieldDefaultShell: "fish"})
	if got := localplugin.EffectiveShell(); got != localplugin.DefaultShell {
		t.Errorf("EffectiveShell() = %q, want fallback %q", got, localplugin.DefaultShell)
	}

	// Non-positive timeouts fall back to the default timeout.
	save(map[string]any{localplugin.FieldCommandTimeoutSecs: 0})
	if got := localplugin.EffectiveTimeout(); got != 30*time.Second {
		t.Errorf("EffectiveTimeout() = %v, want fallback 30s", got)
	}
	save(map[string]any{localplugin.FieldCommandTimeoutSecs: -5})
	if got := localplugin.EffectiveTimeout(); got != 30*time.Second {
		t.Errorf("EffectiveTimeout() = %v, want fallback 30s", got)
	}
}

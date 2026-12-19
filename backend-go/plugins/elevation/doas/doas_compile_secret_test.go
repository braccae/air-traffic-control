package doas_test

import (
	"path/filepath"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/elevation/doas"
)

// installSettingsStore swaps the process-wide settings store for a fresh
// in-process SQLite store under t.TempDir and restores the previous store when
// the test finishes.
func installSettingsStore(t *testing.T) *plugin.SettingsStore {
	t.Helper()

	old := plugin.GlobalSettingsStore()
	store, err := plugin.NewSettingsStore(filepath.Join(t.TempDir(), "global-settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore: %v", err)
	}
	plugin.SetGlobalSettingsStore(store)
	t.Cleanup(func() {
		plugin.SetGlobalSettingsStore(old)
		if err := store.Close(); err != nil {
			t.Errorf("closing settings store: %v", err)
		}
	})
	return store
}

// TestDoasPlugin_CompileMasksStoredBecomePassVaultVar covers the Compile path
// where no vault variable is passed in the action options but the datacenter
// settings store already holds one, so the compiled TaskSpec must still mask it.
func TestDoasPlugin_CompileMasksStoredBecomePassVaultVar(t *testing.T) {
	store := installSettingsStore(t)
	const vaultVar = "vault_doas_become_pass"
	if err := store.Save(doas.SettingsPageID, map[string]any{
		doas.FieldBecomePassVaultVar: "  " + vaultVar + "  ",
	}); err != nil {
		t.Fatalf("Save stored vault variable: %v", err)
	}

	spec, err := doas.New().Compile(plugin.HostFacts{OSFamily: "openbsd"}, "elevate", map[string]any{
		"command": "rcctl restart sshd",
	})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	want := plugin.MaskedSecretValue(vaultVar)
	if got := spec.SecretsMasked[doas.FieldBecomePassVaultVar]; got != want {
		t.Errorf("SecretsMasked[%s] = %q, want %q", doas.FieldBecomePassVaultVar, got, want)
	}
	if masked := spec.SecretsMasked[doas.FieldBecomePassVaultVar]; masked == vaultVar || masked == "" {
		t.Errorf("stored vault variable was not masked: %q", masked)
	}
}

// TestDoasPlugin_CompileIgnoresStoredMaskAndEmptySecret makes sure the settings
// fallback only masks real secret material: an echoed mask placeholder or an
// empty stored value must not produce a SecretsMasked entry.
func TestDoasPlugin_CompileIgnoresStoredMaskAndEmptySecret(t *testing.T) {
	store := installSettingsStore(t)

	for name, stored := range map[string]string{
		"mask placeholder": plugin.MaskedSecretValue("vault_doas_become_pass"),
		"empty":            "   ",
	} {
		t.Run(name, func(t *testing.T) {
			if err := store.Save(doas.SettingsPageID, map[string]any{
				doas.FieldBecomePassVaultVar: stored,
			}); err != nil {
				t.Fatalf("Save stored value: %v", err)
			}

			spec, err := doas.New().Compile(plugin.HostFacts{OSFamily: "openbsd"}, "elevate", nil)
			if err != nil {
				t.Fatalf("Compile: %v", err)
			}
			if spec.SecretsMasked != nil {
				t.Errorf("SecretsMasked = %+v, want nil for stored value %q", spec.SecretsMasked, stored)
			}
		})
	}
}

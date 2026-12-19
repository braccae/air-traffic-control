package smb_test

import (
	"path/filepath"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/share/smb"
)

// installSettingsStore swaps in a real SQLite settings store for the duration
// of the test and restores the previous process-wide store afterwards.
func installSettingsStore(t *testing.T, values map[string]any) {
	t.Helper()
	previous := plugin.GlobalSettingsStore()
	store, err := plugin.NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore: %v", err)
	}
	if len(values) > 0 {
		if err := store.Save(smb.SettingsPageID, values); err != nil {
			t.Fatalf("Save settings: %v", err)
		}
	}
	plugin.SetGlobalSettingsStore(store)
	t.Cleanup(func() {
		plugin.SetGlobalSettingsStore(previous)
		if err := store.Close(); err != nil {
			t.Errorf("close settings store: %v", err)
		}
	})
}

func TestRequirementsDeclareSambaAndBuiltinCollection(t *testing.T) {
	req := smb.New().Requirements()
	for _, manager := range []string{"dnf", "apt", "apk"} {
		found := false
		for _, pkg := range req.HostPackages[manager] {
			if pkg == "samba" {
				found = true
			}
		}
		if !found {
			t.Errorf("expected %s host packages to require samba, got %v", manager, req.HostPackages[manager])
		}
	}
	foundCollection := false
	for _, collection := range req.ControllerCollections {
		if collection == "ansible.builtin" {
			foundCollection = true
		}
	}
	if !foundCollection {
		t.Errorf("expected ansible.builtin controller collection, got %v", req.ControllerCollections)
	}
}

func TestLegacySettingsPageMatchesCategorizedPage(t *testing.T) {
	p := smb.New()
	legacy := p.SettingsPage()
	if legacy.ID != smb.SettingsPageID {
		t.Errorf("legacy settings page ID = %q, want %q", legacy.ID, smb.SettingsPageID)
	}
	if len(legacy.Fields) == 0 {
		t.Error("expected legacy settings page to expose fields")
	}
	if legacy.ID != p.CategorizedSettingsPage().ID {
		t.Error("expected legacy and categorized settings pages to share an ID")
	}
}

func TestSettingsDefaultsFromStore(t *testing.T) {
	t.Run("configured values", func(t *testing.T) {
		installSettingsStore(t, map[string]any{
			smb.FieldDefaultWorkgroup:    "  ACME  ",
			smb.FieldDefaultValidUsers:   "alice bob",
			smb.FieldDefaultReadOnly:     true,
			smb.FieldDefaultGuestOk:      true,
			smb.FieldSmbPasswordVaultVar: "vault_default_pw",
		})

		if got := smb.WorkgroupDefault(); got != "ACME" {
			t.Errorf("WorkgroupDefault() = %q, want trimmed ACME", got)
		}
		if got := smb.ValidUsersDefault(); got != "alice bob" {
			t.Errorf("ValidUsersDefault() = %q", got)
		}
		if !smb.ReadOnlyDefault() {
			t.Error("expected ReadOnlyDefault() true")
		}
		if !smb.GuestOkDefault() {
			t.Error("expected GuestOkDefault() true")
		}
		if got, ok := smb.SmbPasswordVaultVar(); !ok || got != "vault_default_pw" {
			t.Errorf("SmbPasswordVaultVar() = (%q, %v), want vault_default_pw", got, ok)
		}
	})

	t.Run("masked secret is not returned", func(t *testing.T) {
		installSettingsStore(t, map[string]any{
			smb.FieldSmbPasswordVaultVar: plugin.SecretMaskPrefix + " (vault: hidden)",
		})

		if got, ok := smb.SmbPasswordVaultVar(); ok || got != "" {
			t.Errorf("expected masked secret to be hidden, got (%q, %v)", got, ok)
		}
	})
}

func TestCompileShareUsesDefaultVaultKey(t *testing.T) {
	installSettingsStore(t, map[string]any{
		smb.FieldSmbPasswordVaultVar: "vault_default_pw",
	})

	task, err := smb.New().Compile(linuxFacts, "share", map[string]any{
		"name": "defaults",
		"path": "/srv/defaults",
	})
	if err != nil {
		t.Fatalf("Compile returned error: %v", err)
	}
	if task.SecretsMasked["smb_password"] != "•••••••• (vault: vault_default_pw)" {
		t.Errorf("expected default vault key to be masked, got %+v", task.SecretsMasked)
	}

	task, err = smb.New().Compile(linuxFacts, "share", map[string]any{
		"name":     "override",
		"path":     "/srv/override",
		"password": "raw-secret",
	})
	if err != nil {
		t.Fatalf("Compile returned error: %v", err)
	}
	if task.SecretsMasked["smb_password"] != "••••••••" {
		t.Errorf("expected explicit password to win over the default vault key, got %+v", task.SecretsMasked)
	}
}

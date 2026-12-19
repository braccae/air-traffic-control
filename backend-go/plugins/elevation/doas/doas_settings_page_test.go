package doas_test

import (
	"testing"

	"air-traffic-control/backend/plugins/elevation/doas"
)

// TestDoasPlugin_SettingsPageLegacyAccessor covers the legacy plugin.SettingsPage
// accessor: it must hand back exactly the page embedded in the categorized
// settings declaration so older settings consumers see the same schema as v2
// callers.
func TestDoasPlugin_SettingsPageLegacyAccessor(t *testing.T) {
	p := doas.New()
	want := p.CategorizedSettingsPage().SettingsPage

	got := p.SettingsPage()
	if got.ID != doas.SettingsPageID || got.ID != want.ID {
		t.Fatalf("SettingsPage().ID = %q, want %q", got.ID, doas.SettingsPageID)
	}
	if got.Title != want.Title || got.Icon != want.Icon || got.Order != want.Order {
		t.Errorf("SettingsPage() header = %+v, want %+v", got, want)
	}
	if len(got.Fields) != len(want.Fields) {
		t.Fatalf("SettingsPage() has %d fields, want %d", len(got.Fields), len(want.Fields))
	}

	fields := make(map[string]bool, len(got.Fields))
	for _, f := range got.Fields {
		fields[f.Name] = true
	}
	for _, name := range []string{
		doas.FieldDefaultTargetUser,
		doas.FieldConfigPath,
		doas.FieldNonInteractive,
		doas.FieldKeepEnv,
		doas.FieldPersistAuth,
		doas.FieldBecomeFlags,
		doas.FieldBecomePassVaultVar,
	} {
		if !fields[name] {
			t.Errorf("SettingsPage() is missing field %q", name)
		}
	}
}

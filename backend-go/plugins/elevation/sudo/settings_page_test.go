package sudo_test

import (
	"testing"

	"air-traffic-control/backend/plugins/elevation/sudo"
)

// TestSudoPlugin_SettingsPageLegacyAccessor covers the legacy plugin.SettingsPage
// accessor: it must hand back exactly the page embedded in the categorized
// settings declaration so older settings consumers see the same schema as v2
// callers.
func TestSudoPlugin_SettingsPageLegacyAccessor(t *testing.T) {
	p := sudo.New()
	want := p.CategorizedSettingsPage().SettingsPage

	got := p.SettingsPage()
	if got.ID != sudo.SettingsPageID || got.ID != want.ID {
		t.Fatalf("SettingsPage().ID = %q, want %q", got.ID, sudo.SettingsPageID)
	}
	if got.Title == "" || got.Title != want.Title {
		t.Errorf("SettingsPage().Title = %q, want non-empty %q", got.Title, want.Title)
	}
	if got.Icon != want.Icon || got.Order != want.Order {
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
		sudo.FieldDefaultTargetUser,
		sudo.FieldNonInteractive,
		sudo.FieldPreserveEnv,
		sudo.FieldBecomeFlags,
		sudo.FieldSudoersDropInDir,
		sudo.FieldBecomePasswordSecret,
	} {
		if !fields[name] {
			t.Errorf("SettingsPage() is missing field %q", name)
		}
	}
}

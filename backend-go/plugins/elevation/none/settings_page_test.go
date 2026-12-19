package none_test

import (
	"reflect"
	"testing"

	"air-traffic-control/backend/plugins/elevation/none"
)

// TestNonePlugin_SettingsPageLegacyAccessor verifies that the legacy
// SettingsPage accessor returns exactly the page exposed through
// CategorizedSettingsPage, so older settings consumers keep seeing the same
// schema as newer categorized ones.
func TestNonePlugin_SettingsPageLegacyAccessor(t *testing.T) {
	p := none.New()

	legacy := p.SettingsPage()
	categorized := p.CategorizedSettingsPage().SettingsPage

	if !reflect.DeepEqual(legacy, categorized) {
		t.Errorf("SettingsPage() = %+v, want it to equal CategorizedSettingsPage().SettingsPage = %+v", legacy, categorized)
	}
	if legacy.ID != none.SettingsPageID {
		t.Errorf("SettingsPage().ID = %q, want %q", legacy.ID, none.SettingsPageID)
	}
	if legacy.ID == "" || legacy.Title == "" {
		t.Errorf("expected non-zero ID and title, got ID=%q Title=%q", legacy.ID, legacy.Title)
	}
}

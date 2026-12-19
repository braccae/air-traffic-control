package run0_test

import (
	"reflect"
	"testing"

	"air-traffic-control/backend/plugins/elevation/run0"
)

// TestRun0Plugin_SettingsPageLegacyAccessor verifies that the legacy
// plugin.SettingsPageProvider accessor returns exactly the page embedded in
// the categorized settings page, and that it is a populated page rather than
// a zero value.
func TestRun0Plugin_SettingsPageLegacyAccessor(t *testing.T) {
	p := run0.New()

	legacy := p.SettingsPage()
	cat := p.CategorizedSettingsPage()

	if legacy.ID == "" || legacy.Title == "" {
		t.Fatalf("SettingsPage() returned a zero page: %+v", legacy)
	}
	if legacy.ID != run0.SettingsPageID {
		t.Errorf("SettingsPage().ID = %q, want %q", legacy.ID, run0.SettingsPageID)
	}
	if !reflect.DeepEqual(legacy, cat.SettingsPage) {
		t.Errorf("SettingsPage() = %+v, want CategorizedSettingsPage().SettingsPage = %+v", legacy, cat.SettingsPage)
	}
}

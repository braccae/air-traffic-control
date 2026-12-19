package bootc

import (
	"testing"

	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

// TestSettingsPage_MatchesCategorizedPage proves the legacy SettingsPage route
// exposes exactly the same validated page as the v2 categorized provider.
func TestSettingsPage_MatchesCategorizedPage(t *testing.T) {
	p := New()
	legacy := p.SettingsPage()
	categorized := p.CategorizedSettingsPage().SettingsPage

	if legacy.ID != SettingsPageID {
		t.Errorf("SettingsPage ID = %q, want %q", legacy.ID, SettingsPageID)
	}
	if legacy.ID != categorized.ID || legacy.Title != categorized.Title || legacy.Scope != categorized.Scope {
		t.Errorf("legacy SettingsPage diverges from categorized page: %+v vs %+v", legacy, categorized)
	}
	if len(legacy.Fields) != len(categorized.Fields) || len(legacy.Fields) == 0 {
		t.Fatalf("expected matching non-empty fields, got legacy=%d categorized=%d", len(legacy.Fields), len(categorized.Fields))
	}
	if err := settingsframework.ValidateSchema(legacy); err != nil {
		t.Fatalf("legacy SettingsPage failed schema validation: %v", err)
	}
}

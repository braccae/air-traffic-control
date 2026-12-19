package apt_test

import (
	"testing"

	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/plugins/package/apt"
)

func TestAptPlugin_SettingsPage(t *testing.T) {
	p := apt.New()

	legacy := p.SettingsPage()
	cat := p.CategorizedSettingsPage()

	if legacy.ID != apt.SettingsPageID {
		t.Errorf("SettingsPage().ID = %q, want %q", legacy.ID, apt.SettingsPageID)
	}
	if legacy.ID != cat.ID || legacy.Title != cat.Title {
		t.Errorf("legacy settings page %+v does not match categorized page %+v", legacy, cat.SettingsPage)
	}
	if cat.Scope != newapi.SettingsScopeDatacenter {
		t.Errorf("CategorizedSettingsPage().Scope = %q, want %q", cat.Scope, newapi.SettingsScopeDatacenter)
	}
	if legacy.Scope != cat.SettingsPage.Scope {
		t.Errorf("SettingsPage().Scope = %q, want embedded scope %q", legacy.Scope, cat.SettingsPage.Scope)
	}
	if len(legacy.Fields) != len(cat.Fields) || len(legacy.Fields) == 0 {
		t.Errorf("expected the same non-empty field set, legacy=%d categorized=%d", len(legacy.Fields), len(cat.Fields))
	}
}

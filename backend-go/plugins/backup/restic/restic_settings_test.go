package restic_test

import (
	"reflect"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/plugins/backup/restic"
)

func TestSettingsPage_ProjectsCategorizedPage(t *testing.T) {
	p := resticPlugin(t)
	page := p.SettingsPage()

	if page.ID != restic.SettingsPageID {
		t.Errorf("ID = %q, want %q", page.ID, restic.SettingsPageID)
	}
	if page.Title != "Restic Backup Defaults" {
		t.Errorf("Title = %q, want Restic Backup Defaults", page.Title)
	}
	if len(page.Fields) != 5 {
		t.Fatalf("len(Fields) = %d, want 5", len(page.Fields))
	}

	secret, ok := fieldByName(page.Fields, restic.FieldPasswordVaultVar)
	if !ok {
		t.Fatalf("missing %s field", restic.FieldPasswordVaultVar)
	}
	if !secret.Secret || secret.Type != plugin.SettingsFieldSecret {
		t.Errorf("password field = %+v, want a secret field", secret)
	}

	categorized := p.CategorizedSettingsPage()
	if categorized.Scope != newapi.SettingsScopeDatacenter {
		t.Errorf("Scope = %q, want datacenter", categorized.Scope)
	}
	if categorized.Category != string(plugin.KindBackup) {
		t.Errorf("Category = %q, want %q", categorized.Category, plugin.KindBackup)
	}
	if !reflect.DeepEqual(categorized.SettingsPage, page) {
		t.Errorf("SettingsPage() = %+v, want the categorized page projection %+v", page, categorized.SettingsPage)
	}
}

func fieldByName(fields []plugin.SettingsField, name string) (plugin.SettingsField, bool) {
	for _, f := range fields {
		if f.Name == name {
			return f, true
		}
	}
	return plugin.SettingsField{}, false
}

package apk_test

import (
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
	"air-traffic-control/backend/plugins/package/apk"
)

func TestApkPlugin_SettingsPage(t *testing.T) {
	p := apk.New()
	page := p.SettingsPage()

	if apk.SettingsPageID != "package/apk" {
		t.Errorf("unexpected SettingsPageID constant: %q", apk.SettingsPageID)
	}
	if page.ID != apk.SettingsPageID {
		t.Errorf("unexpected settings page ID: %q", page.ID)
	}
	if page.Title == "" || page.Description == "" || page.Icon == "" {
		t.Errorf("expected populated settings page metadata, got %+v", page)
	}

	wantFields := []string{
		apk.FieldUpdateCacheDefault,
		apk.FieldNoCache,
		apk.FieldAvailableUpgrade,
		apk.FieldDefaultRepositories,
		apk.FieldWorldFilePath,
		apk.FieldProxyURL,
		apk.FieldProxyPasswordSecret,
	}
	if len(page.Fields) != len(wantFields) {
		t.Fatalf("expected %d settings fields, got %d: %+v", len(wantFields), len(page.Fields), page.Fields)
	}
	byName := make(map[string]plugin.SettingsField, len(page.Fields))
	for _, f := range page.Fields {
		byName[f.Name] = f
	}
	for _, name := range wantFields {
		if _, ok := byName[name]; !ok {
			t.Errorf("missing settings field %q", name)
		}
	}

	if f := byName[apk.FieldUpdateCacheDefault]; f.Type != plugin.SettingsFieldBool || f.Default != true {
		t.Errorf("unexpected update-cache field: %+v", f)
	}
	if f := byName[apk.FieldNoCache]; f.Type != plugin.SettingsFieldBool || f.Default != false {
		t.Errorf("unexpected no-cache field: %+v", f)
	}
	if f := byName[apk.FieldWorldFilePath]; f.Default != "/etc/apk/world" {
		t.Errorf("unexpected world file default: %#v", f.Default)
	}
	if f := byName[apk.FieldProxyPasswordSecret]; !plugin.IsSecretField(f) {
		t.Errorf("expected proxy password field to be secret, got %+v", f)
	}

	if err := settingsframework.ValidateSchema(page); err != nil {
		t.Fatalf("ValidateSchema failed: %v", err)
	}

	catPage := p.CategorizedSettingsPage()
	if catPage.SettingsPage.ID != page.ID || len(catPage.SettingsPage.Fields) != len(page.Fields) {
		t.Errorf("SettingsPage() does not match CategorizedSettingsPage(): %+v vs %+v", page, catPage.SettingsPage)
	}
	if catPage.Scope != plugin.SettingsScopeDatacenter {
		t.Errorf("expected datacenter scope, got %q", catPage.Scope)
	}
	if catPage.Category != string(plugin.KindPackage) {
		t.Errorf("expected category %q, got %q", plugin.KindPackage, catPage.Category)
	}
}

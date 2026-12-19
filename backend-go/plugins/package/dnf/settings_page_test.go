package dnf_test

import (
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/plugins/package/dnf"
)

func TestDnfPlugin_SettingsPage(t *testing.T) {
	p := dnf.New()

	legacy := p.SettingsPage()
	cat := p.CategorizedSettingsPage()

	if legacy.ID != dnf.SettingsPageID {
		t.Errorf("SettingsPage().ID = %q, want %q", legacy.ID, dnf.SettingsPageID)
	}
	if legacy.Title == "" || legacy.Description == "" || legacy.Icon == "" {
		t.Errorf("expected populated title, description and icon, got %+v", legacy)
	}
	if legacy.ID != cat.ID || legacy.Title != cat.Title || len(legacy.Fields) != len(cat.Fields) {
		t.Errorf("legacy page %+v does not mirror categorized page %+v", legacy, cat)
	}
	if cat.Scope != newapi.SettingsScopeDatacenter || cat.Category != string(plugin.KindPackage) {
		t.Errorf("categorized page scope/category = %q/%q, want datacenter/package", cat.Scope, cat.Category)
	}
	if cat.Order != p.Meta().Order {
		t.Errorf("categorized page order = %d, want %d", cat.Order, p.Meta().Order)
	}

	fields := make(map[string]plugin.SettingsField, len(legacy.Fields))
	for _, f := range legacy.Fields {
		fields[f.Name] = f
	}
	wantTypes := map[string]plugin.SettingsFieldType{
		dnf.FieldSecurityOnly:        plugin.SettingsFieldBool,
		dnf.FieldUpdateCacheDefault:  plugin.SettingsFieldBool,
		dnf.FieldAutoAutoremove:      plugin.SettingsFieldBool,
		dnf.FieldEnableWeakDeps:      plugin.SettingsFieldBool,
		dnf.FieldGPGCheck:            plugin.SettingsFieldBool,
		dnf.FieldExcludePackages:     plugin.SettingsFieldString,
		dnf.FieldProxyURL:            plugin.SettingsFieldString,
		dnf.FieldProxyPasswordSecret: plugin.SettingsFieldSecret,
	}
	if len(fields) != len(wantTypes) {
		t.Errorf("expected %d settings fields, got %d: %+v", len(wantTypes), len(fields), legacy.Fields)
	}
	for name, wantType := range wantTypes {
		field, ok := fields[name]
		if !ok {
			t.Errorf("settings page is missing field %q", name)
			continue
		}
		if field.Type != wantType {
			t.Errorf("field %q type = %q, want %q", name, field.Type, wantType)
		}
		if field.Label == "" || field.Description == "" {
			t.Errorf("field %q is missing a label or description: %+v", name, field)
		}
	}

	if fields[dnf.FieldUpdateCacheDefault].Default != true {
		t.Errorf("updateCacheDefault default = %v, want true", fields[dnf.FieldUpdateCacheDefault].Default)
	}
	if fields[dnf.FieldSecurityOnly].Default != false {
		t.Errorf("securityOnly default = %v, want false", fields[dnf.FieldSecurityOnly].Default)
	}
	if !plugin.IsSecretField(fields[dnf.FieldProxyPasswordSecret]) {
		t.Error("expected proxy password field to be a secret")
	}
	if fields[dnf.FieldExcludePackages].Placeholder == "" || fields[dnf.FieldProxyURL].Placeholder == "" {
		t.Errorf("expected placeholders on string fields: %+v", fields)
	}
}

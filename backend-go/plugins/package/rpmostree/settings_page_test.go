package rpmostree_test

import (
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/plugins/package/rpmostree"
)

func TestSettingsPage_MatchesCategorizedPage(t *testing.T) {
	p := rpmostree.New()

	legacy := p.SettingsPage()
	cat := p.CategorizedSettingsPage()

	if legacy.ID != rpmostree.SettingsPageID {
		t.Errorf("SettingsPage().ID = %q, want %q", legacy.ID, rpmostree.SettingsPageID)
	}
	if legacy.ID != cat.ID || legacy.Title != cat.Title || len(legacy.Fields) != len(cat.Fields) {
		t.Errorf("legacy page %+v does not mirror categorized page %+v", legacy, cat)
	}
	if cat.Scope != newapi.SettingsScopeDatacenter || cat.Category != string(plugin.KindPackage) {
		t.Errorf("categorized page scope/category = %q/%q, want datacenter/package", cat.Scope, cat.Category)
	}

	fields := make(map[string]plugin.SettingsField, len(legacy.Fields))
	for _, f := range legacy.Fields {
		fields[f.Name] = f
	}
	for _, name := range []string{
		rpmostree.FieldUpdatePolicy,
		rpmostree.FieldIdempotentInstall,
		rpmostree.FieldAllowLiveApply,
		rpmostree.FieldRebootAfterUpgrade,
		rpmostree.FieldDefaultRefspec,
		rpmostree.FieldRegistryAuthVault,
	} {
		if _, ok := fields[name]; !ok {
			t.Errorf("settings page is missing field %q", name)
		}
	}

	policy := fields[rpmostree.FieldUpdatePolicy]
	if policy.Type != plugin.SettingsFieldSelect || policy.Default != rpmostree.DefaultUpdatePolicy || len(policy.Options) != 3 {
		t.Errorf("unexpected update policy field: %+v", policy)
	}
	if !plugin.IsSecretField(fields[rpmostree.FieldRegistryAuthVault]) {
		t.Error("expected registry auth field to be a secret")
	}
}

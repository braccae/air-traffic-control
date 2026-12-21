package zfs_test

import (
	"slices"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/storage/zfs"
)

func TestZFSPlugin_RequirementsDeclarations(t *testing.T) {
	p := newZFSPlugin(t)

	req := p.Requirements()
	wantPackages := map[string]string{
		"dnf": "zfs",
		"apt": "zfsutils-linux",
		"apk": "zfs",
	}
	if len(req.HostPackages) != len(wantPackages) {
		t.Errorf("host packages = %v, want %d entries", req.HostPackages, len(wantPackages))
	}
	for manager, pkg := range wantPackages {
		if got := req.HostPackages[manager]; !slices.Equal(got, []string{pkg}) {
			t.Errorf("HostPackages[%q] = %v, want [%q]", manager, got, pkg)
		}
	}
	if !slices.Equal(req.ControllerCollections, []string{"community.general"}) {
		t.Errorf("controller collections = %v", req.ControllerCollections)
	}
}

func TestZFSPlugin_SettingsPageLegacyAccessor(t *testing.T) {
	p := newZFSPlugin(t)

	page := p.SettingsPage()
	if page.ID != zfs.SettingsPageID {
		t.Errorf("page ID = %q, want %q", page.ID, zfs.SettingsPageID)
	}
	names := make([]string, 0, len(page.Fields))
	for _, f := range page.Fields {
		names = append(names, f.Name)
	}
	for _, want := range []string{"defaultPool", "scrubIntervalDays", "autoSnapshot", "encryptionPassphraseVaultVar"} {
		if !slices.Contains(names, want) {
			t.Errorf("settings page missing field %q (fields: %v)", want, names)
		}
	}
}

func TestZFSPlugin_RetentionSettingsFields(t *testing.T) {
	p := newZFSPlugin(t)

	defaults := zfs.DefaultRetentionPolicy()
	want := map[string]int{
		zfs.FieldSnapshotKeepLast:    defaults.KeepLast,
		zfs.FieldSnapshotKeepDaily:   defaults.KeepDaily,
		zfs.FieldSnapshotKeepWeekly:  defaults.KeepWeekly,
		zfs.FieldSnapshotKeepMonthly: defaults.KeepMonthly,
	}
	for _, field := range p.CategorizedSettingsPage().SettingsPage.Fields {
		def, ok := want[field.Name]
		if !ok {
			continue
		}
		delete(want, field.Name)
		if field.Type != plugin.SettingsFieldInt {
			t.Errorf("%s type = %v, want int", field.Name, field.Type)
		}
		if field.Default != def {
			t.Errorf("%s default = %v, want %d", field.Name, field.Default, def)
		}
		if field.Min == nil || *field.Min != 0 || field.Max == nil || *field.Max != 1000 {
			t.Errorf("%s bounds = %v..%v, want 0..1000", field.Name, field.Min, field.Max)
		}
		if field.Description == "" {
			t.Errorf("%s has no description", field.Name)
		}
	}
	if len(want) != 0 {
		t.Errorf("settings page missing retention fields: %v", want)
	}
}

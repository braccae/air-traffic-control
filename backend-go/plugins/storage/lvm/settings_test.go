package lvm

import (
	"reflect"
	"testing"
)

func TestRequirementsDeclareLVM2AndCollection(t *testing.T) {
	req := New().Requirements()

	for _, pkgMgr := range []string{"dnf", "apt", "apk"} {
		pkgs := req.HostPackages[pkgMgr]
		found := false
		for _, p := range pkgs {
			if p == "lvm2" {
				found = true
			}
		}
		if !found {
			t.Errorf("expected %s to require lvm2, got %v", pkgMgr, pkgs)
		}
	}

	if len(req.ControllerCollections) != 1 || req.ControllerCollections[0] != "community.general" {
		t.Errorf("expected community.general controller collection, got %v", req.ControllerCollections)
	}
}

// SettingsPage is the legacy view of the categorized page and must expose the
// exact same schema.
func TestSettingsPageMatchesCategorizedPage(t *testing.T) {
	p := New()
	legacy := p.SettingsPage()
	categorized := p.CategorizedSettingsPage()

	if !reflect.DeepEqual(legacy, categorized.SettingsPage) {
		t.Errorf("SettingsPage() = %+v, want %+v", legacy, categorized.SettingsPage)
	}
	if legacy.ID != "storage/lvm" {
		t.Errorf("expected storage/lvm settings page ID, got %q", legacy.ID)
	}
	if len(legacy.Fields) != 4 {
		t.Errorf("expected 4 settings fields, got %d (%+v)", len(legacy.Fields), legacy.Fields)
	}
}

// Without a process-wide settings store the datacenter defaults are used.
func TestDefaultVolumeGroupFallsBackToConstant(t *testing.T) {
	if got := DefaultVolumeGroup(); got != DefaultVolumeGroupName {
		t.Errorf("DefaultVolumeGroup() = %q, want %q", got, DefaultVolumeGroupName)
	}
	if !resizeFsOnExtendDefault() {
		t.Errorf("expected resizeFsOnExtendDefault() to default to true")
	}
}

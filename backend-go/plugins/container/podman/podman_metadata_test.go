package podman

import (
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestRequirementsDeclarePodmanHostPackagesAndCollection(t *testing.T) {
	req := New().Requirements()

	for _, manager := range []string{"dnf", "apt", "apk"} {
		pkgs, ok := req.HostPackages[manager]
		if !ok {
			t.Errorf("expected host package requirements for %q", manager)
			continue
		}
		found := false
		for _, pkg := range pkgs {
			if pkg == "podman" {
				found = true
			}
		}
		if !found {
			t.Errorf("expected %q host packages to include podman, got %v", manager, pkgs)
		}
	}

	if len(req.ControllerCollections) == 0 || req.ControllerCollections[0] != "containers.podman" {
		t.Errorf("expected containers.podman controller collection, got %v", req.ControllerCollections)
	}
}

func TestSettingsPageMatchesCategorizedPage(t *testing.T) {
	p := New()

	page := p.SettingsPage()
	if page.ID != SettingsPageID {
		t.Errorf("expected settings page ID %q, got %q", SettingsPageID, page.ID)
	}
	if page.Title == "" {
		t.Error("expected a non-empty settings page title")
	}

	cat := p.CategorizedSettingsPage()
	if cat.SettingsPage.ID != page.ID || cat.SettingsPage.Title != page.Title {
		t.Errorf("SettingsPage() does not match CategorizedSettingsPage(): %+v vs %+v", page, cat.SettingsPage)
	}
	if cat.Category != string(plugin.KindContainer) {
		t.Errorf("expected category %q, got %q", plugin.KindContainer, cat.Category)
	}
}

func TestMetaAndCompatibility(t *testing.T) {
	p := New()
	meta := p.Meta()
	if meta.ID != SettingsPageID || meta.Kind != plugin.KindContainer || meta.Name != "podman" {
		t.Errorf("unexpected plugin metadata: %+v", meta)
	}

	cases := []struct {
		osFamily string
		want     bool
	}{
		{"linux", true},
		{"freebsd", true},
		{"windows", false},
		{"router_switch", false},
	}
	for _, tc := range cases {
		if got := p.Compatible(plugin.HostFacts{OSFamily: tc.osFamily}); got != tc.want {
			t.Errorf("Compatible(%q) = %v, want %v", tc.osFamily, got, tc.want)
		}
	}
}

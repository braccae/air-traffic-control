package glances_test

import (
	"slices"
	"testing"

	"air-traffic-control/backend/plugins/telemetry/glances"
)

func TestRequirements_DeclaresGlancesPackagesAndCollections(t *testing.T) {
	req := glances.New().Requirements()

	wantPSUtil := map[string]string{
		"dnf": "python3-psutil",
		"apt": "python3-psutil",
		"apk": "py3-psutil",
	}
	for manager, psutil := range wantPSUtil {
		pkgs, ok := req.HostPackages[manager]
		if !ok {
			t.Fatalf("HostPackages missing %q, got %v", manager, req.HostPackages)
		}
		if !slices.Contains(pkgs, "glances") {
			t.Errorf("HostPackages[%q] = %v, want glances", manager, pkgs)
		}
		if !slices.Contains(pkgs, psutil) {
			t.Errorf("HostPackages[%q] = %v, want %s", manager, pkgs, psutil)
		}
	}

	if !slices.Contains(req.ControllerCollections, "ansible.builtin") {
		t.Errorf("ControllerCollections = %v, want ansible.builtin", req.ControllerCollections)
	}
}

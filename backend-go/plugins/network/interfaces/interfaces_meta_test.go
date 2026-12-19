package interfaces_test

import (
	"slices"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/network/interfaces"
)

func TestInterfacesPlugin_MetaRequirementsAndCompatibility(t *testing.T) {
	p := interfaces.New()

	meta := p.Meta()
	if meta.ID != "network/interfaces" || meta.Name != "interfaces" || meta.Kind != plugin.KindNetwork {
		t.Errorf("unexpected meta: %+v", meta)
	}
	if meta.Label != "Network Interfaces" || meta.Icon != "settings_ethernet" || meta.Order != 10 {
		t.Errorf("unexpected meta presentation fields: %+v", meta)
	}

	req := p.Requirements()
	if len(req.HostPackages) != 3 {
		t.Errorf("HostPackages = %+v, want entries for dnf, apt and apk", req.HostPackages)
	}
	for manager, pkg := range map[string]string{"dnf": "iproute", "apt": "iproute2", "apk": "iproute2"} {
		if !slices.Contains(req.HostPackages[manager], pkg) {
			t.Errorf("HostPackages[%q] = %v, want it to contain %q", manager, req.HostPackages[manager], pkg)
		}
	}
	if !slices.Contains(req.ControllerCollections, "ansible.builtin") {
		t.Errorf("ControllerCollections = %v, want ansible.builtin", req.ControllerCollections)
	}

	if !p.Compatible(plugin.HostFacts{OSFamily: "linux"}) {
		t.Error("expected linux hosts to be compatible")
	}
	if p.Compatible(plugin.HostFacts{OSFamily: "windows"}) {
		t.Error("expected windows hosts to be incompatible")
	}
	if p.Compatible(plugin.HostFacts{OSFamily: "router_switch"}) {
		t.Error("expected router_switch hosts to be incompatible")
	}
}

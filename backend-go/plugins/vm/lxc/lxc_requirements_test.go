package lxc_test

import (
	"slices"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestLXCPlugin_Requirements(t *testing.T) {
	p, ok := plugin.Get("vm/lxc")
	if !ok {
		t.Fatalf("vm/lxc not registered")
	}

	req := p.Requirements()

	wantPackages := map[string][]string{
		"dnf": {"libvirt-client", "libvirt-daemon-lxc", "lxc"},
		"apt": {"libvirt-clients", "libvirt-daemon-system", "lxc"},
		"apk": {"libvirt-client", "lxc"},
	}
	if len(req.HostPackages) != len(wantPackages) {
		t.Fatalf("HostPackages = %+v, want %+v", req.HostPackages, wantPackages)
	}
	for manager, want := range wantPackages {
		if got := req.HostPackages[manager]; !slices.Equal(got, want) {
			t.Errorf("HostPackages[%q] = %v, want %v", manager, got, want)
		}
	}

	if !slices.Equal(req.ControllerCollections, []string{"community.general"}) {
		t.Errorf("ControllerCollections = %v, want [community.general]", req.ControllerCollections)
	}
}

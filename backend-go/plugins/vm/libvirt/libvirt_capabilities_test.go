package libvirt_test

import (
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestLibvirtPlugin_Requirements(t *testing.T) {
	p, ok := plugin.Get("vm/libvirt")
	if !ok {
		t.Fatalf("vm/libvirt not registered")
	}

	req := p.Requirements()
	for _, mgr := range []string{"dnf", "apt", "apk"} {
		if len(req.HostPackages[mgr]) == 0 {
			t.Errorf("expected host packages for %s, got %v", mgr, req.HostPackages)
		}
	}

	found := false
	for _, collection := range req.ControllerCollections {
		if collection == "community.general" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected community.general controller collection, got %v", req.ControllerCollections)
	}
}

package docker_test

import (
	"slices"
	"testing"
)

func TestDockerRequirements(t *testing.T) {
	req := dockerPlugin(t).Requirements()

	for _, mgr := range []string{"dnf", "apt", "apk"} {
		pkgs, ok := req.HostPackages[mgr]
		if !ok || len(pkgs) == 0 {
			t.Errorf("expected host packages for %s, got %#v", mgr, req.HostPackages)
		}
	}
	if !slices.Contains(req.HostPackages["dnf"], "docker-ce") {
		t.Errorf("expected docker-ce for dnf, got %#v", req.HostPackages["dnf"])
	}
	if !slices.Contains(req.ControllerCollections, "community.docker") {
		t.Errorf("expected community.docker controller collection, got %#v", req.ControllerCollections)
	}
}

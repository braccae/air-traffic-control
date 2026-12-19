package rclone_test

import "testing"

func TestRcloneRequirements(t *testing.T) {
	req := registeredRclone(t).Requirements()
	for _, mgr := range []string{"dnf", "apt", "apk"} {
		pkgs := req.HostPackages[mgr]
		if len(pkgs) < 2 || !contains(pkgs, "rclone") {
			t.Errorf("expected rclone and a fuse package for %s, got %v", mgr, pkgs)
		}
	}
	for _, coll := range []string{"ansible.builtin", "ansible.posix", "community.general"} {
		if !contains(req.ControllerCollections, coll) {
			t.Errorf("expected controller collection %s in %v", coll, req.ControllerCollections)
		}
	}
}

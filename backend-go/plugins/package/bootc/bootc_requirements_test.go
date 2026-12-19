package bootc

import (
	"slices"
	"testing"
)

// TestRequirements_DeclaresBootcAndCollections pins the declarative
// dependencies bootc mutations rely on: the bootc host package and the
// ansible.builtin collection used by every compiled task.
func TestRequirements_DeclaresBootcAndCollections(t *testing.T) {
	req := New().Requirements()

	if got := req.HostPackages["dnf"]; !slices.Contains(got, "bootc") {
		t.Errorf("HostPackages[dnf] = %v, want it to contain bootc", got)
	}
	if !slices.Contains(req.ControllerCollections, "ansible.builtin") {
		t.Errorf("ControllerCollections = %v, want it to contain ansible.builtin", req.ControllerCollections)
	}
}

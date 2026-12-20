package btrfs

import (
	"strings"
	"testing"
)

// TestBtrfsElevatedPrivilegeChain pins the AGENTS.md §3 order and the honest
// stderr on the final unprivileged attempt: a permission error must stay
// visible instead of being discarded like "no filesystems".
func TestBtrfsElevatedPrivilegeChain(t *testing.T) {
	cmd := btrfsElevated("filesystem show")
	wantOrder := []string{
		"run0 --background=no btrfs filesystem show",
		"sudo -n btrfs filesystem show",
		"doas -n btrfs filesystem show",
		"btrfs filesystem show 2>&1",
	}
	last := -1
	for _, want := range wantOrder {
		idx := strings.Index(cmd, want)
		if idx < 0 {
			t.Fatalf("command missing %q: %s", want, cmd)
		}
		if idx < last {
			t.Fatalf("command out of order at %q: %s", want, cmd)
		}
		last = idx
	}
}

// TestReadCommandElevatesBothSections proves the batched read elevates the
// filesystem scan and the subvolume listing, which are the two privileged
// btrfs ioctls.
func TestReadCommandElevatesBothSections(t *testing.T) {
	cmd := readCommand()
	if got := strings.Count(cmd, "sudo -n btrfs"); got != 2 {
		t.Errorf("elevated invocations = %d, want 2 (filesystem show + subvolume list): %s", got, cmd)
	}
	if !strings.Contains(cmd, "'===SUBVOLUMES==='") {
		t.Errorf("read command lost the subvolume separator: %s", cmd)
	}
}

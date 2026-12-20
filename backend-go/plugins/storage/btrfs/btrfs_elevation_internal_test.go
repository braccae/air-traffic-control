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

// TestSubvolumeListCommandElevates proves the subvolume listing goes through
// the same privilege chain and quotes the mountpoint it was given.
func TestSubvolumeListCommandElevates(t *testing.T) {
	cmd := subvolumeListCommand("/mnt/atc-btrfs")
	if got := strings.Count(cmd, "btrfs subvolume list '/mnt/atc-btrfs'"); got != 4 {
		t.Errorf("elevated invocations = %d, want 4 in the privilege chain: %s", got, cmd)
	}
}

// TestParseBtrfsMounts covers findmnt lines, /proc/mounts octal escapes,
// blank lines and duplicates.
func TestParseBtrfsMounts(t *testing.T) {
	got := parseBtrfsMounts("/\n  /mnt/atc-btrfs  \n/mnt/atc-btrfs\n/mnt/with\\040space\n\n")
	want := []string{"/", "/mnt/atc-btrfs", "/mnt/with space"}
	if len(got) != len(want) {
		t.Fatalf("parseBtrfsMounts() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("mount %d = %q, want %q", i, got[i], want[i])
		}
	}
}

// TestShellQuoteEscapesSingleQuotes pins the quoting of odd mountpoints.
func TestShellQuoteEscapesSingleQuotes(t *testing.T) {
	got := shellQuote("/mnt/atc's disk")
	want := `'/mnt/atc'\''s disk'`
	if got != want {
		t.Errorf("shellQuote() = %q, want %q", got, want)
	}
}

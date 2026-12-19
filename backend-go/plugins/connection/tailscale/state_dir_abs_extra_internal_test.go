package tailscale

import (
	"os"
	"testing"
)

// TestAbsoluteStateDirKeepsRelativePathWhenCwdIsGone covers the resolution
// failure: filepath.Abs cannot succeed when the process working directory has
// been removed, and the configured value must be returned unchanged.
func TestAbsoluteStateDirKeepsRelativePathWhenCwdIsGone(t *testing.T) {
	orig, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	doomed, err := os.MkdirTemp("", "atc-removed-cwd-")
	if err != nil {
		t.Fatalf("mkdir temp: %v", err)
	}
	if err := os.Chdir(doomed); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(orig)
		_ = os.RemoveAll(doomed)
	})
	if err := os.RemoveAll(doomed); err != nil {
		t.Fatalf("remove cwd: %v", err)
	}

	if got := absoluteStateDir("relative-state"); got != "relative-state" {
		t.Fatalf("absoluteStateDir = %q, want the unchanged relative path", got)
	}

	if err := os.Chdir(orig); err != nil {
		t.Fatalf("restore cwd: %v", err)
	}
}

package tailscale

import (
	"os"
	"path/filepath"
	"testing"
)

// TestCopyDirReportsDanglingSymlink covers the per-entry stat failure: a
// dangling symlink is listed by ReadDir but cannot be stat'ed, so the copy
// stops with the real error instead of silently dropping files.
func TestCopyDirReportsDanglingSymlink(t *testing.T) {
	src := t.TempDir()
	if err := os.Symlink(filepath.Join(src, "missing-target"), filepath.Join(src, "dangling")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	if err := copyDir(src, filepath.Join(t.TempDir(), "dst")); err == nil {
		t.Fatal("copyDir succeeded although an entry could not be stat'ed")
	}
}

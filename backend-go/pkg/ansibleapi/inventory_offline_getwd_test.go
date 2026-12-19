package ansibleapi

import (
	"os"
	"strings"
	"testing"
)

// TestRemoveGalaxyCollectionWithoutWorkingDirectory covers the filepath.Abs
// failure inside the removal loop: with a deleted working directory every
// relative candidate base is skipped rather than crashing.
func TestRemoveGalaxyCollectionWithoutWorkingDirectory(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	gone := t.TempDir()
	t.Chdir(gone)
	if err := os.RemoveAll(gone); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}

	_, err := RemoveGalaxyCollection("relative-root", "coverage_probe.missing_collection")
	if err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("RemoveGalaxyCollection() error = %v, want not installed", err)
	}
}

package ansibleapi

import (
	"os"
	"testing"
)

// TestResolveSafePlaybookPathWithoutWorkingDirectory covers the filepath.Abs
// failure branch: a deleted working directory makes relative paths unresolvable.
func TestResolveSafePlaybookPathWithoutWorkingDirectory(t *testing.T) {
	gone := t.TempDir()
	t.Chdir(gone)
	if err := os.RemoveAll(gone); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}

	if _, err := resolveSafePlaybookPath("relative-playbooks", "site.yml"); err == nil {
		t.Fatal("resolveSafePlaybookPath() error = nil, want the filepath.Abs failure")
	}
}

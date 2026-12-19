package ansibleapi

import (
	"os"
	"path/filepath"
	"testing"
)

// TestListPlaybooksMetaSkipsEntriesWhoseInfoFails covers the e.Info() error
// branch: a directory that can be read but not searched still yields entries
// from ReadDir, while lstat of each child fails with EACCES.
func TestListPlaybooksMetaSkipsEntriesWhoseInfoFails(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "site.yml"), []byte("- hosts: all\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// Read-only, non-searchable directory: readdir works, per-entry stat does not.
	if err := os.Chmod(dir, 0o400); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Errorf("restore directory mode: %v", err)
		}
	})

	metas, err := ListPlaybooksMeta(dir)
	if err != nil {
		t.Fatalf("ListPlaybooksMeta() error = %v, want the unreadable entry to be skipped", err)
	}
	// root bypasses directory permissions, so the entry is only skipped for an
	// unprivileged process. The gate runs unprivileged.
	if os.Geteuid() != 0 && len(metas) != 0 {
		t.Fatalf("ListPlaybooksMeta() = %v, want no entries when Info fails", metas)
	}
}

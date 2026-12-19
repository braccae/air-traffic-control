package hostcache

import (
	"os"
	"path/filepath"
	"testing"
)

// TestBackupVacuumErrorIsReturned covers the VACUUM INTO failure of Backup: the
// snapshot target can be removed (or does not exist) but cannot be created, so
// the snapshot itself fails and Backup must report it.
func TestBackupVacuumErrorIsReturned(t *testing.T) {
	mem, err := Open(":memory:")
	requireNoError(t, err, "Open :memory:")
	t.Cleanup(func() { _ = mem.Close() })

	target := filepath.Join(t.TempDir(), "backup.sqlite")
	if os.Geteuid() == 0 {
		// Root bypasses directory permissions, but procfs refuses new files
		// even for root, so the VACUUM INTO error is still reached.
		target = "/proc/self/hostcache-backup-test.sqlite"
	} else {
		dir := t.TempDir()
		requireNoError(t, os.Chmod(dir, 0o500), "chmod read-only dir")
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		target = filepath.Join(dir, "backup.sqlite")
	}

	mem.backupPath = target
	if err := mem.Backup(); err == nil {
		t.Fatal("Backup succeeded although VACUUM INTO could not create the snapshot")
	}
}

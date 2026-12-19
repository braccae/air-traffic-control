package hostcache

import (
	"path/filepath"
	"testing"
)

// TestClosedStoreRemainingMethods extends the use-after-Close regression to
// the rest of the API surface: every call must report the closed database as
// an error instead of panicking on a nil handle.
func TestClosedStoreRemainingMethods(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	requireNoError(t, err, "Open")
	requireNoError(t, store.SQLDB().Close(), "close pool")

	checks := map[string]error{
		"GetAllTagChunks":       func() error { _, err := store.GetAllTagChunks(); return err }(),
		"DeleteTagChunk":        func() error { _, err := store.DeleteTagChunk("c"); return err }(),
		"ListVaultVariables":    func() error { _, err := store.ListVaultVariables(); return err }(),
		"DeleteVaultVariable":   func() error { _, err := store.DeleteVaultVariable("v"); return err }(),
		"GetAllCustomFolders":   func() error { _, err := store.GetAllCustomFolders(); return err }(),
		"DeleteCustomFolder":    func() error { _, err := store.DeleteCustomFolder("f"); return err }(),
		"GetAllCronSchedules":   func() error { _, err := store.GetAllCronSchedules(); return err }(),
		"GetCronSchedule":       func() error { _, _, err := store.GetCronSchedule("c"); return err }(),
		"DeleteCronSchedule":    func() error { _, err := store.DeleteCronSchedule("c"); return err }(),
		"GetAllRcloneRemotes":   func() error { _, err := store.GetAllRcloneRemotes(); return err }(),
		"GetRcloneRemote":       func() error { _, _, err := store.GetRcloneRemote("r"); return err }(),
		"GetRcloneRemoteByName": func() error { _, _, err := store.GetRcloneRemoteByName("r"); return err }(),
		"DeleteRcloneRemote":    func() error { _, err := store.DeleteRcloneRemote("r"); return err }(),
		"DeleteRcloneMount":     func() error { _, err := store.DeleteRcloneMount("n", "r"); return err }(),
		"DeleteGroupVar":        func() error { _, err := store.DeleteGroupVar("g"); return err }(),
	}
	for name, err := range checks {
		if err == nil {
			t.Errorf("%s returned a nil error on a closed database", name)
		}
	}
}

// TestStorePathReturnsOpenPath covers the path accessor used by callers that
// need to know which database file a Store owns.
func TestStorePathReturnsOpenPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	store, err := Open(path)
	requireNoError(t, err, "Open")
	t.Cleanup(func() { _ = store.Close() })

	if got := store.Path(); got != path {
		t.Fatalf("Path() = %q, want %q", got, path)
	}
}

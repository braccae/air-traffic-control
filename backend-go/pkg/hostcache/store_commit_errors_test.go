package hostcache

import "testing"

// installDeferredFKGuard creates a side table whose foreign key is checked at
// COMMIT time and inserts a row referencing target. The next delete of target
// therefore succeeds statement by statement but fails when the transaction
// commits, which is the only way to reach the commit-error return without
// mocking database/sql.
func installDeferredFKGuard(t *testing.T, store *Store, ddl, insert string) {
	t.Helper()
	mustExecSQL(t, store, ddl, insert)
}

// TestDeleteCommitErrorsAreReturned requires the deleting methods to surface a
// deferred foreign-key violation raised by SQLite at COMMIT instead of
// reporting success.
func TestDeleteCommitErrorsAreReturned(t *testing.T) {
	t.Run("DeleteHost", func(t *testing.T) {
		store := openInvalidationStore(t)
		requireNoError(t, store.UpsertHost(NodeRecord{ID: "h1", Name: "h1"}), "UpsertHost")
		installDeferredFKGuard(t, store,
			`CREATE TABLE host_fk_guard (host_id TEXT REFERENCES hosts(id) DEFERRABLE INITIALLY DEFERRED)`,
			`INSERT INTO host_fk_guard VALUES ('h1')`)
		if _, err := store.DeleteHost("h1"); err == nil {
			t.Fatal("DeleteHost ignored the deferred foreign-key failure at COMMIT")
		}
	})

	t.Run("DeleteCustomFolder", func(t *testing.T) {
		store := openInvalidationStore(t)
		requireNoError(t, store.UpsertCustomFolder(CustomFolder{ID: "f1", Name: "f1"}), "UpsertCustomFolder")
		installDeferredFKGuard(t, store,
			`CREATE TABLE folder_fk_guard (folder_id TEXT REFERENCES inventory_folders(id) DEFERRABLE INITIALLY DEFERRED)`,
			`INSERT INTO folder_fk_guard VALUES ('f1')`)
		if _, err := store.DeleteCustomFolder("f1"); err == nil {
			t.Fatal("DeleteCustomFolder ignored the deferred foreign-key failure at COMMIT")
		}
	})

	t.Run("DeleteRcloneRemote", func(t *testing.T) {
		store := openInvalidationStore(t)
		requireNoError(t, store.UpsertRcloneRemote(RcloneRemote{ID: "r1", Name: "r1"}), "UpsertRcloneRemote")
		installDeferredFKGuard(t, store,
			`CREATE TABLE remote_fk_guard (remote_id TEXT REFERENCES rclone_remotes(id) DEFERRABLE INITIALLY DEFERRED)`,
			`INSERT INTO remote_fk_guard VALUES ('r1')`)
		if _, err := store.DeleteRcloneRemote("r1"); err == nil {
			t.Fatal("DeleteRcloneRemote ignored the deferred foreign-key failure at COMMIT")
		}
	})
}

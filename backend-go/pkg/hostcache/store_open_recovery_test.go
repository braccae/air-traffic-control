package hostcache

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// openRawSQLite opens a bare SQLite handle (no Store, no schema) so a test can
// shape a database file before Open inspects it.
func openRawSQLite(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	requireNoError(t, err, "sql.Open")
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// mustExecDB runs raw statements against a bare handle.
func mustExecDB(t *testing.T, db *sql.DB, stmts ...string) {
	t.Helper()
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}
}

// reopenAfterRawError creates a real store at path, lets statements reshape the
// closed file and returns the error from opening it again.
func reopenAfterRawError(t *testing.T, path string, statements ...string) error {
	t.Helper()
	store, err := Open(path)
	requireNoError(t, err, "first Open")
	requireNoError(t, store.Close(), "close first Open")
	raw := openRawSQLite(t, path)
	mustExecDB(t, raw, statements...)
	requireNoError(t, raw.Close(), "close raw handle")
	_, err = Open(path)
	return err
}

// TestOpenErrorPaths forces the failure points of openStore that a shaped
// database file can produce: a blocked snapshot, a failing schema reset, a
// failing schema-version write, a failing crash recovery, a failing vault
// backfill and a failing schema evolve.
func TestOpenErrorPaths(t *testing.T) {
	requireOpenError := func(t *testing.T, err error, what string) {
		t.Helper()
		if err == nil {
			t.Fatalf("Open succeeded although %s failed", what)
		}
	}

	t.Run("snapshot target blocked", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
		store, err := Open(path)
		requireNoError(t, err, "first Open")
		requireNoError(t, store.Close(), "close first Open")
		raw := openRawSQLite(t, path)
		mustExecDB(t, raw, `UPDATE schema_version SET version = 999`)
		requireNoError(t, raw.Close(), "close raw handle")

		// Non-empty directories at every snapshot name the next seconds could
		// produce make the target impossible to remove or write.
		base := strings.TrimSuffix(path, ".sqlite")
		stale, err := filepath.Glob(base + ".pre-reset-*.sqlite")
		requireNoError(t, err, "glob snapshots")
		for _, old := range stale {
			requireNoError(t, os.RemoveAll(old), "remove stale snapshot")
		}
		now := time.Now().UTC()
		for i := 0; i < 10; i++ {
			target := fmt.Sprintf("%s.pre-reset-%s.sqlite", base, now.Add(time.Duration(i)*time.Second).Format("20060102T150405Z"))
			requireNoError(t, os.MkdirAll(target, 0o755), "mkdir snapshot target")
			requireNoError(t, os.WriteFile(filepath.Join(target, "keep"), []byte("x"), 0o644), "write snapshot child")
		}
		_, err = Open(path)
		requireOpenError(t, err, "the schema snapshot")
	})

	t.Run("reset schema fails", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
		raw := openRawSQLite(t, path)
		mustExecDB(t, raw,
			`CREATE TABLE schema_version (id INTEGER PRIMARY KEY, version INTEGER NOT NULL)`,
			`INSERT INTO schema_version VALUES (1, 999)`,
			`CREATE TABLE "select" (x INTEGER)`)
		requireNoError(t, raw.Close(), "close raw handle")
		_, err := Open(path)
		requireOpenError(t, err, "the schema reset")
	})

	t.Run("set schema version fails", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
		err := reopenAfterRawError(t, path,
			`DROP TABLE schema_version`,
			`CREATE VIEW schema_version AS SELECT 1 AS id, 999 AS version`)
		requireOpenError(t, err, "the schema-version write")
	})

	t.Run("crash recovery fails", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
		store, err := Open(path)
		requireNoError(t, err, "first Open")
		requireNoError(t, store.SaveTask(Task{ID: "t1", Status: "RUNNING"}), "SaveTask")
		requireNoError(t, store.Close(), "close first Open")
		raw := openRawSQLite(t, path)
		mustExecDB(t, raw, blockingTrigger("block_task_recovery", "UPDATE", "tasks"))
		requireNoError(t, raw.Close(), "close raw handle")
		_, err = Open(path)
		requireOpenError(t, err, "crash recovery")
	})

	t.Run("vault backfill fails", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
		err := reopenAfterRawError(t, path,
			`INSERT INTO hosts (id, name, short_name, group_name, ip, port, ssh_user, tailscale_ip, tailscale_host, status, sort_order, vault_secret_id, node_json, updated_at)
			 VALUES ('h', 'h', 'h', 'g', '127.0.0.1', 22, 'core', '', '', 'online', 0, '', '{"vaultSecretId":"ssh_key"}', 0)`,
			blockingTrigger("block_vault_backfill", "UPDATE", "hosts"))
		requireOpenError(t, err, "the vault backfill")
	})

	t.Run("schema evolve fails", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
		err := reopenAfterRawError(t, path,
			`DROP TABLE host_containers_cache`,
			`CREATE VIEW host_containers_cache AS SELECT 1 AS host_id`,
			`UPDATE schema_version SET version = 999`)
		requireOpenError(t, err, "schema evolve")
	})
}

// TestSnapshotBeforeResetEdgeCases drives the snapshot helper directly for the
// file states Open cannot easily produce: missing, unreadable, empty and a
// closed database handle.
func TestSnapshotBeforeResetEdgeCases(t *testing.T) {
	store := openInvalidationStore(t)
	db := store.SQLDB()

	t.Run("missing path is skipped", func(t *testing.T) {
		requireNoError(t, snapshotBeforeReset(db, filepath.Join(t.TempDir(), "missing.sqlite")), "snapshotBeforeReset(missing)")
	})

	t.Run("stat error is returned", func(t *testing.T) {
		notDir := filepath.Join(t.TempDir(), "not-a-dir")
		requireNoError(t, os.WriteFile(notDir, []byte("x"), 0o644), "write file")
		if err := snapshotBeforeReset(db, filepath.Join(notDir, "cache.sqlite")); err == nil {
			t.Fatal("snapshotBeforeReset accepted a path below a regular file")
		}
	})

	t.Run("empty file is skipped", func(t *testing.T) {
		empty := filepath.Join(t.TempDir(), "empty.sqlite")
		requireNoError(t, os.WriteFile(empty, nil, 0o644), "write empty file")
		requireNoError(t, snapshotBeforeReset(db, empty), "snapshotBeforeReset(empty)")
	})

	t.Run("vacuum error is returned", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "closed.sqlite")
		other, err := Open(path)
		requireNoError(t, err, "Open")
		requireNoError(t, other.SQLDB().Close(), "close pool")
		if err := snapshotBeforeReset(other.SQLDB(), path); err == nil {
			t.Fatal("snapshotBeforeReset succeeded on a closed database")
		}
	})
}

// TestSchemaMaintenanceHelpers covers the error returns of resetSchema and
// backfillVaultSecretIDs plus the missing schema_version row read.
func TestSchemaMaintenanceHelpers(t *testing.T) {
	t.Run("reset schema query error", func(t *testing.T) {
		store := openInvalidationStore(t)
		requireNoError(t, store.SQLDB().Close(), "close pool")
		if err := resetSchema(store.SQLDB()); err == nil {
			t.Fatal("resetSchema succeeded on a closed database")
		}
	})

	t.Run("backfill exec error", func(t *testing.T) {
		raw := openRawSQLite(t, filepath.Join(t.TempDir(), "raw.sqlite"))
		if err := backfillVaultSecretIDs(raw); err == nil {
			t.Fatal("backfillVaultSecretIDs succeeded without a hosts table")
		}
	})

	t.Run("backfill repairs rows", func(t *testing.T) {
		raw := openRawSQLite(t, filepath.Join(t.TempDir(), "raw.sqlite"))
		mustExecDB(t, raw,
			`CREATE TABLE hosts (id TEXT PRIMARY KEY, vault_secret_id TEXT, node_json TEXT NOT NULL)`,
			`INSERT INTO hosts VALUES ('h', '', '{"vaultSecretId":"ssh_key"}')`)
		requireNoError(t, backfillVaultSecretIDs(raw), "backfillVaultSecretIDs")

		var got string
		requireNoError(t, raw.QueryRow(`SELECT vault_secret_id FROM hosts WHERE id = 'h'`).Scan(&got), "read backfilled column")
		if got != "ssh_key" {
			t.Fatalf("vault_secret_id = %q, want ssh_key", got)
		}
	})

	t.Run("schema version without row", func(t *testing.T) {
		raw := openRawSQLite(t, filepath.Join(t.TempDir(), "raw.sqlite"))
		mustExecDB(t, raw, `CREATE TABLE schema_version (id INTEGER PRIMARY KEY, version INTEGER NOT NULL)`)
		version, err := GetCurrentSchemaVersion(raw)
		requireNoError(t, err, "GetCurrentSchemaVersion")
		if version != 0 {
			t.Fatalf("GetCurrentSchemaVersion = %d, want 0 for an empty table", version)
		}
	})
}

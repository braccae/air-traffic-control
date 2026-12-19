package hostcache

import (
	"encoding/json"
	"testing"
)

// brokenContainersTable replaces host_containers_cache with a table whose
// columns match the queries but whose CHECK constraint rejects every insert,
// so the write error after a successful read is reachable.
const brokenContainersTable = `DROP TABLE host_containers_cache;
CREATE TABLE host_containers_cache (
	host_id TEXT PRIMARY KEY,
	probed_users_json TEXT NOT NULL DEFAULT '[]',
	identities_json TEXT NOT NULL DEFAULT '[]',
	custom_identities_json TEXT NOT NULL DEFAULT '[]',
	root_containers_json TEXT NOT NULL DEFAULT '[]',
	root_pods_json TEXT DEFAULT '[]',
	has_docker INTEGER DEFAULT 0,
	docker_containers_json TEXT DEFAULT '[]',
	updated_at INTEGER NOT NULL,
	CHECK (host_id = 'never')
)`

// blockingTrigger returns a trigger that aborts the given write on table so
// the method's error return is exercised with a real SQLite failure.
func blockingTrigger(name, event, table string) string {
	return `CREATE TRIGGER ` + name + ` BEFORE ` + event + ` ON ` + table +
		` BEGIN SELECT RAISE(ABORT, 'blocked by test trigger'); END;`
}

// TestForcedWriteFailuresAreReturned forces the SQL statements behind each
// mutating method to fail (trigger, dropped table or rejecting constraint)
// and requires the method to surface the error rather than swallowing it.
func TestForcedWriteFailuresAreReturned(t *testing.T) {
	t.Run("SeedHostsIfEmpty upsert", func(t *testing.T) {
		store := openInvalidationStore(t)
		mustExecSQL(t, store, blockingTrigger("block_host_insert", "INSERT", "hosts"))
		if _, err := store.SeedHostsIfEmpty([]NodeRecord{{ID: "n1", Name: "n1"}}); err == nil {
			t.Fatal("SeedHostsIfEmpty ignored the forced upsert failure")
		}
	})

	t.Run("UpsertHosts batch", func(t *testing.T) {
		store := openInvalidationStore(t)
		mustExecSQL(t, store, blockingTrigger("block_host_insert", "INSERT", "hosts"))
		if err := store.UpsertHosts([]NodeRecord{{ID: "n1", Name: "n1"}}); err == nil {
			t.Fatal("UpsertHosts ignored the forced upsert failure")
		}
	})

	t.Run("UpsertHost sort order lookup", func(t *testing.T) {
		store := openInvalidationStore(t)
		mustExecSQL(t, store, `ALTER TABLE hosts RENAME TO hosts_moved`)
		if err := store.UpsertHost(NodeRecord{ID: "n1", Name: "n1"}); err == nil {
			t.Fatal("UpsertHost ignored the missing sort_order source table")
		}
	})

	t.Run("DeleteHost dependent rows", func(t *testing.T) {
		store := openInvalidationStore(t)
		mustExecSQL(t, store, `DROP TABLE host_telemetry_cache`)
		if _, err := store.DeleteHost("n1"); err == nil {
			t.Fatal("DeleteHost ignored the failed dependent-row delete")
		}
	})

	t.Run("DeleteHost host row", func(t *testing.T) {
		store := openInvalidationStore(t)
		mustExecSQL(t, store, `DROP TABLE hosts`)
		if _, err := store.DeleteHost("n1"); err == nil {
			t.Fatal("DeleteHost ignored the failed host delete")
		}
	})

	t.Run("UpsertHostContainers read", func(t *testing.T) {
		store := openInvalidationStore(t)
		mustExecSQL(t, store, `DROP TABLE host_containers_cache`)
		if err := store.UpsertHostContainers("n1", ContainersUpdate{}); err == nil {
			t.Fatal("UpsertHostContainers ignored the failed read")
		}
	})

	t.Run("UpsertHostContainers write", func(t *testing.T) {
		store := openInvalidationStore(t)
		mustExecSQL(t, store, brokenContainersTable)
		if err := store.UpsertHostContainers("n1", ContainersUpdate{}); err == nil {
			t.Fatal("UpsertHostContainers ignored the failed insert")
		}
	})

	t.Run("AddCustomIdentity read", func(t *testing.T) {
		store := openInvalidationStore(t)
		mustExecSQL(t, store, `DROP TABLE host_containers_cache`)
		if err := store.AddCustomIdentity("n1", json.RawMessage(`{"id":"a"}`)); err == nil {
			t.Fatal("AddCustomIdentity ignored the failed read")
		}
	})

	t.Run("AddCustomIdentity invalid identity", func(t *testing.T) {
		store := openInvalidationStore(t)
		if err := store.AddCustomIdentity("n1", json.RawMessage(`{not-json`)); err == nil {
			t.Fatal("AddCustomIdentity accepted an invalid identity blob")
		}
	})

	t.Run("AddCustomIdentity write", func(t *testing.T) {
		store := openInvalidationStore(t)
		mustExecSQL(t, store, brokenContainersTable)
		if err := store.AddCustomIdentity("n1", json.RawMessage(`{"id":"a"}`)); err == nil {
			t.Fatal("AddCustomIdentity ignored the failed insert")
		}
	})

	t.Run("UpdateTask write", func(t *testing.T) {
		store := openInvalidationStore(t)
		requireNoError(t, store.SaveTask(Task{ID: "t1", Status: "RUNNING"}), "SaveTask")
		mustExecSQL(t, store, blockingTrigger("block_task_update", "UPDATE", "tasks"))
		if err := store.UpdateTask("t1", TaskUpdate{}); err == nil {
			t.Fatal("UpdateTask ignored the forced update failure")
		}
	})

	t.Run("SeedGroupVarsIfEmpty insert", func(t *testing.T) {
		store := openInvalidationStore(t)
		mustExecSQL(t, store, blockingTrigger("block_group_var_insert", "INSERT", "group_vars_cache"))
		if _, err := store.SeedGroupVarsIfEmpty(map[string]string{"a.yml": "a: 1"}); err == nil {
			t.Fatal("SeedGroupVarsIfEmpty ignored the forced insert failure")
		}
	})

	t.Run("DeleteRcloneRemote mount row", func(t *testing.T) {
		store := openInvalidationStore(t)
		mustExecSQL(t, store, `DROP TABLE rclone_mounts`)
		if _, err := store.DeleteRcloneRemote("r1"); err == nil {
			t.Fatal("DeleteRcloneRemote ignored the failed mount cleanup")
		}
	})

	t.Run("DeleteRcloneRemote remote row", func(t *testing.T) {
		store := openInvalidationStore(t)
		mustExecSQL(t, store, `DROP TABLE rclone_remotes`)
		if _, err := store.DeleteRcloneRemote("r1"); err == nil {
			t.Fatal("DeleteRcloneRemote ignored the failed remote delete")
		}
	})

	t.Run("DeleteHostSections statement", func(t *testing.T) {
		store := openInvalidationStore(t)
		mustExecSQL(t, store, `DROP TABLE host_section_cache`)
		if err := store.DeleteHostSections("n1", []string{"interfaces"}); err == nil {
			t.Fatal("DeleteHostSections ignored the failed delete")
		}
	})
}

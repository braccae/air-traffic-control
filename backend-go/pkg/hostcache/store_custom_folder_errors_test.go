package hostcache

import "testing"

// TestDeleteCustomFolderErrorPaths covers the failure modes inside the
// folder-delete transaction: a host row that cannot be scanned, a node_json
// that cannot be decoded back into a NodeRecord after the folder field is
// stripped, a failed host rewrite and a failed folder delete.
func TestDeleteCustomFolderErrorPaths(t *testing.T) {
	t.Run("host row scan error", func(t *testing.T) {
		store := openInvalidationStore(t)
		mustExecSQL(t, store,
			`DROP TABLE hosts`,
			`CREATE TABLE hosts (node_json TEXT)`,
			`INSERT INTO hosts VALUES (NULL)`)
		if _, err := store.DeleteCustomFolder("f"); err == nil {
			t.Fatal("DeleteCustomFolder accepted a NULL node_json")
		}
	})

	t.Run("host query error", func(t *testing.T) {
		store := openInvalidationStore(t)
		mustExecSQL(t, store, `ALTER TABLE hosts RENAME TO hosts_moved`)
		if _, err := store.DeleteCustomFolder("f"); err == nil {
			t.Fatal("DeleteCustomFolder ignored the failed host query")
		}
	})

	t.Run("host record decode error", func(t *testing.T) {
		store := openInvalidationStore(t)
		mustExecSQL(t, store,
			`INSERT INTO hosts (id, name, short_name, group_name, ip, port, ssh_user, tailscale_ip, tailscale_host, status, sort_order, vault_secret_id, node_json, updated_at)
			 VALUES ('h', 'h', 'h', 'g', '127.0.0.1', 22, 'core', '', '', 'online', 0, NULL, '{"folder":"f","id":123}', 0)`)
		if _, err := store.DeleteCustomFolder("f"); err == nil {
			t.Fatal("DeleteCustomFolder accepted a node_json with a non-string id")
		}
	})

	t.Run("host rewrite error", func(t *testing.T) {
		store := openInvalidationStore(t)
		mustExecSQL(t, store,
			`INSERT INTO hosts (id, name, short_name, group_name, ip, port, ssh_user, tailscale_ip, tailscale_host, status, sort_order, vault_secret_id, node_json, updated_at)
			 VALUES ('h', 'h', 'h', 'g', '127.0.0.1', 22, 'core', '', '', 'online', 0, NULL, '{"folder":"f","id":"h"}', 0)`,
			blockingTrigger("block_host_rewrite", "UPDATE", "hosts"))
		if _, err := store.DeleteCustomFolder("f"); err == nil {
			t.Fatal("DeleteCustomFolder ignored the failed host rewrite")
		}
	})

	t.Run("folder delete error", func(t *testing.T) {
		store := openInvalidationStore(t)
		mustExecSQL(t, store, `DROP TABLE inventory_folders`)
		if _, err := store.DeleteCustomFolder("f"); err == nil {
			t.Fatal("DeleteCustomFolder ignored the failed folder delete")
		}
	})
}

package hostcache

import "testing"

// TestDeleteCustomFolderRowsErrorIsReturned covers the rows.Err branch of
// DeleteCustomFolder: when iterating the host blobs fails midway, the method
// must close the rows and return the error instead of committing a partial
// folder cleanup.
func TestDeleteCustomFolderRowsErrorIsReturned(t *testing.T) {
	store := openInvalidationStore(t)
	requireNoError(t, store.UpsertCustomFolder(CustomFolder{ID: "f1", Name: "f1"}), "UpsertCustomFolder")

	// Replace the hosts table with a view that yields one good row and then
	// fails: json_extract aborts on malformed JSON, so rows.Next stops with an
	// error after the first row was already scanned.
	mustExecSQL(t, store,
		`DROP TABLE hosts`,
		`CREATE TABLE hosts_source (id TEXT, node_json TEXT)`,
		`INSERT INTO hosts_source VALUES ('a', '{"folder":"f1"}')`,
		`INSERT INTO hosts_source VALUES ('b', '{"folder":"f1"}')`,
		`CREATE VIEW hosts AS
			SELECT id,
			       CASE WHEN id = 'b' THEN json_extract('not-json', '$') ELSE node_json END AS node_json
			  FROM hosts_source`)

	if _, err := store.DeleteCustomFolder("f1"); err == nil {
		t.Fatal("DeleteCustomFolder succeeded although iterating hosts failed")
	}
}

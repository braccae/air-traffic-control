package hostcache

import (
	"path/filepath"
	"testing"
)

// TestOpenFailsWhenSchemaResetConflicts covers resetSchema's schemaDDL error: a
// legacy database whose object names collide with the canonical schema must
// fail loudly at Open instead of leaving a half-reset file behind.
func TestOpenFailsWhenSchemaResetConflicts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	raw := openRawSQLite(t, path)
	mustExecDB(t, raw,
		`CREATE TABLE schema_version (id INTEGER PRIMARY KEY, version INTEGER NOT NULL)`,
		`INSERT INTO schema_version VALUES (1, 999)`,
		// A view survives DROP TABLE, so recreating the hosts table collides.
		`CREATE VIEW hosts AS SELECT 1 AS id`)
	requireNoError(t, raw.Close(), "close raw handle")

	if _, err := Open(path); err == nil {
		t.Fatal("Open succeeded although the schema reset could not recreate the hosts table")
	}
}

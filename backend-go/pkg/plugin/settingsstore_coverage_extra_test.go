package plugin

import (
	"path/filepath"
	"testing"
)

// TestSettingsStoreLoadRowErrors covers the two row-level failure returns of
// Load: a value that cannot scan into the string destination, and an error
// raised while stepping the cursor (surfaced through rows.Err).
func TestSettingsStoreLoadRowErrors(t *testing.T) {
	store, err := NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	// A NULL value cannot scan into the string destination.
	if _, err := store.db.Exec(`DROP TABLE global_settings`); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	if _, err := store.db.Exec(`CREATE TABLE global_settings (page_id TEXT, field TEXT, value TEXT)`); err != nil {
		t.Fatalf("create nullable table: %v", err)
	}
	if _, err := store.db.Exec(`INSERT INTO global_settings VALUES ('p', 'f', NULL)`); err != nil {
		t.Fatalf("insert NULL row: %v", err)
	}
	if _, err := store.Load("p"); err == nil {
		t.Fatal("expected a scan error for a NULL value")
	}

	// The second row raises during step; the first row still scans so the
	// failure is reported by rows.Err rather than by Scan.
	if _, err := store.db.Exec(`DROP TABLE global_settings`); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	for _, stmt := range []string{
		`CREATE TABLE base (page_id TEXT, field TEXT, value TEXT)`,
		`INSERT INTO base VALUES ('p', 'ok', '{"x":1}'), ('p', 'bad', 'not-json')`,
		`CREATE VIEW global_settings AS SELECT page_id, field, json_extract(value, '$.x') AS value FROM base`,
	} {
		if _, err := store.db.Exec(stmt); err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}
	if _, err := store.Load("p"); err == nil {
		t.Fatal("expected an iteration error from rows.Err")
	}
}

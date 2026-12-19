package plugin

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSettingsStoreFallbackPath(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "fallback.sqlite")
	t.Setenv("ATC_DB_PATH", dbPath)

	store, err := NewSettingsStore("")
	if err != nil {
		t.Fatalf("NewSettingsStore(\"\"): %v", err)
	}
	defer store.Close()
	if store.DBPath() != dbPath {
		t.Fatalf("DBPath = %q, want %q", store.DBPath(), dbPath)
	}
}

func TestSettingsStoreMigrationError(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := NewSettingsStore(filepath.Join(blocker, "settings.sqlite")); err == nil {
		t.Fatal("expected a migration error when the parent path is a file")
	}
}

func TestSettingsStoreBareStringAndNullValues(t *testing.T) {
	store, err := NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore: %v", err)
	}
	defer store.Close()

	if _, err := store.db.Exec(`INSERT INTO global_settings (page_id, field, value)
		VALUES ('p', 'bare', 'hello'), ('p', 'nullish', 'null'), ('p', 'number', '5')`); err != nil {
		t.Fatalf("seed rows: %v", err)
	}

	loaded, err := store.Load("p")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded["bare"] != "hello" {
		t.Errorf("bare = %v, want hello", loaded["bare"])
	}
	if loaded["nullish"] != nil {
		t.Errorf("nullish = %v, want nil", loaded["nullish"])
	}
	if loaded["number"] != float64(5) {
		t.Errorf("number = %v, want 5", loaded["number"])
	}

	if v, ok := store.Value("p", "bare"); !ok || v != "hello" {
		t.Errorf("Value(bare) = %q, %v", v, ok)
	}
	if v, ok := store.Value("p", "nullish"); !ok || v != "null" {
		t.Errorf("Value(nullish) = %q, %v", v, ok)
	}
	if v, ok := store.Value("p", "number"); !ok || v != "5" {
		t.Errorf("Value(number) = %q, %v", v, ok)
	}
}

func TestSettingsStoreSaveErrors(t *testing.T) {
	store, err := NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore: %v", err)
	}
	defer store.Close()

	if err := store.Save("p", map[string]any{"fn": func() {}}); err == nil {
		t.Fatal("expected a marshal error for an unsupported value")
	}

	if _, err := store.db.Exec("DROP TABLE global_settings"); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	if err := store.Save("p", map[string]any{"a": 1}); err == nil {
		t.Fatal("expected a persist error after the table was dropped")
	}
}

func TestSettingsStoreClosedDatabase(t *testing.T) {
	store, err := NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if _, err := store.Load("p"); err == nil {
		t.Fatal("expected Load to fail on a closed database")
	}
	if err := store.Save("p", map[string]any{"a": 1}); err == nil {
		t.Fatal("expected Save to fail on a closed database")
	}
	if _, ok := store.Value("p", "a"); ok {
		t.Fatal("expected Value to miss on a closed database")
	}
}

func TestSettingsStoreNilReceiver(t *testing.T) {
	var store *SettingsStore

	if v, err := store.Load("p"); err != nil || len(v) != 0 {
		t.Fatalf("Load on nil = %v, %v; want empty map and nil error", v, err)
	}
	if err := store.Save("p", nil); err == nil {
		t.Fatal("expected Save on nil to fail")
	}
	if _, ok := store.Value("p", "f"); ok {
		t.Fatal("expected Value on nil to miss")
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close on nil = %v, want nil", err)
	}
	if store.DBPath() != "" {
		t.Fatalf("DBPath on nil = %q, want empty", store.DBPath())
	}
}

func TestSettingsStoreGlobal(t *testing.T) {
	old := GlobalSettingsStore()
	t.Cleanup(func() { SetGlobalSettingsStore(old) })

	store, err := NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore: %v", err)
	}
	defer store.Close()

	SetGlobalSettingsStore(store)
	if GlobalSettingsStore() != store {
		t.Fatal("GlobalSettingsStore did not return the installed store")
	}
	SetGlobalSettingsStore(nil)
	if GlobalSettingsStore() != nil {
		t.Fatal("GlobalSettingsStore should return nil after clearing")
	}
}

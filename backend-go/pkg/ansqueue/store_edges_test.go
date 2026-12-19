package ansqueue

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenEdgeCases(t *testing.T) {
	if _, err := Open(""); err == nil || !strings.Contains(err.Error(), "empty database path") {
		t.Fatalf("empty path err = %v", err)
	}

	mem, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open(:memory:): %v", err)
	}
	defer mem.Close()
	if snap := mem.Snapshot(); len(snap.Tasks) != 0 {
		t.Fatalf("in-memory store not empty: %+v", snap)
	}

	// The parent "directory" is a regular file: MkdirAll must fail loudly.
	base := t.TempDir()
	notADir := filepath.Join(base, "not-a-dir")
	if err := os.WriteFile(notADir, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(filepath.Join(notADir, "queue.sqlite")); err == nil || !strings.Contains(err.Error(), "create directory") {
		t.Fatalf("parent-is-file err = %v", err)
	}

	// The database path itself is a directory: the pragma exec fails.
	if _, err := Open(t.TempDir()); err == nil {
		t.Fatal("expected an error opening a directory as the database")
	}
}

func TestNewEdgeCases(t *testing.T) {
	if store := New(nil); store.Err() == nil {
		t.Fatal("New(nil) must record an error")
	}

	db, err := sql.Open("sqlite", "file::memory:?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if store := New(db); store.Err() == nil {
		t.Fatal("New on a closed handle must record an error")
	}
}

// TestStoreMutationsFailLoudly covers the database-error branches: a closed
// handle (or a store New could not initialise) must never look like success.
func TestStoreMutationsFailLoudly(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "queue.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	task := minimalTask()
	task.ID = "task-closed"
	if _, err := store.Enqueue(task); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Enqueue(minimalTask()); err == nil {
		t.Error("Enqueue on a closed handle must fail")
	}
	if _, err := store.Remove("task-closed"); err == nil {
		t.Error("Remove on a closed handle must fail")
	}
	if err := store.Clear(); err == nil {
		t.Error("Clear on a closed handle must fail")
	}
	if _, _, err := store.UpdateStatus("task-closed", StatusFailed, nil); err == nil {
		t.Error("UpdateStatus on a closed handle must fail")
	}

	broken := New(nil)
	if _, err := broken.Enqueue(Task{}); err == nil {
		t.Error("Enqueue on an uninitialised store must fail")
	}
	if _, err := broken.Remove("x"); err == nil {
		t.Error("Remove on an uninitialised store must fail")
	}
	if err := broken.Clear(); err == nil {
		t.Error("Clear on an uninitialised store must fail")
	}
	if _, _, err := broken.UpdateStatus("x", StatusFailed, nil); err == nil {
		t.Error("UpdateStatus on an uninitialised store must fail")
	}
}

func TestOpenRejectsCorruptTaskJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "queue.sqlite")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`
		INSERT INTO ansible_queue_tasks (
			id, title, target_node_id, target_node_name, target_host_route,
			target_ssh_user, target_ssh_port, category, primary_module,
			status, created_at, task_json, updated_at
		) VALUES ('bad', 'bad', 'n', 'n', 'n', 'core', 22, 'system', 'm',
			'staged', 1, 'not json', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "decode task_json") {
		t.Fatalf("corrupt row err = %v, want a loud decode error", err)
	}
}

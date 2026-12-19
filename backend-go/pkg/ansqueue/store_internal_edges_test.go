package ansqueue

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// openRawQueueDB opens a bare SQLite handle for driving Store.initialize
// directly against pre-seeded schemas.
func openRawQueueDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "queue.sqlite")+"?mode=rwc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func mustExec(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	if _, err := db.Exec(query); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

func TestInitializeWithoutDatabase(t *testing.T) {
	err := (&Store{}).initialize()
	if err == nil || !strings.Contains(err.Error(), "nil database handle") {
		t.Fatalf("err = %v", err)
	}
}

func TestStoreCloseWithoutDatabase(t *testing.T) {
	if err := (&Store{}).Close(); err != nil {
		t.Fatalf("Close on a store without a handle = %v", err)
	}
}

// TestInitializeReportsRecoveryError: a failing crash-recovery UPDATE must be
// surfaced, not swallowed.
func TestInitializeReportsRecoveryError(t *testing.T) {
	db := openRawQueueDB(t)
	mustExec(t, db, `CREATE TABLE ansible_queue_tasks (
		id TEXT PRIMARY KEY, status TEXT, error TEXT,
		created_at INTEGER, updated_at INTEGER)`)
	mustExec(t, db, `CREATE INDEX idx_ansible_queue_status ON ansible_queue_tasks(status, created_at ASC)`)
	mustExec(t, db, `INSERT INTO ansible_queue_tasks (id, status, created_at, updated_at)
		VALUES ('stuck', 'running', 1, 1)`)
	mustExec(t, db, `CREATE TRIGGER block_update BEFORE UPDATE ON ansible_queue_tasks
		BEGIN SELECT RAISE(ABORT, 'blocked'); END`)

	err := (&Store{db: db}).initialize()
	if err == nil || !strings.Contains(err.Error(), "recover running tasks") {
		t.Fatalf("err = %v", err)
	}
}

// TestInitializeReportsScanError: a NULL task_json cannot scan into a string
// and must abort the load loudly.
func TestInitializeReportsScanError(t *testing.T) {
	db := openRawQueueDB(t)
	mustExec(t, db, `CREATE TABLE ansible_queue_tasks (
		status TEXT, error TEXT, created_at INTEGER, updated_at INTEGER, task_json TEXT)`)
	mustExec(t, db, `CREATE INDEX idx_ansible_queue_status ON ansible_queue_tasks(status, created_at ASC)`)
	mustExec(t, db, `INSERT INTO ansible_queue_tasks (status, created_at, updated_at, task_json)
		VALUES ('staged', 1, 1, NULL)`)

	err := (&Store{db: db}).initialize()
	if err == nil || !strings.Contains(err.Error(), "scan queue row") {
		t.Fatalf("err = %v", err)
	}
}

// TestEnqueueReportsMarshalError: an unencodable Extra value must fail the
// enqueue instead of silently dropping the task.
func TestEnqueueReportsMarshalError(t *testing.T) {
	store := newTestStore(t)
	task := minimalTask()
	task.Extra = map[string]json.RawMessage{"broken": json.RawMessage(`{`)}
	if _, err := store.Enqueue(task); err == nil || !strings.Contains(err.Error(), "encode task") {
		t.Fatalf("err = %v", err)
	}
}

// TestUpdateStatusReportsMarshalError covers the same guard on the update path.
func TestUpdateStatusReportsMarshalError(t *testing.T) {
	store := newTestStore(t)
	task := minimalTask()
	task.ID = "task-update-marshal"
	if _, err := store.Enqueue(task); err != nil {
		t.Fatal(err)
	}

	store.mu.Lock()
	store.tasks[0].Extra = map[string]json.RawMessage{"broken": json.RawMessage(`{`)}
	store.mu.Unlock()

	if _, _, err := store.UpdateStatus(task.ID, StatusFailed, nil); err == nil || !strings.Contains(err.Error(), "encode task") {
		t.Fatalf("err = %v", err)
	}
}

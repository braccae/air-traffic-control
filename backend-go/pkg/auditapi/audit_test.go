package auditapi

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

func openTestAudit(t *testing.T) *Store {
	t.Helper()
	store, err := OpenAuditStore(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("OpenAuditStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func testEntry(actor, method, path string, status int) Entry {
	return Entry{
		Timestamp: "2026-01-02T03:04:05Z",
		Actor:     actor,
		Role:      "admin",
		Method:    method,
		Path:      path,
		Status:    status,
	}
}

func recordEntries(t *testing.T, store *Store, entries ...Entry) {
	t.Helper()
	for _, entry := range entries {
		if err := store.Record(entry); err != nil {
			t.Fatalf("Record(%+v): %v", entry, err)
		}
	}
}

// insertBatch seeds n rows through one transaction, bypassing Record's prune
// so the retention and clamp tests can build a large table quickly.
func insertBatch(t *testing.T, store *Store, n int) {
	t.Helper()
	tx, err := store.db.Begin()
	if err != nil {
		t.Fatalf("begin seed tx: %v", err)
	}
	for i := 0; i < n; i++ {
		if _, err := tx.Exec(
			`INSERT INTO audit_log (ts, actor, role, method, path, status)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			"2026-01-02T03:04:05Z", "seed", "admin", "POST", "/api/seed", 200,
		); err != nil {
			_ = tx.Rollback()
			t.Fatalf("seed row %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit seed tx: %v", err)
	}
}

func TestAuditStoreRoundTripNewestFirst(t *testing.T) {
	store := openTestAudit(t)

	// An empty table lists nothing, but never a nil slice.
	empty, err := store.List(Query{})
	if err != nil {
		t.Fatalf("List empty: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("List empty = %#v, want a non-nil empty slice", empty)
	}

	recordEntries(t, store,
		testEntry("alice", "POST", "/api/nodes", 201),
		testEntry("bob", "DELETE", "/api/nodes/n1", 204),
	)

	got, err := store.List(Query{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("List returned %d entries, want 2", len(got))
	}
	if got[0].Actor != "bob" || got[1].Actor != "alice" {
		t.Fatalf("entries are not newest first: %+v", got)
	}
	if got[0].ID <= got[1].ID {
		t.Fatalf("ids are not descending: %d, %d", got[0].ID, got[1].ID)
	}
	want := testEntry("alice", "POST", "/api/nodes", 201)
	want.ID = got[1].ID
	if got[1] != want {
		t.Fatalf("round-trip entry = %+v, want %+v", got[1], want)
	}
}

func TestAuditStorePrunesToRetention(t *testing.T) {
	store := openTestAudit(t)
	insertBatch(t, store, Retention)
	recordEntries(t, store, testEntry("alice", "POST", "/api/nodes", 201))

	var count, minID, maxID int64
	if err := store.db.QueryRow(`SELECT COUNT(*), MIN(id), MAX(id) FROM audit_log`).
		Scan(&count, &minID, &maxID); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if count != Retention {
		t.Fatalf("kept %d rows, want the cap %d", count, Retention)
	}
	if minID != 2 || maxID != Retention+1 {
		t.Fatalf("kept ids %d..%d, want 2..%d", minID, maxID, Retention+1)
	}
}

func TestAuditStoreLimitNormalization(t *testing.T) {
	store := openTestAudit(t)
	recordEntries(t, store,
		testEntry("a", "POST", "/api/1", 200),
		testEntry("b", "POST", "/api/2", 200),
		testEntry("c", "POST", "/api/3", 200),
	)

	cases := []struct {
		name  string
		limit int
		want  int
	}{
		{"zero uses the default", 0, 3},
		{"negative clamps to one", -5, 1},
		{"above max is clamped", 1000, 3},
		{"explicit limit", 2, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := store.List(Query{Limit: tc.limit})
			if err != nil {
				t.Fatalf("List(%d): %v", tc.limit, err)
			}
			if len(got) != tc.want {
				t.Fatalf("List(%d) returned %d entries, want %d", tc.limit, len(got), tc.want)
			}
		})
	}

	// The max clamp is real: more rows than MaxLimit still return MaxLimit.
	insertBatch(t, store, MaxLimit+5)
	got, err := store.List(Query{Limit: 10 * MaxLimit})
	if err != nil {
		t.Fatalf("List(max): %v", err)
	}
	if len(got) != MaxLimit {
		t.Fatalf("List(max) returned %d entries, want %d", len(got), MaxLimit)
	}
}

func TestAuditStoreFilters(t *testing.T) {
	store := openTestAudit(t)
	recordEntries(t, store,
		testEntry("alice", "POST", "/api/a", 200),
		testEntry("alice", "PUT", "/api/b", 200),
		testEntry("bob", "POST", "/api/c", 500),
	)

	byActor, err := store.List(Query{Actor: "alice"})
	if err != nil || len(byActor) != 2 {
		t.Fatalf("List(actor=alice) = %d entries, %v; want 2", len(byActor), err)
	}
	byMethod, err := store.List(Query{Method: "POST"})
	if err != nil || len(byMethod) != 2 {
		t.Fatalf("List(method=POST) = %d entries, %v; want 2", len(byMethod), err)
	}
	combined, err := store.List(Query{Actor: "alice", Method: "POST"})
	if err != nil || len(combined) != 1 || combined[0].Path != "/api/a" {
		t.Fatalf("List(actor=alice, method=POST) = %+v, %v; want /api/a", combined, err)
	}

	// SinceID pages backwards from an exclusive id.
	all, err := store.List(Query{})
	if err != nil || len(all) != 3 {
		t.Fatalf("List all = %d entries, %v", len(all), err)
	}
	older, err := store.List(Query{SinceID: all[0].ID})
	if err != nil || len(older) != 2 {
		t.Fatalf("List(since %d) = %d entries, %v; want 2", all[0].ID, len(older), err)
	}
	for _, entry := range older {
		if entry.ID >= all[0].ID {
			t.Fatalf("since_id filter kept id %d >= %d", entry.ID, all[0].ID)
		}
	}
}

func TestAuditStoreClosedDatabaseErrors(t *testing.T) {
	store := openTestAudit(t)
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := store.Record(testEntry("a", "POST", "/api/x", 200)); err == nil {
		t.Fatal("Record on a closed store succeeded, want an error")
	}
	if _, err := store.List(Query{}); err == nil {
		t.Fatal("List on a closed store succeeded, want an error")
	}

	var nilStore *Store
	if err := nilStore.Close(); err != nil {
		t.Fatalf("nil Close = %v, want nil", err)
	}
	if err := nilStore.Record(Entry{}); err == nil {
		t.Fatal("Record on a nil store succeeded, want an error")
	}
	if _, err := nilStore.List(Query{}); err == nil {
		t.Fatal("List on a nil store succeeded, want an error")
	}
}

func TestAuditStoreRecordErrorAfterTableDropped(t *testing.T) {
	store := openTestAudit(t)
	if _, err := store.db.Exec("DROP TABLE audit_log"); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	if err := store.Record(testEntry("a", "POST", "/api/x", 200)); err == nil {
		t.Fatal("Record without the table succeeded, want an error")
	}
	if _, err := store.List(Query{}); err == nil {
		t.Fatal("List without the table succeeded, want an error")
	}
}

func TestOpenAuditStoreRejectsBadPaths(t *testing.T) {
	for _, path := range []string{"", "   "} {
		if _, err := OpenAuditStore(path); err == nil {
			t.Fatalf("OpenAuditStore(%q) succeeded, want an error", path)
		}
	}
	missingDir := filepath.Join(t.TempDir(), "missing", "hosts-cache.sqlite")
	if _, err := OpenAuditStore(missingDir); err == nil {
		t.Fatal("OpenAuditStore in a missing directory succeeded, want an error")
	}
}

func TestAuditEntryJSONFields(t *testing.T) {
	raw, err := json.Marshal(Entry{
		ID: 7, Timestamp: "t", Actor: "a", Role: "r",
		Method: "POST", Path: "/api/x", Status: 201,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{"id", "ts", "actor", "role", "method", "path", "status"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("entry JSON misses %q: %s", key, raw)
		}
	}
	if len(fields) != 7 {
		t.Fatalf("entry JSON has %d fields, want 7: %s", len(fields), raw)
	}
}

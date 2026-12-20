package alertsapi

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

func openTestHistory(t *testing.T) *HistoryStore {
	t.Helper()
	store, err := OpenHistoryStore(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("OpenHistoryStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func testHistoryEntry(transition, hostID, severity, message string) HistoryEntry {
	return HistoryEntry{
		RecordedAt: "2026-01-02T03:04:05Z",
		Transition: transition,
		HostID:     hostID,
		Hostname:   "host-" + hostID,
		Datacenter: "dc-1",
		Severity:   severity,
		Kind:       "disk_usage",
		Source:     "/",
		Message:    message,
	}
}

func TestHistoryStoreRoundTripNewestFirst(t *testing.T) {
	store := openTestHistory(t)

	// An empty table lists nothing, but never a nil slice.
	empty, err := store.List(10)
	if err != nil {
		t.Fatalf("List empty: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("List empty = %#v, want a non-nil empty slice", empty)
	}

	entries := []HistoryEntry{
		testHistoryEntry(TransitionFired, "h1", "warning", "first"),
		testHistoryEntry(TransitionFired, "h1", "critical", "second"),
		testHistoryEntry(TransitionResolved, "h1", "critical", "third"),
	}
	if err := store.Record(entries); err != nil {
		t.Fatalf("Record: %v", err)
	}

	got, err := store.List(10)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("List returned %d entries, want 3", len(got))
	}
	for i, want := range []string{"third", "second", "first"} {
		if got[i].Message != want {
			t.Fatalf("entry %d = %q, want newest-first %q", i, got[i].Message, want)
		}
	}
	if got[0].ID <= got[1].ID || got[1].ID <= got[2].ID {
		t.Fatalf("ids are not descending: %d, %d, %d", got[0].ID, got[1].ID, got[2].ID)
	}
	if got[2] != (HistoryEntry{
		ID:         got[2].ID,
		RecordedAt: "2026-01-02T03:04:05Z",
		Transition: TransitionFired,
		HostID:     "h1",
		Hostname:   "host-h1",
		Datacenter: "dc-1",
		Severity:   "warning",
		Kind:       "disk_usage",
		Source:     "/",
		Message:    "first",
	}) {
		t.Fatalf("round-trip entry = %+v", got[2])
	}
}

func TestHistoryStoreListLimit(t *testing.T) {
	store := openTestHistory(t)
	for i := 0; i < 5; i++ {
		if err := store.Record([]HistoryEntry{testHistoryEntry(TransitionFired, "h", "warning", string(rune('a'+i)))}); err != nil {
			t.Fatalf("Record %d: %v", i, err)
		}
	}

	got, err := store.List(2)
	if err != nil {
		t.Fatalf("List(2): %v", err)
	}
	if len(got) != 2 || got[0].Message != "e" || got[1].Message != "d" {
		t.Fatalf("List(2) = %+v, want the two newest", got)
	}

	zero, err := store.List(0)
	if err != nil || zero == nil || len(zero) != 0 {
		t.Fatalf("List(0) = %#v, %v; want a non-nil empty slice", zero, err)
	}
}

func TestHistoryStorePrunesToRetention(t *testing.T) {
	store := openTestHistory(t)

	total := historyRetention + 3
	for start := 0; start < total; start += 1000 {
		batch := make([]HistoryEntry, 0, 1000)
		for i := start; i < total && i < start+1000; i++ {
			batch = append(batch, testHistoryEntry(TransitionFired, "h", "warning", "entry"))
		}
		if err := store.Record(batch); err != nil {
			t.Fatalf("Record batch at %d: %v", start, err)
		}
	}

	got, err := store.List(historyRetention + 10)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != historyRetention {
		t.Fatalf("kept %d rows, want the cap %d", len(got), historyRetention)
	}
	if got[0].ID != int64(total) {
		t.Fatalf("newest id = %d, want %d", got[0].ID, total)
	}
	if last := got[len(got)-1].ID; last != int64(total-historyRetention+1) {
		t.Fatalf("oldest kept id = %d, want %d", last, total-historyRetention+1)
	}
}

func TestHistoryStoreEmptyRecordIsNoOp(t *testing.T) {
	store := openTestHistory(t)
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// An empty record must not touch the (now closed) database.
	if err := store.Record(nil); err != nil {
		t.Fatalf("Record(nil) after close = %v, want nil", err)
	}
	if err := store.Record([]HistoryEntry{}); err != nil {
		t.Fatalf("Record(empty) after close = %v, want nil", err)
	}
}

func TestHistoryStoreClosedDatabaseErrors(t *testing.T) {
	store := openTestHistory(t)
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if err := store.Record([]HistoryEntry{testHistoryEntry(TransitionFired, "h", "warning", "x")}); err == nil {
		t.Fatal("Record on a closed store succeeded, want an error")
	}
	if _, err := store.List(10); err == nil {
		t.Fatal("List on a closed store succeeded, want an error")
	}

	var nilStore *HistoryStore
	if err := nilStore.Close(); err != nil {
		t.Fatalf("nil Close = %v, want nil", err)
	}
	if _, err := nilStore.List(10); err == nil {
		t.Fatal("List on a nil store succeeded, want an error")
	}
	if err := nilStore.Record([]HistoryEntry{{}}); err == nil {
		t.Fatal("Record on a nil store succeeded, want an error")
	}
}

func TestHistoryStoreRecordErrorAfterTableDropped(t *testing.T) {
	store := openTestHistory(t)
	if _, err := store.db.Exec("DROP TABLE alert_history"); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	if err := store.Record([]HistoryEntry{testHistoryEntry(TransitionFired, "h", "warning", "x")}); err == nil {
		t.Fatal("Record without the table succeeded, want an error")
	}
}

func TestOpenHistoryStoreRejectsBadPaths(t *testing.T) {
	for _, path := range []string{"", "   "} {
		if _, err := OpenHistoryStore(path); err == nil {
			t.Fatalf("OpenHistoryStore(%q) succeeded, want an error", path)
		}
	}
	missingDir := filepath.Join(t.TempDir(), "missing", "hosts-cache.sqlite")
	if _, err := OpenHistoryStore(missingDir); err == nil {
		t.Fatal("OpenHistoryStore in a missing directory succeeded, want an error")
	}
}

func TestHistoryEntryJSONFields(t *testing.T) {
	raw, err := json.Marshal(HistoryEntry{
		ID: 7, RecordedAt: "t", Transition: TransitionFired, HostID: "h",
		Hostname: "n", Datacenter: "d", Severity: "critical", Kind: "k",
		Source: "s", Message: "m",
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{
		"id", "recordedAt", "transition", "hostId", "hostname", "datacenter",
		"severity", "kind", "source", "message",
	} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("entry JSON misses %q: %s", key, raw)
		}
	}
	if len(fields) != 10 {
		t.Fatalf("entry JSON has %d fields, want 10: %s", len(fields), raw)
	}
}

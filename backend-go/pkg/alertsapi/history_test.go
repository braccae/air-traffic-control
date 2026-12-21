package alertsapi

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	empty, err := store.List(HistoryFilter{Limit: 10})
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

	got, err := store.List(HistoryFilter{Limit: 10})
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

	got, err := store.List(HistoryFilter{Limit: 2})
	if err != nil {
		t.Fatalf("List(2): %v", err)
	}
	if len(got) != 2 || got[0].Message != "e" || got[1].Message != "d" {
		t.Fatalf("List(2) = %+v, want the two newest", got)
	}

	zero, err := store.List(HistoryFilter{})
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

	got, err := store.List(HistoryFilter{Limit: historyRetention + 10})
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
	if _, err := store.List(HistoryFilter{Limit: 10}); err == nil {
		t.Fatal("List on a closed store succeeded, want an error")
	}

	var nilStore *HistoryStore
	if err := nilStore.Close(); err != nil {
		t.Fatalf("nil Close = %v, want nil", err)
	}
	if _, err := nilStore.List(HistoryFilter{Limit: 10}); err == nil {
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

// recordFilterFixture seeds three entries across two hosts, two kinds, two
// severities, both transitions and three distinct recorded_at values.
func recordFilterFixture(t *testing.T, store *HistoryStore) {
	t.Helper()
	entries := []HistoryEntry{
		{RecordedAt: "2026-01-02T03:04:05Z", Transition: TransitionFired, HostID: "h1", Hostname: "host-1", Datacenter: "dc-1", Severity: "critical", Kind: "disk_usage", Source: "/", Message: "old critical fired"},
		{RecordedAt: "2026-01-02T04:04:05Z", Transition: TransitionResolved, HostID: "h1", Hostname: "host-1", Datacenter: "dc-1", Severity: "warning", Kind: "pool_usage", Source: "tank", Message: "middle warning resolved"},
		{RecordedAt: "2026-01-02T05:04:05Z", Transition: TransitionFired, HostID: "h2", Hostname: "host-2", Datacenter: "dc-2", Severity: "critical", Kind: "pool_usage", Source: "tank", Message: "new critical fired"},
	}
	if err := store.Record(entries); err != nil {
		t.Fatalf("Record fixture: %v", err)
	}
}

func historyTestTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("parse %q: %v", value, err)
	}
	return parsed
}

func TestHistoryStoreListFilters(t *testing.T) {
	store := openTestHistory(t)
	recordFilterFixture(t, store)

	cases := []struct {
		name   string
		filter HistoryFilter
		want   []string
	}{
		{"no filter", HistoryFilter{Limit: 10}, []string{"new critical fired", "middle warning resolved", "old critical fired"}},
		{"limit", HistoryFilter{Limit: 2}, []string{"new critical fired", "middle warning resolved"}},
		{"host", HistoryFilter{Limit: 10, HostID: "h1"}, []string{"middle warning resolved", "old critical fired"}},
		{"kind", HistoryFilter{Limit: 10, Kind: "pool_usage"}, []string{"new critical fired", "middle warning resolved"}},
		{"severity", HistoryFilter{Limit: 10, Severity: "critical"}, []string{"new critical fired", "old critical fired"}},
		{"transition", HistoryFilter{Limit: 10, Transition: TransitionResolved}, []string{"middle warning resolved"}},
		{"since is inclusive", HistoryFilter{Limit: 10, Since: historyTestTime(t, "2026-01-02T04:04:05Z")}, []string{"new critical fired", "middle warning resolved"}},
		{"until is inclusive", HistoryFilter{Limit: 10, Until: historyTestTime(t, "2026-01-02T04:04:05Z")}, []string{"middle warning resolved", "old critical fired"}},
		{"same instant bounds", HistoryFilter{Limit: 10, Since: historyTestTime(t, "2026-01-02T04:04:05Z"), Until: historyTestTime(t, "2026-01-02T04:04:05Z")}, []string{"middle warning resolved"}},
		{"non-UTC is normalized", HistoryFilter{Limit: 10, Since: historyTestTime(t, "2026-01-02T06:04:05+02:00")}, []string{"new critical fired", "middle warning resolved"}},
		{
			name:   "all combined",
			filter: HistoryFilter{Limit: 10, HostID: "h2", Kind: "pool_usage", Severity: "critical", Transition: TransitionFired, Since: historyTestTime(t, "2026-01-02T05:00:00Z")},
			want:   []string{"new critical fired"},
		},
		{"since after until matches nothing", HistoryFilter{Limit: 10, Since: historyTestTime(t, "2026-01-02T05:04:05Z"), Until: historyTestTime(t, "2026-01-02T03:04:05Z")}, nil},
		{"unknown host matches nothing", HistoryFilter{Limit: 10, HostID: "nope"}, nil},
		{"unknown kind matches nothing", HistoryFilter{Limit: 10, Kind: "no_such_kind"}, nil},
		{"unknown severity matches nothing", HistoryFilter{Limit: 10, Severity: "info"}, nil},
		{"unknown transition matches nothing", HistoryFilter{Limit: 10, Transition: "acknowledged"}, nil},
		{"zero limit lists nothing", HistoryFilter{}, nil},
		{"negative limit lists nothing", HistoryFilter{Limit: -1}, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := store.List(tc.filter)
			if err != nil {
				t.Fatalf("List(%+v): %v", tc.filter, err)
			}
			if got == nil {
				t.Fatalf("List(%+v) = nil, want a non-nil slice", tc.filter)
			}
			messages := make([]string, len(got))
			for i := range got {
				messages[i] = got[i].Message
			}
			if strings.Join(messages, "|") != strings.Join(tc.want, "|") {
				t.Fatalf("List(%+v) = %v, want %v", tc.filter, messages, tc.want)
			}
		})
	}
}

// TestHistoryStoreListScanError forces a row whose id cannot scan into int64.
// SQLite rejects a non-integer rowid on an INTEGER PRIMARY KEY table with
// "datatype mismatch", so instead of the INSERT into the migrated table the
// table is pre-created with a TEXT id; List still fails while scanning, which
// is the path under test. rows.Err is not forced: it needs a driver-level
// iteration failure that SQLite does not expose from a normal query.
func TestHistoryStoreListScanError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	if _, err := raw.Exec(`CREATE TABLE alert_history (
		id TEXT PRIMARY KEY, recorded_at TEXT NOT NULL, transition TEXT NOT NULL,
		host_id TEXT NOT NULL, hostname TEXT NOT NULL, datacenter TEXT NOT NULL,
		severity TEXT NOT NULL, kind TEXT NOT NULL, source TEXT NOT NULL, message TEXT NOT NULL)`); err != nil {
		_ = raw.Close()
		t.Fatalf("create table: %v", err)
	}
	if _, err := raw.Exec(`INSERT INTO alert_history
		(id, recorded_at, transition, host_id, hostname, datacenter, severity, kind, source, message)
		VALUES ('not-an-int', '2026-01-02T03:04:05Z', 'fired', 'h', 'n', 'd', 'warning', 'k', 's', 'm')`); err != nil {
		_ = raw.Close()
		t.Fatalf("insert: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	store, err := OpenHistoryStore(path)
	if err != nil {
		t.Fatalf("OpenHistoryStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := store.List(HistoryFilter{Limit: 10}); err == nil || !strings.Contains(err.Error(), "scan alert history") {
		t.Fatalf("List = %v, want a scan error", err)
	}
}

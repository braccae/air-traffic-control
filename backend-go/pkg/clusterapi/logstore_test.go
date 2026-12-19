package clusterapi

import (
	"testing"
)

func TestLogStoreRecordDefaultsAndSequence(t *testing.T) {
	ls := NewLogStore()

	first := ls.Record(LogEntry{Message: "no source or timestamp"})
	if first.ID != 1 {
		t.Fatalf("expected sequence ID 1, got %d", first.ID)
	}
	if first.Source != "atc/coordinator" {
		t.Fatalf("expected default source, got %q", first.Source)
	}
	if first.TS == 0 {
		t.Fatal("expected a default timestamp to be set")
	}

	second := ls.Record(LogEntry{TS: 1234, Source: "custom", Message: "explicit"})
	if second.ID != 2 {
		t.Fatalf("expected sequence ID 2, got %d", second.ID)
	}
	if second.TS != 1234 || second.Source != "custom" {
		t.Fatalf("explicit fields must be preserved, got %+v", second)
	}
}

func TestLogStoreEvictsAtCapacity(t *testing.T) {
	ls := NewLogStore()
	for i := 0; i < ClusterLogCapacity+5; i++ {
		ls.Record(LogEntry{Message: "entry"})
	}

	entries := ls.List(ClusterLogCapacity, "", "", 0)
	if len(entries) != ClusterLogCapacity {
		t.Fatalf("expected buffer capped at %d, got %d", ClusterLogCapacity, len(entries))
	}
	if entries[0].ID != 6 {
		t.Fatalf("expected oldest entries evicted, first ID = %d", entries[0].ID)
	}
	if entries[len(entries)-1].ID != int64(ClusterLogCapacity+5) {
		t.Fatalf("expected newest entry last, got ID %d", entries[len(entries)-1].ID)
	}
}

func TestLogStoreListFiltersAndLimits(t *testing.T) {
	ls := NewLogStore()
	ls.Record(LogEntry{Kind: KindApp, Host: "a", Message: "app-a"})
	ls.Record(LogEntry{Kind: KindNode, Host: "b", Message: "node-b"})
	ls.Record(LogEntry{Kind: KindNode, Host: "a", Message: "node-a"})
	ls.Record(LogEntry{Kind: KindPoll, Host: "b", Message: "poll-b"})

	tests := []struct {
		name    string
		limit   int
		kind    ClusterLogKind
		host    string
		sinceID int64
		want    []string
	}{
		{name: "default limit", limit: 0, want: []string{"app-a", "node-b", "node-a", "poll-b"}},
		{name: "limit above capacity", limit: ClusterLogCapacity + 50, want: []string{"app-a", "node-b", "node-a", "poll-b"}},
		{name: "kind filter", kind: KindNode, want: []string{"node-b", "node-a"}},
		{name: "host filter", host: "b", want: []string{"node-b", "poll-b"}},
		{name: "since ID filter", sinceID: 2, want: []string{"node-a", "poll-b"}},
		{name: "truncates to newest", limit: 2, want: []string{"node-a", "poll-b"}},
		{name: "combined filters", limit: 1, kind: KindNode, host: "a", sinceID: 1, want: []string{"node-a"}},
		{name: "no matches", kind: KindApp, host: "missing", want: nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ls.List(tc.limit, tc.kind, tc.host, tc.sinceID)
			if len(got) != len(tc.want) {
				t.Fatalf("expected %d entries, got %d: %+v", len(tc.want), len(got), got)
			}
			for i, msg := range tc.want {
				if got[i].Message != msg {
					t.Fatalf("entry %d: expected %q, got %q", i, msg, got[i].Message)
				}
			}
		})
	}
}

func TestLogStoreConcurrentRecordAndList(t *testing.T) {
	ls := NewLogStore()
	done := make(chan struct{})
	for i := 0; i < 8; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for j := 0; j < 50; j++ {
				ls.Record(LogEntry{Message: "concurrent"})
				_ = ls.List(10, "", "", 0)
			}
		}()
	}
	for i := 0; i < 8; i++ {
		<-done
	}
	if got := len(ls.List(ClusterLogCapacity, "", "", 0)); got != 400 {
		t.Fatalf("expected 400 entries, got %d", got)
	}
}

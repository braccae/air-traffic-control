package listenersapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

type fakeCache struct {
	hosts      []hostcache.NodeRecord
	sections   map[string]json.RawMessage
	err        error
	sectionErr error
}

func (f *fakeCache) GetAllHosts() ([]hostcache.NodeRecord, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.hosts, nil
}

func (f *fakeCache) GetHostSection(hostID, section string) (hostcache.SectionEntry, bool, error) {
	if f.sectionErr != nil {
		return hostcache.SectionEntry{}, false, f.sectionErr
	}
	raw, ok := f.sections[hostID+"/"+section]
	if !ok {
		return hostcache.SectionEntry{}, false, nil
	}
	return hostcache.SectionEntry{DataJSON: raw}, true, nil
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	return raw
}

func TestNewAPIRequiresCache(t *testing.T) {
	if api := NewAPI(Options{}); api != nil {
		t.Fatalf("NewAPI without a cache = %+v, want nil", api)
	}
	var nilAPI *API
	mux := http.NewServeMux()
	nilAPI.Register(mux) // must not panic
	if _, err := nilAPI.Snapshot(); err == nil {
		t.Fatal("Snapshot on a nil API must fail")
	}
}

func TestSnapshotEmptyCache(t *testing.T) {
	overview, err := NewAPI(Options{Cache: &fakeCache{}}).Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if overview.Hosts == nil || overview.Warnings == nil {
		t.Fatalf("empty overview must have non-nil slices: %+v", overview)
	}
	if len(overview.Hosts) != 0 || len(overview.Warnings) != 0 {
		t.Fatalf("empty overview = %+v", overview)
	}
	if overview.Totals != (Totals{}) {
		t.Fatalf("empty totals = %+v", overview.Totals)
	}
}

func TestSnapshotSortsRowsAndSumsTotals(t *testing.T) {
	cache := &fakeCache{
		// Deliberately unsorted: rows must come out by display name.
		hosts: []hostcache.NodeRecord{
			{ID: "node-b", Name: "beta"},
			{ID: "node-a", Name: "alpha"},
		},
		sections: map[string]json.RawMessage{
			"node-a/listeners": mustJSON(t, cachedState{
				Source: "ss",
				Listeners: []Listener{
					{Protocol: "tcp6", State: "LISTEN", Address: "::", Port: 80, Exposed: true},
					{Protocol: "udp6", State: "UNCONN", Address: "::1", Port: 53},
					{Protocol: "tcp", State: "LISTEN", Address: "127.0.0.1", Port: 22, Process: "sshd", PID: 42},
				},
				Summary:  Summary{Total: 3, TCP: 2, UDP: 1, Exposed: 1, Loopback: 2},
				Warnings: []string{"skipped 1 malformed socket lines"},
			}),
			"node-b/listeners": mustJSON(t, cachedState{
				Source: "ss",
				Listeners: []Listener{
					{Protocol: "udp", State: "UNCONN", Address: "0.0.0.0", Port: 68, Exposed: true},
					{Protocol: "tcp", State: "LISTEN", Address: "0.0.0.0", Port: 443, Exposed: true},
				},
			}),
		},
	}

	overview, err := NewAPI(Options{Cache: cache}).Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(overview.Hosts) != 2 {
		t.Fatalf("hosts = %+v, want 2", overview.Hosts)
	}
	if overview.Hosts[0].Host != "alpha" || overview.Hosts[1].Host != "beta" {
		t.Fatalf("hosts = %q, %q, want alpha, beta (rows must be sorted)", overview.Hosts[0].Host, overview.Hosts[1].Host)
	}

	wantTotals := Totals{Hosts: 2, Listeners: 5, TCP: 3, UDP: 2, Exposed: 3}
	if overview.Totals != wantTotals {
		t.Fatalf("totals = %+v, want %+v (tcp6/udp6 classified, exposed only when set)", overview.Totals, wantTotals)
	}

	alpha := overview.Hosts[0]
	if alpha.Source != "ss" || alpha.Summary != (Summary{Total: 3, TCP: 2, UDP: 1, Exposed: 1, Loopback: 2}) {
		t.Fatalf("alpha row = %+v, want the cached source and summary", alpha)
	}
	if len(alpha.Listeners) != 3 || alpha.Listeners[0].Protocol != "tcp6" || alpha.Listeners[2].PID != 42 {
		t.Fatalf("alpha listeners = %+v, want payload order kept", alpha.Listeners)
	}
	if len(alpha.Warnings) != 1 || alpha.Warnings[0] != "skipped 1 malformed socket lines" {
		t.Fatalf("alpha warnings = %v, want the plugin warnings", alpha.Warnings)
	}
	if overview.Warnings == nil {
		t.Fatal("top-level warnings must be non-nil")
	}
}

func TestSnapshotSortTieBreaksByHostID(t *testing.T) {
	cache := &fakeCache{
		hosts: []hostcache.NodeRecord{
			{ID: "node-2", Name: "same"},
			{ID: "node-1", Name: "same"},
		},
		sections: map[string]json.RawMessage{
			"node-2/listeners": mustJSON(t, cachedState{Source: "second"}),
			"node-1/listeners": mustJSON(t, cachedState{Source: "first"}),
		},
	}
	overview, err := NewAPI(Options{Cache: cache}).Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(overview.Hosts) != 2 || overview.Hosts[0].Source != "first" || overview.Hosts[1].Source != "second" {
		t.Fatalf("hosts = %+v, want equal display names ordered by host id (node-1 first)", overview.Hosts)
	}
}

func TestSnapshotSkipsHostsWithoutCachedSection(t *testing.T) {
	cache := &fakeCache{
		hosts: []hostcache.NodeRecord{
			{ID: "node-missing", Name: "missing"},
			{ID: "node-empty", Name: "empty"},
			{ID: "node-ok", Name: "ok"},
		},
		sections: map[string]json.RawMessage{
			"node-empty/listeners": {},
			"node-ok/listeners":    mustJSON(t, cachedState{Listeners: []Listener{{Protocol: "tcp", Port: 22}}}),
		},
	}
	overview, err := NewAPI(Options{Cache: cache}).Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(overview.Hosts) != 1 || overview.Hosts[0].Host != "ok" {
		t.Fatalf("hosts = %+v, want only the host with cached data", overview.Hosts)
	}
	if overview.Totals != (Totals{Hosts: 1, Listeners: 1, TCP: 1}) {
		t.Fatalf("totals = %+v, want only the cached host counted", overview.Totals)
	}
}

func TestSnapshotMalformedAndNullEntries(t *testing.T) {
	cache := &fakeCache{
		hosts: []hostcache.NodeRecord{
			{ID: "node-bad", Name: "bad"},
			{ID: "node-null", Name: "null"},
			{ID: "node-ok", Name: "ok"},
		},
		sections: map[string]json.RawMessage{
			"node-bad/listeners":  json.RawMessage(`{not json`),
			"node-null/listeners": json.RawMessage(`null`),
			"node-ok/listeners":   mustJSON(t, cachedState{Listeners: []Listener{{Protocol: "tcp", Exposed: true}}}),
		},
	}

	overview, err := NewAPI(Options{Cache: cache}).Snapshot()
	if err != nil {
		t.Fatalf("malformed entries must never fail the overview: %v", err)
	}
	if len(overview.Hosts) != 3 {
		t.Fatalf("hosts = %+v, want a row for every cached entry", overview.Hosts)
	}
	for i := range 2 {
		row := overview.Hosts[i]
		if len(row.Warnings) != 1 || row.Warnings[0] != "malformed cached listeners entry" {
			t.Fatalf("hosts[%d].Warnings = %v, want the malformed warning", i, row.Warnings)
		}
		if row.Summary != (Summary{}) || len(row.Listeners) != 0 || row.Listeners == nil {
			t.Fatalf("hosts[%d] = %+v, want zero summary and empty non-nil listeners", i, row)
		}
	}
	// Hosts counts every row, but the listener totals only count valid rows.
	if overview.Totals != (Totals{Hosts: 3, Listeners: 1, TCP: 1, Exposed: 1}) {
		t.Fatalf("totals = %+v, want malformed rows contributing nothing", overview.Totals)
	}
}

func TestSnapshotTotalsComeFromRowsNotSummary(t *testing.T) {
	cache := &fakeCache{
		hosts: []hostcache.NodeRecord{{ID: "node-a", Name: "alpha"}},
		sections: map[string]json.RawMessage{
			"node-a/listeners": mustJSON(t, cachedState{
				Listeners: []Listener{{Protocol: "tcp", Exposed: true}},
				Summary:   Summary{Total: 9, TCP: 9, Exposed: 9},
			}),
		},
	}
	overview, err := NewAPI(Options{Cache: cache}).Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if overview.Hosts[0].Summary.Total != 9 {
		t.Fatalf("host summary = %+v, want the cached summary kept", overview.Hosts[0].Summary)
	}
	if overview.Totals.Listeners != 1 || overview.Totals.TCP != 1 || overview.Totals.Exposed != 1 {
		t.Fatalf("totals = %+v, want the row-derived counts (1), never the cached summary (9)", overview.Totals)
	}
}

func TestSnapshotNilListenerList(t *testing.T) {
	cache := &fakeCache{
		hosts: []hostcache.NodeRecord{{ID: "node-a", Name: "alpha"}},
		sections: map[string]json.RawMessage{
			"node-a/listeners": mustJSON(t, cachedState{Source: "ss"}),
		},
	}
	overview, err := NewAPI(Options{Cache: cache}).Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if overview.Hosts[0].Listeners == nil || len(overview.Hosts[0].Listeners) != 0 {
		t.Fatalf("listeners = %#v, want a non-nil empty slice", overview.Hosts[0].Listeners)
	}
}

func TestSnapshotReadErrors(t *testing.T) {
	t.Run("hosts", func(t *testing.T) {
		_, err := NewAPI(Options{Cache: &fakeCache{err: errors.New("database is locked")}}).Snapshot()
		if err == nil || !strings.Contains(err.Error(), "read hosts") || !strings.Contains(err.Error(), "database is locked") {
			t.Fatalf("error = %v, want the read hosts context and cause", err)
		}
	})

	t.Run("section", func(t *testing.T) {
		cache := &fakeCache{
			hosts:      []hostcache.NodeRecord{{ID: "node-a", Name: "alpha"}},
			sectionErr: errors.New("disk I/O error"),
		}
		_, err := NewAPI(Options{Cache: cache}).Snapshot()
		if err == nil || !strings.Contains(err.Error(), "read listeners section for node-a") || !strings.Contains(err.Error(), "disk I/O error") {
			t.Fatalf("error = %v, want the host id and cause", err)
		}
	})
}

func TestSnapshotHostNameFallback(t *testing.T) {
	cache := &fakeCache{
		hosts: []hostcache.NodeRecord{
			{ID: "node-name", Name: "named", ShortName: "short"},
			{ID: "node-short", ShortName: "shorty"},
			{ID: "node-id"},
			{},
		},
		sections: map[string]json.RawMessage{
			"node-name/listeners":  mustJSON(t, cachedState{}),
			"node-short/listeners": json.RawMessage(`{"extra":"ignored"}`),
			"node-id/listeners":    mustJSON(t, cachedState{}),
			"/listeners":           mustJSON(t, cachedState{}),
		},
	}
	overview, err := NewAPI(Options{Cache: cache}).Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	want := []string{"named", "node-id", "shorty", "unknown"}
	if len(overview.Hosts) != len(want) {
		t.Fatalf("hosts = %+v, want %d rows", overview.Hosts, len(want))
	}
	for i, name := range want {
		if overview.Hosts[i].Host != name {
			t.Fatalf("hosts[%d].Host = %q, want %q", i, overview.Hosts[i].Host, name)
		}
		if overview.Hosts[i].Listeners == nil {
			t.Fatalf("hosts[%d].Listeners is nil, want []", i)
		}
	}
}

func TestOverviewHandler(t *testing.T) {
	cache := &fakeCache{
		hosts: []hostcache.NodeRecord{{ID: "node-a", Name: "alpha"}},
		sections: map[string]json.RawMessage{
			"node-a/listeners": mustJSON(t, cachedState{Listeners: []Listener{{Protocol: "udp", Exposed: true}}}),
		},
	}
	mux := http.NewServeMux()
	NewAPI(Options{Cache: cache}).Register(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/listeners", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/listeners = %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var body struct {
		Success  bool           `json:"success"`
		Hosts    []HostOverview `json:"hosts"`
		Totals   Totals         `json:"totals"`
		Warnings []string       `json:"warnings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !body.Success || len(body.Hosts) != 1 || body.Hosts[0].Host != "alpha" {
		t.Fatalf("payload = %+v", body)
	}
	if body.Totals != (Totals{Hosts: 1, Listeners: 1, UDP: 1, Exposed: 1}) || body.Warnings == nil {
		t.Fatalf("payload totals/warnings = %+v / %v", body.Totals, body.Warnings)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/listeners", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/listeners = %d, want 405", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Method not allowed") {
		t.Fatalf("POST body = %s, want the method error", rec.Body.String())
	}
}

func TestOverviewHandlerCacheError(t *testing.T) {
	mux := http.NewServeMux()
	NewAPI(Options{Cache: &fakeCache{err: errors.New("database is locked")}}).Register(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/listeners", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET /api/listeners with a broken cache = %d, want 500", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "database is locked") {
		t.Fatalf("body = %s, want the error cause", rec.Body.String())
	}
}

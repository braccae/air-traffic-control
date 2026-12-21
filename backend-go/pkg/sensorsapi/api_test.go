package sensorsapi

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
	if _, err := (&API{}).Snapshot(); err == nil || !strings.Contains(err.Error(), "cache is required") {
		t.Fatalf("Snapshot without a cache error = %v, want the cache message", err)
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
			{ID: "node-c", Name: "gamma"},
		},
		sections: map[string]json.RawMessage{
			"node-b/sensors": mustJSON(t, cachedState{
				Summary:  Summary{Chips: 2, Sensors: 5, Temperatures: 3, Fans: 1, Voltages: 1, Critical: 1, MaxTemperature: 85, HottestSensor: "coretemp Package id 0"},
				Warnings: []string{"truncated at 512 sensors"},
			}),
			"node-a/sensors": mustJSON(t, cachedState{
				Summary: Summary{Chips: 1, Sensors: 2, Temperatures: 1, Powers: 1, Warning: 1, MaxTemperature: 60, HottestSensor: "nvme Composite"},
			}),
			// Same max temperature as beta: the tie must keep beta, the first
			// row in sorted order.
			"node-c/sensors": mustJSON(t, cachedState{
				Summary: Summary{Chips: 1, Sensors: 1, Temperatures: 1, Currents: 1, MaxTemperature: 85, HottestSensor: "amdgpu edge"},
			}),
		},
	}

	overview, err := NewAPI(Options{Cache: cache}).Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(overview.Hosts) != 3 {
		t.Fatalf("hosts = %+v, want 3", overview.Hosts)
	}
	for i, want := range []string{"alpha", "beta", "gamma"} {
		if overview.Hosts[i].Host != want {
			t.Fatalf("hosts[%d] = %q, want %q (rows must be sorted)", i, overview.Hosts[i].Host, want)
		}
	}

	wantTotals := Totals{
		Hosts: 3, WithAlerts: 2, Sensors: 8, Temperatures: 5, Fans: 1, Voltages: 1,
		Powers: 1, Currents: 1, Critical: 1, Warning: 1,
		MaxTemperature: 85, HottestHost: "beta", HottestSensor: "coretemp Package id 0",
	}
	if overview.Totals != wantTotals {
		t.Fatalf("totals = %+v, want %+v", overview.Totals, wantTotals)
	}

	if beta := overview.Hosts[1]; len(beta.Warnings) != 1 || beta.Warnings[0] != "truncated at 512 sensors" {
		t.Fatalf("beta warnings = %v, want the plugin warnings preserved", beta.Warnings)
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
			"node-2/sensors": mustJSON(t, cachedState{Warnings: []string{"second"}}),
			"node-1/sensors": mustJSON(t, cachedState{Warnings: []string{"first"}}),
		},
	}
	overview, err := NewAPI(Options{Cache: cache}).Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(overview.Hosts) != 2 || overview.Hosts[0].Warnings[0] != "first" || overview.Hosts[1].Warnings[0] != "second" {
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
			"node-empty/sensors": {},
			"node-ok/sensors":    mustJSON(t, cachedState{Summary: Summary{Sensors: 1, Temperatures: 1, MaxTemperature: 42, HottestSensor: "k10temp Tctl"}}),
		},
	}
	overview, err := NewAPI(Options{Cache: cache}).Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(overview.Hosts) != 1 || overview.Hosts[0].Host != "ok" {
		t.Fatalf("hosts = %+v, want only the host with cached data", overview.Hosts)
	}
	if overview.Totals.Hosts != 1 || overview.Totals.Sensors != 1 || overview.Totals.HottestHost != "ok" {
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
			"node-bad/sensors":  json.RawMessage(`{not json`),
			"node-null/sensors": json.RawMessage(`null`),
			"node-ok/sensors":   mustJSON(t, cachedState{Summary: Summary{Sensors: 2, Critical: 1}}),
		},
	}

	overview, err := NewAPI(Options{Cache: cache}).Snapshot()
	if err != nil {
		t.Fatalf("malformed entries must never fail the overview: %v", err)
	}
	if len(overview.Hosts) != 3 {
		t.Fatalf("hosts = %+v, want a row for every cached entry", overview.Hosts)
	}
	for _, i := range []int{0, 1} {
		row := overview.Hosts[i]
		if len(row.Warnings) != 1 || row.Warnings[0] != "malformed cached sensors entry" {
			t.Fatalf("hosts[%d].Warnings = %v, want the malformed warning", i, row.Warnings)
		}
		if row.Summary != (Summary{}) {
			t.Fatalf("hosts[%d].Summary = %+v, want zero", i, row.Summary)
		}
	}
	// Hosts counts every row, but the sensor totals only sum valid summaries.
	wantTotals := Totals{Hosts: 3, WithAlerts: 1, Sensors: 2, Critical: 1}
	if overview.Totals != wantTotals {
		t.Fatalf("totals = %+v, want %+v", overview.Totals, wantTotals)
	}
}

func TestSnapshotSummaryIsAuthoritative(t *testing.T) {
	cache := &fakeCache{
		hosts: []hostcache.NodeRecord{{ID: "node-a", Name: "alpha"}},
		sections: map[string]json.RawMessage{
			// The payload carries no per-sensor list to recount: the summary is
			// the only honest source for the severity count.
			"node-a/sensors": mustJSON(t, cachedState{Summary: Summary{Critical: 5}}),
		},
	}
	overview, err := NewAPI(Options{Cache: cache}).Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if overview.Totals.Critical != 5 || overview.Totals.WithAlerts != 1 {
		t.Fatalf("totals = %+v, want the summary counts (5), never a recount", overview.Totals)
	}
}

func TestSnapshotZeroSensorHostKeepsRow(t *testing.T) {
	cache := &fakeCache{
		hosts: []hostcache.NodeRecord{
			{ID: "node-cold", Name: "cold"},
			{ID: "node-hot", Name: "hot"},
		},
		sections: map[string]json.RawMessage{
			"node-cold/sensors": mustJSON(t, cachedState{Warnings: []string{"no hwmon sensors found"}}),
			"node-hot/sensors":  mustJSON(t, cachedState{Summary: Summary{Temperatures: 1, MaxTemperature: 70, HottestSensor: "k10temp Tctl"}}),
		},
	}
	overview, err := NewAPI(Options{Cache: cache}).Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(overview.Hosts) != 2 || overview.Hosts[0].Host != "cold" {
		t.Fatalf("hosts = %+v, want the zero-sensor host as a row", overview.Hosts)
	}
	if len(overview.Hosts[0].Warnings) != 1 {
		t.Fatalf("cold warnings = %v, want the plugin warning", overview.Hosts[0].Warnings)
	}
	if overview.Totals.MaxTemperature != 70 || overview.Totals.HottestHost != "hot" || overview.Totals.HottestSensor != "k10temp Tctl" {
		t.Fatalf("totals = %+v, want the hottest host to be the one that measured a temperature", overview.Totals)
	}
}

func TestSnapshotHostReadError(t *testing.T) {
	_, err := NewAPI(Options{Cache: &fakeCache{err: errors.New("database is locked")}}).Snapshot()
	if err == nil {
		t.Fatal("Snapshot must surface a host read error")
	}
	if !strings.Contains(err.Error(), "read hosts") || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("error = %q, want the read hosts context and cause", err)
	}
}

func TestSnapshotSectionReadError(t *testing.T) {
	cache := &fakeCache{
		hosts:      []hostcache.NodeRecord{{ID: "node-a", Name: "alpha"}},
		sectionErr: errors.New("disk I/O error"),
	}
	_, err := NewAPI(Options{Cache: cache}).Snapshot()
	if err == nil {
		t.Fatal("Snapshot must surface a section read error")
	}
	if !strings.Contains(err.Error(), "read sensors section for node-a") || !strings.Contains(err.Error(), "disk I/O error") {
		t.Fatalf("error = %q, want host id and cause", err)
	}
}

func TestOverviewHandler(t *testing.T) {
	cache := &fakeCache{
		hosts: []hostcache.NodeRecord{{ID: "node-a", Name: "alpha"}},
		sections: map[string]json.RawMessage{
			"node-a/sensors": mustJSON(t, cachedState{Summary: Summary{Warning: 1, Sensors: 1}}),
		},
	}
	mux := http.NewServeMux()
	NewAPI(Options{Cache: cache}).Register(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/sensors", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/sensors = %d: %s", rec.Code, rec.Body.String())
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
	if body.Totals.Hosts != 1 || body.Totals.Warning != 1 || body.Warnings == nil {
		t.Fatalf("payload totals/warnings = %+v / %v", body.Totals, body.Warnings)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/sensors", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/sensors = %d, want 405", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("POST Content-Type = %q, want application/json", got)
	}
	if !strings.Contains(rec.Body.String(), "Method not allowed") {
		t.Fatalf("POST body = %s, want the method error", rec.Body.String())
	}
}

func TestOverviewHandlerStoreError(t *testing.T) {
	mux := http.NewServeMux()
	NewAPI(Options{Cache: &fakeCache{err: errors.New("database is locked")}}).Register(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/sensors", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET /api/sensors with a broken cache = %d, want 500", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "database is locked") {
		t.Fatalf("body = %s, want the error cause", rec.Body.String())
	}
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
			"node-name/sensors":  mustJSON(t, cachedState{}),
			"node-short/sensors": json.RawMessage(`{"extra":"ignored"}`),
			"node-id/sensors":    mustJSON(t, cachedState{}),
			"/sensors":           mustJSON(t, cachedState{}),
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
	}
}

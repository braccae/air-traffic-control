package securityapi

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
	if len(overview.Hosts) != 0 || overview.Warnings == nil || len(overview.Warnings) != 0 {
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
			"node-b/security": mustJSON(t, cachedState{
				Summary:  Summary{Findings: 2, Info: 2, Checks: 5},
				Findings: []Finding{{Severity: "info", Category: "ssh", Title: "b1"}, {Severity: "info", Category: "ssh", Title: "b2"}},
				MAC:      MACState{AppArmor: "enabled", SELinux: "unknown"},
				Warnings: []string{"unreadable file"},
			}),
			"node-a/security": mustJSON(t, cachedState{
				Summary:     Summary{Findings: 1, Critical: 1, Checks: 4},
				Findings:    []Finding{{Severity: "critical", Category: "file", Title: "a1", Detail: "mode 666", Source: "/etc/shadow"}},
				Truncated:   true,
				CollectedAt: "2026-12-20T12:00:00Z",
			}),
			"node-c/security": mustJSON(t, cachedState{
				Summary: Summary{Findings: 3, Warning: 2, Info: 1, Checks: 12},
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

	wantTotals := Totals{Hosts: 3, WithFindings: 2, Findings: 6, Critical: 1, Warning: 2, Info: 3}
	if overview.Totals != wantTotals {
		t.Fatalf("totals = %+v, want %+v", overview.Totals, wantTotals)
	}

	alpha := overview.Hosts[0]
	if len(alpha.Findings) != 1 || alpha.Findings[0].Detail != "mode 666" || alpha.Findings[0].Source != "/etc/shadow" {
		t.Fatalf("alpha findings = %+v, want the payload finding preserved", alpha.Findings)
	}
	if !alpha.Truncated || alpha.CollectedAt != "2026-12-20T12:00:00Z" {
		t.Fatalf("alpha row = %+v, want truncated and collectedAt", alpha)
	}

	beta := overview.Hosts[1]
	if beta.MAC.AppArmor != "enabled" || beta.MAC.SELinux != "unknown" {
		t.Fatalf("beta mac = %+v", beta.MAC)
	}
	if len(beta.Warnings) != 1 || beta.Warnings[0] != "unreadable file" {
		t.Fatalf("beta warnings = %v, want the plugin warnings", beta.Warnings)
	}
	if len(beta.Findings) != 2 || beta.Findings[0].Title != "b1" || beta.Findings[1].Title != "b2" {
		t.Fatalf("beta findings = %+v, want payload order kept", beta.Findings)
	}

	if overview.Hosts[2].Findings == nil {
		t.Fatal("a host without findings must still have a non-nil Findings slice")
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
			"node-2/security": mustJSON(t, cachedState{CollectedAt: "second"}),
			"node-1/security": mustJSON(t, cachedState{CollectedAt: "first"}),
		},
	}
	overview, err := NewAPI(Options{Cache: cache}).Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(overview.Hosts) != 2 || overview.Hosts[0].CollectedAt != "first" || overview.Hosts[1].CollectedAt != "second" {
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
			"node-empty/security": {},
			"node-ok/security":    mustJSON(t, cachedState{Summary: Summary{Info: 1, Findings: 1}}),
		},
	}
	overview, err := NewAPI(Options{Cache: cache}).Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(overview.Hosts) != 1 || overview.Hosts[0].Host != "ok" {
		t.Fatalf("hosts = %+v, want only the host with cached data", overview.Hosts)
	}
	if overview.Totals.Hosts != 1 || overview.Totals.Info != 1 {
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
			"node-bad/security":  json.RawMessage(`{not json`),
			"node-null/security": json.RawMessage(`null`),
			"node-ok/security":   mustJSON(t, cachedState{Summary: Summary{Findings: 1, Critical: 1}}),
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
		if len(row.Warnings) != 1 || row.Warnings[0] != "malformed cached security entry" {
			t.Fatalf("hosts[%d].Warnings = %v, want the malformed warning", i, row.Warnings)
		}
		if row.Summary != (Summary{}) {
			t.Fatalf("hosts[%d].Summary = %+v, want zero", i, row.Summary)
		}
	}
	// Hosts counts every row, but the severity totals only sum valid summaries.
	wantTotals := Totals{Hosts: 3, WithFindings: 1, Findings: 1, Critical: 1}
	if overview.Totals != wantTotals {
		t.Fatalf("totals = %+v, want %+v", overview.Totals, wantTotals)
	}
}

func TestSnapshotSummaryIsAuthoritative(t *testing.T) {
	cache := &fakeCache{
		hosts: []hostcache.NodeRecord{{ID: "node-a", Name: "alpha"}},
		sections: map[string]json.RawMessage{
			"node-a/security": mustJSON(t, cachedState{
				Summary:  Summary{Findings: 5, Critical: 5},
				Findings: []Finding{{Severity: "critical", Title: "only one kept"}},
			}),
		},
	}
	overview, err := NewAPI(Options{Cache: cache}).Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if overview.Totals.Critical != 5 || overview.Totals.Findings != 5 {
		t.Fatalf("totals = %+v, want the summary counts (5), never a recount of findings", overview.Totals)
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
	if !strings.Contains(err.Error(), "read security section for node-a") || !strings.Contains(err.Error(), "disk I/O error") {
		t.Fatalf("error = %q, want host id and cause", err)
	}
}

func TestOverviewHandler(t *testing.T) {
	cache := &fakeCache{
		hosts: []hostcache.NodeRecord{{ID: "node-a", Name: "alpha"}},
		sections: map[string]json.RawMessage{
			"node-a/security": mustJSON(t, cachedState{Summary: Summary{Warning: 1, Findings: 1}}),
		},
	}
	mux := http.NewServeMux()
	NewAPI(Options{Cache: cache}).Register(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/security", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/security = %d: %s", rec.Code, rec.Body.String())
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
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/security", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/security = %d, want 405", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Method not allowed") {
		t.Fatalf("POST body = %s, want the method error", rec.Body.String())
	}
}

func TestOverviewHandlerStoreError(t *testing.T) {
	mux := http.NewServeMux()
	NewAPI(Options{Cache: &fakeCache{err: errors.New("database is locked")}}).Register(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/security", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET /api/security with a broken cache = %d, want 500", rec.Code)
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
			"node-name/security":  mustJSON(t, cachedState{}),
			"node-short/security": json.RawMessage(`{"extra":"ignored"}`),
			"node-id/security":    mustJSON(t, cachedState{}),
			"/security":           mustJSON(t, cachedState{}),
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
		if overview.Hosts[i].Findings == nil {
			t.Fatalf("hosts[%d].Findings is nil, want []", i)
		}
	}
}

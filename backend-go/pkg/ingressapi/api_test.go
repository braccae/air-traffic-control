package ingressapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/ingress"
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
	api := NewAPI(Options{Cache: &fakeCache{}})
	overview, err := api.Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if overview.Hosts == nil || overview.Certificates == nil || overview.Routes == nil || overview.Warnings == nil {
		t.Fatalf("empty overview must have non-nil slices: %+v", overview)
	}
	if len(overview.Hosts) != 0 || len(overview.Certificates) != 0 {
		t.Fatalf("empty overview = %+v", overview)
	}
}

func TestSnapshotMultiHostDedupeAndMalformed(t *testing.T) {
	notAfter := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	shared := ingress.Certificate{Fingerprint: "fp-shared", Path: "/etc/ssl/a.pem", NotAfter: notAfter}

	cache := &fakeCache{
		hosts: []hostcache.NodeRecord{
			{ID: "node-a", Name: "alpha"},
			{ID: "node-b", Name: "beta"},
			{ID: "node-c", Name: "gamma"},
		},
		sections: map[string]json.RawMessage{
			"node-a/ingress": mustJSON(t, ingress.Snapshot{
				Certificates: []ingress.Certificate{shared},
				Routes:       []ingress.Route{{Proxy: "nginx", Hosts: []string{"a.example.com"}}},
			}),
			"node-b/ingress": mustJSON(t, ingress.Snapshot{
				Certificates: []ingress.Certificate{shared},
				Routes:       []ingress.Route{{Proxy: "caddy", Hosts: []string{"b.example.com"}}},
				Warnings:     []string{"unreadable file"},
			}),
			"node-c/ingress": json.RawMessage(`{not json`),
		},
	}

	overview, err := NewAPI(Options{Cache: cache}).Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(overview.Hosts) != 3 {
		t.Fatalf("hosts = %+v, want 3 (malformed entry kept as a warning)", overview.Hosts)
	}
	if len(overview.Certificates) != 1 {
		t.Fatalf("certificates = %+v, want the shared certificate once", overview.Certificates)
	}
	merged := overview.Certificates[0]
	if len(merged.Hosts) != 2 || merged.Hosts[0] != "alpha" || merged.Hosts[1] != "beta" {
		t.Fatalf("merged hosts = %v, want [alpha beta]", merged.Hosts)
	}
	if len(overview.Routes) != 2 || overview.Routes[0].Node == "" || overview.Routes[1].Node == "" {
		t.Fatalf("routes = %+v, want both routes attributed to a node", overview.Routes)
	}
	joined := ""
	for _, w := range overview.Warnings {
		joined += w + "\n"
	}
	if !strings.Contains(joined, "gamma: malformed cached ingress entry") || !strings.Contains(joined, "beta: unreadable file") {
		t.Fatalf("warnings = %v", overview.Warnings)
	}
}

func TestOverviewHandler(t *testing.T) {
	cache := &fakeCache{
		hosts: []hostcache.NodeRecord{{ID: "node-a", Name: "alpha"}},
		sections: map[string]json.RawMessage{
			"node-a/ingress": mustJSON(t, ingress.Snapshot{Routes: []ingress.Route{{Proxy: "traefik"}}}),
		},
	}
	mux := http.NewServeMux()
	NewAPI(Options{Cache: cache}).Register(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/ingress", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ingress = %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Success      bool                  `json:"success"`
		Routes       []ingress.Route       `json:"routes"`
		Certificates []ingress.Certificate `json:"certificates"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !body.Success || len(body.Routes) != 1 || body.Certificates == nil {
		t.Fatalf("payload = %+v", body)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/ingress", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/ingress = %d, want 405", rec.Code)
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
	if !strings.Contains(err.Error(), "read ingress section for node-a") || !strings.Contains(err.Error(), "disk I/O error") {
		t.Fatalf("error = %q, want host id and cause", err)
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
			"node-empty/ingress": {},
			"node-ok/ingress":    mustJSON(t, ingress.Snapshot{Routes: []ingress.Route{{Proxy: "nginx"}}}),
		},
	}
	overview, err := NewAPI(Options{Cache: cache}).Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(overview.Hosts) != 1 || overview.Hosts[0].Host != "ok" {
		t.Fatalf("hosts = %+v, want only the host with cached data", overview.Hosts)
	}
	if len(overview.Warnings) != 0 {
		t.Fatalf("warnings = %v, want none for skipped hosts", overview.Warnings)
	}
}

func TestSnapshotUnknownHostNameFallback(t *testing.T) {
	cache := &fakeCache{
		hosts:    []hostcache.NodeRecord{{}},
		sections: map[string]json.RawMessage{"/ingress": mustJSON(t, ingress.Snapshot{})},
	}
	overview, err := NewAPI(Options{Cache: cache}).Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(overview.Hosts) != 1 || overview.Hosts[0].Host != "unknown" {
		t.Fatalf("hosts = %+v, want the unknown fallback", overview.Hosts)
	}
}

func TestSnapshotStoreError(t *testing.T) {
	api := NewAPI(Options{Cache: &fakeCache{err: errors.New("database is locked")}})
	if _, err := api.Snapshot(); err == nil {
		t.Fatal("Snapshot must surface a cache read error")
	}

	mux := http.NewServeMux()
	api.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/ingress", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET /api/ingress with a broken cache = %d, want 500", rec.Code)
	}
}

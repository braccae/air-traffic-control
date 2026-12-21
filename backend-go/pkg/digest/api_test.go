package digest

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/alertsapi"
	"air-traffic-control/backend/pkg/hostcache"
)

// fakeHistory is the read side of the alert history used by handler tests.
type fakeHistory struct {
	entries []alertsapi.HistoryEntry
	err     error
	limits  []int
}

func (f *fakeHistory) List(filter alertsapi.HistoryFilter) ([]alertsapi.HistoryEntry, error) {
	f.limits = append(f.limits, filter.Limit)
	if f.err != nil {
		return nil, f.err
	}
	return f.entries, nil
}

// digestEnvelope is the wire shape of every digest response.
type digestEnvelope struct {
	Success bool   `json:"success"`
	Error   string `json:"error"`
	Digest  Report `json:"digest"`
}

// newTestAPI opens an in-memory-equivalent SQLite store in a temp dir and an
// API pinned to testNow.
func newTestAPI(t *testing.T, history alertsapi.HistoryQuery) (*API, *hostcache.Store) {
	t.Helper()
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "digest.sqlite"))
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	api, err := NewAPI(store, history)
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	api.now = func() time.Time { return testNow }
	return api, store
}

// doRequest serves one request through a mux with the digest route mounted.
func doRequest(t *testing.T, api *API, method, target string) (*httptest.ResponseRecorder, digestEnvelope) {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, target, nil))

	var envelope digestEnvelope
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("decode %q: %v", rec.Body.String(), err)
		}
	}
	return rec, envelope
}

func TestNewAPIRequiresStore(t *testing.T) {
	if _, err := NewAPI(nil, nil); err == nil || !strings.Contains(err.Error(), "store") {
		t.Fatalf("NewAPI(nil) error = %v, want a store error", err)
	}
}

func TestHandleDigestMethodNotAllowed(t *testing.T) {
	api, _ := newTestAPI(t, nil)
	rec, envelope := doRequest(t, api, http.MethodPost, "/api/digest")

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
	if envelope.Success || envelope.Error != "Method not allowed" {
		t.Fatalf("envelope = %+v, want success false and the method error", envelope)
	}
}

func TestHandleDigestBadParameters(t *testing.T) {
	api, _ := newTestAPI(t, nil)
	targets := []string{
		"/api/digest?since=yesterday",
		"/api/digest?since=-24h",
		// Future relative to testNow: Build rejects Since > Now.
		"/api/digest?since=2026-01-09T00:00:00Z",
		"/api/digest?limit=0",
		"/api/digest?limit=101",
		"/api/digest?limit=abc",
	}
	for _, target := range targets {
		t.Run(target, func(t *testing.T) {
			rec, envelope := doRequest(t, api, http.MethodGet, target)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (%s)", rec.Code, rec.Body.String())
			}
			if envelope.Success || envelope.Error == "" {
				t.Fatalf("envelope = %+v, want success false with an error", envelope)
			}
		})
	}
}

func TestHandleDigestOK(t *testing.T) {
	history := &fakeHistory{entries: []alertsapi.HistoryEntry{
		{ID: 1, RecordedAt: at(testNow.Add(-time.Hour)), Transition: "fired", HostID: "h1", Hostname: "alpha", Severity: "critical", Kind: "k", Source: "s", Message: "m"},
	}}
	api, store := newTestAPI(t, history)
	if err := store.UpsertHost(hostcache.NodeRecord{ID: "h1", Name: "alpha", Status: "online"}); err != nil {
		t.Fatalf("UpsertHost: %v", err)
	}
	if err := store.SaveTask(hostcache.Task{
		ID: "t1", StartTime: testNow.In(time.Local).Format(taskStartLayout),
		Status: "running", Description: "d", NodeTarget: "alpha",
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	tests := []struct {
		name      string
		target    string
		wantSince time.Time
		wantLimit int
	}{
		{"defaults", "/api/digest", testNow.Add(-168 * time.Hour), 20},
		{"duration since", "/api/digest?since=24h", testNow.Add(-24 * time.Hour), 20},
		{"rfc3339 since", "/api/digest?since=2026-01-07T12:00:00Z", time.Date(2026, 1, 7, 12, 0, 0, 0, time.UTC), 20},
		{"limit minimum", "/api/digest?limit=1", testNow.Add(-168 * time.Hour), 1},
		{"limit maximum", "/api/digest?limit=100", testNow.Add(-168 * time.Hour), 100},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec, envelope := doRequest(t, api, http.MethodGet, tt.target)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
			}
			if !envelope.Success {
				t.Fatalf("success = false: %+v", envelope)
			}
			if envelope.Digest.Since != at(tt.wantSince) {
				t.Fatalf("since = %q, want %q", envelope.Digest.Since, at(tt.wantSince))
			}
			if envelope.Digest.MaxItems != tt.wantLimit {
				t.Fatalf("maxItems = %d, want %d", envelope.Digest.MaxItems, tt.wantLimit)
			}
			if envelope.Digest.GeneratedAt != at(testNow) {
				t.Fatalf("generatedAt = %q, want %q", envelope.Digest.GeneratedAt, at(testNow))
			}
			if envelope.Digest.Hosts.Total != 1 || envelope.Digest.Tasks.Running != 1 || envelope.Digest.Alerts.Fired != 1 {
				t.Fatalf("digest counts = %+v, want 1 host, 1 running task, 1 fired alert", envelope.Digest)
			}
		})
	}
	for _, limit := range history.limits {
		if limit != historyLimit {
			t.Fatalf("history listed with limit %d, want %d", limit, historyLimit)
		}
	}
}

func TestHandleDigestEmptyStores(t *testing.T) {
	api, _ := newTestAPI(t, nil)
	rec, envelope := doRequest(t, api, http.MethodGet, "/api/digest")

	if rec.Code != http.StatusOK || !envelope.Success {
		t.Fatalf("response = %d %+v, want 200 success", rec.Code, envelope)
	}
	digest := envelope.Digest
	if digest.Hosts.Total != 0 || digest.Tasks.Failed != 0 || digest.Alerts.Firing != 0 {
		t.Fatalf("empty digest counts = %+v", digest)
	}
	if len(digest.Alerts.BySeverity) != 4 {
		t.Fatalf("BySeverity = %v, want all four keys after JSON round-trip", digest.Alerts.BySeverity)
	}
	if digest.Alerts.Top == nil || digest.Attention == nil {
		t.Fatalf("empty digest slices are nil: %+v", digest)
	}
}

func TestHandleDigestClosedStore(t *testing.T) {
	api, store := newTestAPI(t, nil)
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	rec, envelope := doRequest(t, api, http.MethodGet, "/api/digest")

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (%s)", rec.Code, rec.Body.String())
	}
	if envelope.Success || !strings.Contains(envelope.Error, "closed") {
		t.Fatalf("envelope = %+v, want the store error", envelope)
	}
}

func TestHandleDigestHistoryError(t *testing.T) {
	api, _ := newTestAPI(t, &fakeHistory{err: errors.New("history broke")})
	rec, envelope := doRequest(t, api, http.MethodGet, "/api/digest")

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (%s)", rec.Code, rec.Body.String())
	}
	if envelope.Success || !strings.Contains(envelope.Error, "history broke") {
		t.Fatalf("envelope = %+v, want the history error", envelope)
	}
}

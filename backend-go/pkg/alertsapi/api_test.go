package alertsapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

type alertsResponseBody struct {
	Success  bool     `json:"success"`
	Alerts   []Alert  `json:"alerts"`
	Totals   Totals   `json:"totals"`
	Warnings []string `json:"warnings"`
	Error    string   `json:"error"`
}

func newTestAPI(t *testing.T) (*API, *hostcache.Store) {
	t.Helper()
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("open hostcache store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	api, err := NewAPI(Options{Store: store})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	return api, store
}

func getAlerts(t *testing.T, api *API) (*httptest.ResponseRecorder, alertsResponseBody) {
	t.Helper()
	return getAlertsQuery(t, api, "")
}

func getAlertsQuery(t *testing.T, api *API, query string) (*httptest.ResponseRecorder, alertsResponseBody) {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	target := "/api/alerts"
	if query != "" {
		target += "?" + query
	}
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	var body alertsResponseBody
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode response %q: %v", rec.Body.String(), err)
		}
	}
	return rec, body
}

func seedHost(t *testing.T, store *hostcache.Store, nodeJSON string) {
	t.Helper()
	if err := store.UpsertHost(hostcache.NodeRecord{NodeJSON: json.RawMessage(nodeJSON)}); err != nil {
		t.Fatalf("seed host: %v", err)
	}
}

func seedSection(t *testing.T, store *hostcache.Store, hostID, section string, raw json.RawMessage) {
	t.Helper()
	if err := store.UpsertHostSection(hostID, section, raw); err != nil {
		t.Fatalf("seed %s section for %s: %v", section, hostID, err)
	}
}

func TestNewAPIRequiresStore(t *testing.T) {
	if _, err := NewAPI(Options{}); err == nil {
		t.Fatal("expected an error for a nil store")
	}
}

func TestAlertsEmptyStore(t *testing.T) {
	api, _ := newTestAPI(t)

	rec, body := getAlerts(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/alerts = %d: %s", rec.Code, rec.Body.String())
	}
	if !body.Success {
		t.Fatalf("expected success, got %+v", body)
	}
	if len(body.Alerts) != 0 || len(body.Warnings) != 0 || body.Totals != (Totals{}) {
		t.Fatalf("empty-store payload = %+v", body)
	}
	// An empty snapshot must encode slices as [] rather than null.
	text := rec.Body.String()
	if !strings.Contains(text, `"alerts":[]`) || !strings.Contains(text, `"warnings":[]`) {
		t.Fatalf("empty payload has null lists: %s", text)
	}
	if !strings.Contains(text, `"totals":{"critical":0,"warning":0,"hosts":0}`) {
		t.Fatalf("empty totals = %s", text)
	}
}

func TestAlertsTwoHostsSortedAcrossSeverities(t *testing.T) {
	api, store := newTestAPI(t)

	// Seeded out of order: the response must sort critical first, then by
	// hostname, kind and source.
	seedHost(t, store, `{"id":"node-b","name":"beta","datacenter":"dc-2"}`)
	seedSection(t, store, "node-b", sectionStorage, storageJSON(t,
		findmntText(t, map[string]any{"target": "/data", "source": "/dev/sdb1", "size": "100G", "used": "91G"}),
		zpoolLine("tank", "100G", "96G")))
	seedSection(t, store, "node-b", sectionUPS, upsJSON(t, map[string]any{"name": "ups-b", "onBattery": true}))

	seedHost(t, store, `{"id":"node-a","name":"alpha","datacenter":"dc-1"}`)
	seedSection(t, store, "node-a", sectionUPS, upsJSON(t, map[string]any{"name": "ups-a", "lowBattery": true}))

	seedHost(t, store, `{"id":"node-c","name":"gamma"}`)
	seedSection(t, store, "node-c", sectionStorage, storageJSON(t,
		findmntText(t, map[string]any{"target": "/", "source": "/dev/sda1", "size": "100G", "used": "99G"}), ""))

	// Host without any cached section: skipped silently.
	seedHost(t, store, `{"id":"node-d","name":"delta"}`)

	rec, body := getAlerts(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/alerts = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Warnings) != 0 {
		t.Fatalf("warnings = %v, want none", body.Warnings)
	}

	got := make([]string, 0, len(body.Alerts))
	for _, alert := range body.Alerts {
		got = append(got, alert.Severity+"/"+alert.Kind+"/"+alert.Source+"@"+alert.Hostname)
	}
	want := []string{
		"critical/ups_low_battery/ups-a@alpha",
		"critical/pool_usage/tank@beta",
		"critical/disk_usage//@gamma",
		"warning/disk_usage//data@beta",
		"warning/ups_on_battery/ups-b@beta",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("alert order:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	if body.Totals != (Totals{Critical: 3, Warning: 2, Hosts: 3}) {
		t.Fatalf("totals = %+v", body.Totals)
	}
	if body.Alerts[0].Datacenter != "dc-1" {
		t.Fatalf("first alert datacenter = %q, want dc-1", body.Alerts[0].Datacenter)
	}
}

func TestAlertsHostWithoutSectionIsSkipped(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedSection(t, store, "node-b", sectionUPS, upsJSON(t, map[string]any{"name": "ups", "overloaded": true}))

	_, body := getAlerts(t, api)
	if len(body.Alerts) != 1 || body.Alerts[0].HostID != "node-b" {
		t.Fatalf("alerts = %+v, want only node-b", body.Alerts)
	}
	if len(body.Warnings) != 0 {
		t.Fatalf("warnings = %v, want none", body.Warnings)
	}
}

func TestAlertsReachCachedDisksSection(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha","datacenter":"dc-1"}`)
	seedSection(t, store, "node-a", sectionDisks, disksJSON(t,
		map[string]int{"passed": 0, "failed": 1, "unknown": 0},
		smartDisk("sda", "FAILED")))

	rec, body := getAlerts(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/alerts = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Warnings) != 0 {
		t.Fatalf("warnings = %v, want none", body.Warnings)
	}
	if len(body.Alerts) != 1 {
		t.Fatalf("alerts = %+v, want one SMART alert", body.Alerts)
	}
	alert := body.Alerts[0]
	if alert.Kind != KindSMARTHealth || alert.Severity != SeverityCritical || alert.Source != "sda" || alert.Hostname != "alpha" {
		t.Fatalf("alert = %+v, want a critical smart_health alert for sda on alpha", alert)
	}
	if body.Totals != (Totals{Critical: 1, Warning: 0, Hosts: 1}) {
		t.Fatalf("totals = %+v", body.Totals)
	}
}

func TestAlertsMalformedSectionIsPerHostWarning(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", sectionUPS, json.RawMessage(`{not json`))

	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedSection(t, store, "node-b", sectionUPS, upsJSON(t, map[string]any{"name": "ups", "onBattery": true}))

	rec, body := getAlerts(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/alerts = %d, want 200 even with malformed sections: %s", rec.Code, rec.Body.String())
	}
	if len(body.Alerts) != 1 || body.Alerts[0].Hostname != "beta" {
		t.Fatalf("alerts = %+v, want only beta", body.Alerts)
	}
	if len(body.Warnings) != 1 || !strings.HasPrefix(body.Warnings[0], "alpha: ") {
		t.Fatalf("warnings = %v, want one alpha warning", body.Warnings)
	}
	if !strings.Contains(body.Warnings[0], "ups section") {
		t.Fatalf("warning = %q, want it to name the ups section", body.Warnings[0])
	}
}

func TestAlertsMethodNotAllowed(t *testing.T) {
	api, _ := newTestAPI(t)

	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodPost, "/api/alerts", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/alerts = %d, want 405", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body["success"] != false || body["error"] == "" {
		t.Fatalf("error payload = %+v", body)
	}
}

func TestAlertsStoreErrorIsReported(t *testing.T) {
	api, store := newTestAPI(t)

	if err := store.SQLDB().Close(); err != nil {
		t.Fatalf("close store db: %v", err)
	}

	rec, _ := getAlerts(t, api)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET /api/alerts on closed store = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body["success"] != false || body["error"] == "" {
		t.Fatalf("error payload = %+v", body)
	}
}

func TestAlertsDeterministicAcrossRuns(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedSection(t, store, "node-b", sectionStorage, storageJSON(t,
		findmntText(t,
			map[string]any{"target": "/var", "size": "100G", "used": "94G"},
			map[string]any{"target": "/", "size": "100G", "used": "96G"}),
		zpoolLine("tank", "100G", "91G")+"\n"+zpoolLine("backup", "100G", "97G")))
	seedSection(t, store, "node-b", sectionUPS, upsJSON(t,
		map[string]any{"name": "ups-z", "onBattery": true},
		map[string]any{"name": "ups-a", "lowBattery": true}))

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", sectionUPS, json.RawMessage(`{broken`))

	first, err := api.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("first snapshot: %v", err)
	}
	second, err := api.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("second snapshot: %v", err)
	}
	firstJSON, err := json.Marshal(first)
	if err != nil {
		t.Fatalf("marshal first: %v", err)
	}
	secondJSON, err := json.Marshal(second)
	if err != nil {
		t.Fatalf("marshal second: %v", err)
	}
	if string(firstJSON) != string(secondJSON) {
		t.Fatalf("snapshots differ:\n%s\n%s", firstJSON, secondJSON)
	}

	// And through the wire twice, byte for byte.
	mux := http.NewServeMux()
	api.Register(mux)
	do := func() string {
		req := httptest.NewRequest(http.MethodGet, "/api/alerts", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Body.String()
	}
	if a, b := do(), do(); a != b {
		t.Fatalf("wire responses differ:\n%s\n%s", a, b)
	}
}

func TestSnapshotHonorsCancelledContext(t *testing.T) {
	api, _ := newTestAPI(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := api.Snapshot(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Snapshot(cancelled) error = %v, want context.Canceled", err)
	}

	// The handler reports a cancelled request as a JSON error, never a panic.
	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodGet, "/api/alerts", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET /api/alerts with cancelled context = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body["success"] != false || body["error"] == "" {
		t.Fatalf("error payload = %+v", body)
	}
}

// seedUsageHost seeds one host whose mount is at mountUsed% and whose pool is
// at poolAllocated%, both out of 100G.
func seedUsageHost(t *testing.T, store *hostcache.Store, mountUsed, poolAllocated string) {
	t.Helper()
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", sectionStorage, storageJSON(t,
		findmntText(t, map[string]any{"target": "/", "source": "/dev/sda1", "size": "100G", "used": mountUsed}),
		zpoolLine("tank", "100G", poolAllocated)))
}

func TestAlertsThresholdQueryOverrides(t *testing.T) {
	cases := []struct {
		name  string
		query string
		want  []string
	}{
		{
			name: "no parameters keeps defaults",
			want: []string{"warning/disk_usage//", "warning/pool_usage/tank"},
		},
		{
			name:  "disk_warn alone",
			query: "disk_warn=93",
			want:  []string{"warning/pool_usage/tank"},
		},
		{
			name:  "disk_crit alone",
			query: "disk_crit=91",
			want:  []string{"critical/disk_usage//", "warning/pool_usage/tank"},
		},
		{
			name:  "pool_warn alone",
			query: "pool_warn=93",
			want:  []string{"warning/disk_usage//"},
		},
		{
			name:  "pool_crit alone",
			query: "pool_crit=91",
			want:  []string{"critical/pool_usage/tank", "warning/disk_usage//"},
		},
		{
			name:  "all four together",
			query: "disk_warn=93&disk_crit=94&pool_warn=50&pool_crit=60",
			want:  []string{"critical/pool_usage/tank"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api, store := newTestAPI(t)
			seedUsageHost(t, store, "92G", "92G")

			rec, body := getAlertsQuery(t, api, tc.query)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/alerts?%s = %d: %s", tc.query, rec.Code, rec.Body.String())
			}
			if got := strings.Join(alertKeys(body.Alerts), " "); got != strings.Join(tc.want, " ") {
				t.Fatalf("GET /api/alerts?%s alerts = %q, want %q", tc.query, got, strings.Join(tc.want, " "))
			}
		})
	}
}

func TestAlertsRejectsInvalidThresholdsBeforeStore(t *testing.T) {
	api, store := newTestAPI(t)
	// With the store closed, any query that reached it would be a 500. A 400
	// therefore proves the handler validated before touching the store.
	if err := store.SQLDB().Close(); err != nil {
		t.Fatalf("close store db: %v", err)
	}

	for _, query := range []string{
		"disk_warn=abc",
		"disk_crit=abc",
		"disk_crit=-1",
		"disk_crit=0",
		"disk_crit=200",
		"pool_warn=101",
		"disk_warn=95",
		"pool_crit=NaN",
		"pool_warn=999999999999999999999999",
		"cpu_warn=0",
		"cpu_crit=151",
		"cpu_warn=hot",
		"cpu_warn=95&cpu_crit=95",
	} {
		t.Run(query, func(t *testing.T) {
			rec, _ := getAlertsQuery(t, api, query)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("GET /api/alerts?%s = %d, want 400: %s", query, rec.Code, rec.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode error body: %v", err)
			}
			if body["success"] != false || body["error"] == "" {
				t.Fatalf("error payload = %+v", body)
			}
		})
	}
}

// TestRequestThresholdResolverNeverReturnsInvalidThresholds is the regression
// test for a host override inverting a queried pair: every resolved set must
// pass Validate, and a host whose stored overrides conflict with the query
// resolves to the global+query set.
func TestRequestThresholdResolverNeverReturnsInvalidThresholds(t *testing.T) {
	settings := &fakeSettings{values: map[string]any{
		// A low global disk warning and a wide global pool critical keep the
		// queried values valid on their own, so the fallback is reachable.
		"disk_warn": 40.0,
		"pool_crit": 100.0,
		hostThresholdsField: map[string]any{
			"disk-conflict":  map[string]any{"disk_warn": 99.0, "disk_crit": 100.0},
			"pool-conflict":  map[string]any{"pool_warn": 80.0, "pool_crit": 90.0},
			"cpu-override":   map[string]any{"cpu_warn": 80.0, "cpu_crit": 95.0},
			"stored-invalid": map[string]any{"disk_warn": 99.0},
		},
	}}
	api := newSettingsAPI(t, settings)

	cases := []struct {
		name  string
		query url.Values
		host  string
		want  Thresholds
	}{
		{
			// Stored 99/100 would invert to 99/50.
			name:  "conflicting disk override falls back",
			query: url.Values{"disk_crit": {"50"}},
			host:  "disk-conflict",
			want:  Thresholds{DiskWarning: 40, DiskCritical: 50, PoolWarning: 90, PoolCritical: 100, CPUWarning: 85, CPUCritical: 95},
		},
		{
			// Stored 80/90 would invert to 99/90.
			name:  "conflicting pool override falls back",
			query: url.Values{"pool_warn": {"99"}},
			host:  "pool-conflict",
			want:  Thresholds{DiskWarning: 40, DiskCritical: 95, PoolWarning: 99, PoolCritical: 100, CPUWarning: 85, CPUCritical: 95},
		},
		{
			// A different pair keeps the host's override and takes only the
			// queried disk value.
			name:  "unrelated query keeps the host override",
			query: url.Values{"disk_crit": {"70"}},
			host:  "cpu-override",
			want:  Thresholds{DiskWarning: 40, DiskCritical: 70, PoolWarning: 90, PoolCritical: 100, CPUWarning: 80, CPUCritical: 95},
		},
		{
			name:  "no host override uses global plus query",
			query: url.Values{"disk_crit": {"70"}},
			host:  "other-host",
			want:  Thresholds{DiskWarning: 40, DiskCritical: 70, PoolWarning: 90, PoolCritical: 100, CPUWarning: 85, CPUCritical: 95},
		},
		{
			// The stored 99/95 pair is invalid on its own and is dropped on
			// load, so the host behaves like one without an override.
			name:  "stored invalid override resolves to base",
			query: url.Values{"disk_crit": {"70"}},
			host:  "stored-invalid",
			want:  Thresholds{DiskWarning: 40, DiskCritical: 70, PoolWarning: 90, PoolCritical: 100, CPUWarning: 85, CPUCritical: 95},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resolve, err := api.requestThresholdResolver(tc.query)
			if err != nil {
				t.Fatalf("requestThresholdResolver(%v): %v", tc.query, err)
			}
			got := resolve(tc.host)
			if err := got.Validate(); err != nil {
				t.Fatalf("resolved %+v is invalid: %v", got, err)
			}
			if got != tc.want {
				t.Fatalf("resolved = %+v, want %+v", got, tc.want)
			}
		})
	}

	// A malformed query is still rejected before any host is resolved.
	for _, query := range []string{"disk_crit=abc", "disk_crit=0", "disk_crit=200"} {
		t.Run("rejects "+query, func(t *testing.T) {
			values, err := url.ParseQuery(query)
			if err != nil {
				t.Fatalf("parse %q: %v", query, err)
			}
			if _, err := api.requestThresholdResolver(values); err == nil {
				t.Fatalf("requestThresholdResolver(%q) = nil error, want a rejection", query)
			}
		})
	}
}

// fakeHistory is a controllable HistoryQuery for the history endpoint tests.
type fakeHistory struct {
	entries []HistoryEntry
	err     error
	calls   int
	limit   int
}

func (f *fakeHistory) List(limit int) ([]HistoryEntry, error) {
	f.calls++
	f.limit = limit
	return f.entries, f.err
}

type historyResponseBody struct {
	Success bool           `json:"success"`
	Entries []HistoryEntry `json:"entries"`
	Error   string         `json:"error"`
}

func getHistory(t *testing.T, history HistoryQuery, method, target string) (*httptest.ResponseRecorder, historyResponseBody) {
	t.Helper()
	api, _ := newTestAPI(t)
	api.history = history
	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(method, target, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	var body historyResponseBody
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec, body
}

func TestAlertHistoryEndpoint(t *testing.T) {
	entry := HistoryEntry{ID: 2, Transition: TransitionFired, HostID: "h1", Severity: "critical"}

	cases := []struct {
		name       string
		history    HistoryQuery
		method     string
		target     string
		wantStatus int
		wantCalls  int
		wantLimit  int
		wantBody   string
	}{
		{
			name: "nil store is unavailable", target: "/api/alerts/history",
			wantStatus: http.StatusServiceUnavailable, wantBody: "history store unavailable",
		},
		{
			name: "default limit", history: &fakeHistory{entries: []HistoryEntry{entry}},
			target: "/api/alerts/history", wantStatus: http.StatusOK,
			wantCalls: 1, wantLimit: 50, wantBody: `"entries":[`,
		},
		{
			name: "explicit limit", history: &fakeHistory{entries: []HistoryEntry{entry}},
			target: "/api/alerts/history?limit=2", wantStatus: http.StatusOK,
			wantCalls: 1, wantLimit: 2,
		},
		{
			name: "limit is clamped", history: &fakeHistory{},
			target: "/api/alerts/history?limit=1000", wantStatus: http.StatusOK,
			wantCalls: 1, wantLimit: 500, wantBody: `"entries":[]`,
		},
		{
			name: "non-integer limit", history: &fakeHistory{},
			target: "/api/alerts/history?limit=abc", wantStatus: http.StatusBadRequest,
			wantBody: "not an integer",
		},
		{
			name: "zero limit", history: &fakeHistory{},
			target: "/api/alerts/history?limit=0", wantStatus: http.StatusBadRequest,
			wantBody: "at least 1",
		},
		{
			name: "negative limit", history: &fakeHistory{},
			target: "/api/alerts/history?limit=-3", wantStatus: http.StatusBadRequest,
			wantBody: "at least 1",
		},
		{
			name: "nil entries encode as a list", history: &fakeHistory{},
			target: "/api/alerts/history", wantStatus: http.StatusOK,
			wantCalls: 1, wantLimit: 50, wantBody: `"entries":[]`,
		},
		{
			name: "store error", history: &fakeHistory{err: errors.New("history exploded")},
			target: "/api/alerts/history", wantStatus: http.StatusInternalServerError,
			wantCalls: 1, wantLimit: 50, wantBody: "history exploded",
		},
		{
			name: "non-GET", history: &fakeHistory{},
			method: http.MethodPost, target: "/api/alerts/history",
			wantStatus: http.StatusMethodNotAllowed, wantBody: "Method not allowed",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			method := tc.method
			if method == "" {
				method = http.MethodGet
			}
			rec, body := getHistory(t, tc.history, method, tc.target)
			if rec.Code != tc.wantStatus {
				t.Fatalf("%s %s = %d, want %d: %s", method, tc.target, rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantBody != "" && !strings.Contains(rec.Body.String(), tc.wantBody) {
				t.Fatalf("body %q does not contain %q", rec.Body.String(), tc.wantBody)
			}
			if tc.wantStatus == http.StatusOK && !body.Success {
				t.Fatalf("success = false: %s", rec.Body.String())
			}
			if tc.wantStatus != http.StatusOK && body.Error == "" {
				t.Fatalf("error payload = %+v, want an error message", body)
			}
			if fake, ok := tc.history.(*fakeHistory); ok {
				if fake.calls != tc.wantCalls {
					t.Fatalf("store called %d times, want %d", fake.calls, tc.wantCalls)
				}
				if tc.wantCalls > 0 && fake.limit != tc.wantLimit {
					t.Fatalf("store asked for limit %d, want %d", fake.limit, tc.wantLimit)
				}
			}
		})
	}
}

func TestAlertsReachCachedMDRAIDSection(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha","datacenter":"dc-1"}`)
	seedSection(t, store, "node-a", sectionMDRAID, mdraidSection(
		`{"name":"md0","state":["active"],"raidDevices":2,"workingDevices":1,"degraded":true}`,
		`{"name":"md1","state":["inactive"],"raidDevices":2,"workingDevices":0,"degraded":true}`))

	rec, body := getAlerts(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/alerts = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Warnings) != 0 {
		t.Fatalf("warnings = %v, want none", body.Warnings)
	}
	got := strings.Join(alertKeys(body.Alerts), " ")
	want := "critical/mdraid_failed/md1 warning/mdraid_degraded/md0"
	if got != want {
		t.Fatalf("alerts = %q, want %q", got, want)
	}
	if body.Totals != (Totals{Critical: 1, Warning: 1, Hosts: 1}) {
		t.Fatalf("totals = %+v", body.Totals)
	}
}

// TestSnapshotMarksBothSilencedAndAcknowledged pins that an alert matching a
// silence and an acknowledgment carries both flags, while an alert matching
// neither stays unmuted.
func TestSnapshotMarksBothSilencedAndAcknowledged(t *testing.T) {
	until := testNow.Add(time.Hour)
	settings := &fakeSettings{values: map[string]any{
		silenceSettingsKey:        []Silence{storedSilence(KindDiskUsage, "", until, "")},
		acknowledgmentSettingsKey: []Acknowledgment{storedAcknowledgment(KindDiskUsage, "node-a", "/", until, "")},
	}}
	api, store := newSnapshotAPI(t, settings)
	api.now = func() time.Time { return testNow }
	seedUsageHost(t, store, "99G", "99G")

	result, err := api.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(result.Alerts) != 2 {
		t.Fatalf("alerts = %+v, want the disk and pool alerts", result.Alerts)
	}
	var disk *Alert
	for i := range result.Alerts {
		if result.Alerts[i].Kind == KindDiskUsage {
			disk = &result.Alerts[i]
			continue
		}
		if result.Alerts[i].Silenced || result.Alerts[i].Acknowledged || result.Alerts[i].Muted() {
			t.Fatalf("%s alert = %+v, want no mute", result.Alerts[i].Kind, result.Alerts[i])
		}
	}
	if disk == nil || !disk.Silenced || !disk.Acknowledged || !disk.Muted() {
		t.Fatalf("disk alert = %+v, want both mute flags", disk)
	}
	encoded, err := json.Marshal(*disk)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, field := range []string{`"silenced":true`, `"acknowledged":true`} {
		if !strings.Contains(string(encoded), field) {
			t.Fatalf("%s misses %s", encoded, field)
		}
	}
}

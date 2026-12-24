package incidentapi

import (
	"context"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/alertsapi"
	"air-traffic-control/backend/pkg/ansqueue"
	"air-traffic-control/backend/pkg/auditapi"
	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/maintenance"
)

type fakeHosts struct {
	hosts []hostcache.NodeRecord
	err   error
}

func (f *fakeHosts) GetAllHosts() ([]hostcache.NodeRecord, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.hosts, nil
}

type fakeAlerts struct {
	entries []alertsapi.HistoryEntry
	err     error
}

func (f *fakeAlerts) List(alertsapi.HistoryFilter) ([]alertsapi.HistoryEntry, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.entries, nil
}

type fakeExecs struct {
	records []ansqueue.ExecutionRecord
	err     error
}

func (f *fakeExecs) ListExecutions(int) ([]ansqueue.ExecutionRecord, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.records, nil
}

type fakeAudits struct {
	entries []auditapi.Entry
	err     error
}

func (f *fakeAudits) List(auditapi.Query) ([]auditapi.Entry, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.entries, nil
}

type fakeSettings struct {
	data map[string]map[string]any
	err  error
}

func (f *fakeSettings) Load(pageID string) (map[string]any, error) {
	if f.err != nil {
		return nil, f.err
	}
	if v, ok := f.data[pageID]; ok {
		return v, nil
	}
	return map[string]any{}, nil
}

func (f *fakeSettings) Save(pageID string, values map[string]any) error {
	if f.data == nil {
		f.data = map[string]map[string]any{}
	}
	f.data[pageID] = values
	return nil
}

func serveMux(api *API, req *http.Request) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	api.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestAPIRoutesHappyPathAndByID(t *testing.T) {
	t0 := testNow.Add(-45 * time.Minute)
	api := NewAPI(APIOptions{
		Hosts: &fakeHosts{hosts: []hostcache.NodeRecord{{ID: "h1", Name: "alpha", Group: "lab"}}},
		Alerts: &fakeAlerts{entries: []alertsapi.HistoryEntry{
			{ID: 1, RecordedAt: ts(t0), Transition: "fired", HostID: "h1", Hostname: "alpha", Severity: "critical", Kind: "disk_high", Source: "/", Message: "Disk 98%"},
		}},
		Executions: &fakeExecs{records: []ansqueue.ExecutionRecord{
			{ID: 2, TaskID: "t1", Title: "Prune logs", TargetNode: "alpha", Success: true, FinishedAt: t0.Add(5 * time.Minute).UnixMilli()},
		}},
		Audits: &fakeAudits{entries: []auditapi.Entry{
			{ID: 3, Timestamp: ts(t0.Add(10 * time.Minute)), Actor: "ops", Method: "POST", Path: "/api/nodes/h1/restart", Status: 200},
		}},
		Maintenance: &fakeSettings{data: map[string]map[string]any{
			"maintenance": {
				"windows": []maintenance.Window{
					{ID: "mw1", HostID: "h1", StartsAt: t0.Add(-5 * time.Minute), EndsAt: testNow.Add(time.Hour), Reason: "disk work"},
				},
			},
		}},
		Now: func() time.Time { return testNow },
	})

	// GET /api/incidents
	rec := serveMux(api, httptest.NewRequest(http.MethodGet, "/api/incidents?since=24h&status=open&severity=critical&hostId=h1&limit=10", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/incidents status=%d body=%s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Success     bool           `json:"success"`
		GeneratedAt string         `json:"generatedAt"`
		Since       string         `json:"since"`
		Incidents   []Incident     `json:"incidents"`
		Totals      IncidentTotals `json:"totals"`
		Warnings    []string       `json:"warnings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode incidents: %v", err)
	}
	if !listResp.Success || len(listResp.Incidents) != 1 || listResp.Totals.Open != 1 || len(listResp.Warnings) != 0 {
		t.Fatalf("unexpected incidents resp: %+v", listResp)
	}
	incID := listResp.Incidents[0].ID
	if listResp.Incidents[0].EventCount != 4 {
		t.Fatalf("eventCount = %d, want 4", listResp.Incidents[0].EventCount)
	}

	// GET /api/incidents/{id}
	recByID := serveMux(api, httptest.NewRequest(http.MethodGet, "/api/incidents/"+incID+"?since=24h", nil))
	if recByID.Code != http.StatusOK {
		t.Fatalf("GET /api/incidents/%s status=%d body=%s", incID, recByID.Code, recByID.Body.String())
	}
	var detailResp struct {
		Success  bool     `json:"success"`
		Incident Incident `json:"incident"`
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal(recByID.Body.Bytes(), &detailResp); err != nil {
		t.Fatalf("decode incident detail: %v", err)
	}
	if !detailResp.Success || detailResp.Incident.ID != incID || detailResp.Warnings == nil {
		t.Fatalf("unexpected detail resp: %+v", detailResp)
	}

	// GET /api/notifications with RFC3339 since and kind filter
	recNotif := serveMux(api, httptest.NewRequest(http.MethodGet, "/api/notifications?since="+ts(testNow.Add(-24*time.Hour))+"&limit=20&hostId=h1", nil))
	if recNotif.Code != http.StatusOK {
		t.Fatalf("GET /api/notifications status=%d body=%s", recNotif.Code, recNotif.Body.String())
	}
	var notifResp struct {
		Success       bool               `json:"success"`
		Notifications []TimelineEvent    `json:"notifications"`
		Totals        NotificationTotals `json:"totals"`
		Warnings      []string           `json:"warnings"`
	}
	if err := json.Unmarshal(recNotif.Body.Bytes(), &notifResp); err != nil {
		t.Fatalf("decode notifications: %v", err)
	}
	if !notifResp.Success || len(notifResp.Notifications) != 4 || notifResp.Totals.OpenIncidents != 1 {
		t.Fatalf("unexpected notifications resp: %+v", notifResp)
	}

	// Default clock and nil mux guard.
	defaultAPI := NewAPI(APIOptions{})
	defaultAPI.Register(nil)
	var nilAPI *API
	nilAPI.Register(http.NewServeMux())
	recDefault := serveMux(defaultAPI, httptest.NewRequest(http.MethodGet, "/api/notifications?kind=alert&severity=info", nil))
	if recDefault.Code != http.StatusOK {
		t.Fatalf("defaultAPI status=%d, want 200", recDefault.Code)
	}
}

func TestAPIMethodsNotAllowedAndNotFound(t *testing.T) {
	api := NewAPI(APIOptions{Now: func() time.Time { return testNow }})

	for _, path := range []string{"/api/incidents", "/api/incidents/abc123", "/api/notifications"} {
		rec := serveMux(api, httptest.NewRequest(http.MethodPost, path, nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST %s status=%d, want 405", path, rec.Code)
		}
		if rec.Header().Get("Allow") != http.MethodGet {
			t.Fatalf("POST %s Allow=%q, want GET", path, rec.Header().Get("Allow"))
		}
	}

	for _, path := range []string{"/api/incidents/", "/api/incidents/unknown", "/api/incidents/a/b"} {
		rec := serveMux(api, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s status=%d body=%s, want 404", path, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "incident not found") {
			t.Fatalf("GET %s body=%s, want incident not found", path, rec.Body.String())
		}
	}
}

func TestAPIValidationErrorsDoNotEchoUntrustedInput(t *testing.T) {
	api := NewAPI(APIOptions{Now: func() time.Time { return testNow }})
	sentinel := "UNTRUSTED_PAYLOAD_MARKER"

	cases := []struct {
		target    string
		paramName string
	}{
		{"/api/incidents?since=" + sentinel, "since"},
		{"/api/incidents?since=-1h", "since"},
		{"/api/incidents?since=2026-04-16T00:00:00Z", "since"},
		{"/api/incidents?limit=" + sentinel, "limit"},
		{"/api/incidents?limit=0", "limit"},
		{"/api/incidents?limit=201", "limit"},
		{"/api/incidents?status=" + sentinel, "status"},
		{"/api/incidents?severity=" + sentinel, "severity"},
		{"/api/incidents/abc?since=" + sentinel, "since"},
		{"/api/notifications?since=" + sentinel, "since"},
		{"/api/notifications?limit=" + sentinel, "limit"},
		{"/api/notifications?kind=" + sentinel, "kind"},
		{"/api/notifications?severity=" + sentinel, "severity"},
	}

	for _, tc := range cases {
		t.Run(tc.target, func(t *testing.T) {
			rec := serveMux(api, httptest.NewRequest(http.MethodGet, tc.target, nil))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s, want 400", rec.Code, rec.Body.String())
			}
			var body struct {
				Success bool   `json:"success"`
				Error   string `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode error body: %v", err)
			}
			if body.Success || !strings.Contains(body.Error, tc.paramName) {
				t.Fatalf("error=%q, want it to name %q", body.Error, tc.paramName)
			}
			if strings.Contains(body.Error, sentinel) {
				t.Fatalf("error=%q echoed untrusted input %q", body.Error, sentinel)
			}
		})
	}
}

func TestAPIPartialStoreFailuresAndNilStores(t *testing.T) {
	t.Run("NilOptionalStores", func(t *testing.T) {
		api := NewAPI(APIOptions{Now: func() time.Time { return testNow }})
		rec := serveMux(api, httptest.NewRequest(http.MethodGet, "/api/incidents", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s, want 200", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "null") {
			t.Fatalf("response contains null slice: %s", rec.Body.String())
		}
	})

	t.Run("PartialStoreFailuresProduceWarnings", func(t *testing.T) {
		api := NewAPI(APIOptions{
			Hosts: &fakeHosts{err: errors.New("hosts down")},
			Alerts: &fakeAlerts{entries: []alertsapi.HistoryEntry{
				{ID: 1, RecordedAt: ts(testNow.Add(-10 * time.Minute)), Transition: "fired", HostID: "h1", Hostname: "alpha", Severity: "warning", Kind: "cpu", Source: "cpu", Message: "High CPU"},
			}},
			Executions:  &fakeExecs{err: errors.New("queue down")},
			Audits:      &fakeAudits{err: errors.New("audit down")},
			Maintenance: &fakeSettings{err: errors.New("settings down")},
			Now:         func() time.Time { return testNow },
		})

		rec := serveMux(api, httptest.NewRequest(http.MethodGet, "/api/incidents", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s, want 200", rec.Code, rec.Body.String())
		}
		var resp struct {
			Success   bool       `json:"success"`
			Incidents []Incident `json:"incidents"`
			Warnings  []string   `json:"warnings"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if !resp.Success || len(resp.Incidents) != 1 || len(resp.Warnings) != 4 {
			t.Fatalf("got %d incidents and %d warnings (%v), want 1 incident and 4 warnings", len(resp.Incidents), len(resp.Warnings), resp.Warnings)
		}
	})

	t.Run("AlertsFailureStillServesOtherSources", func(t *testing.T) {
		api := NewAPI(APIOptions{
			Alerts: &fakeAlerts{err: errors.New("alerts broken")},
			Audits: &fakeAudits{entries: []auditapi.Entry{
				{ID: 1, Timestamp: ts(testNow.Add(-5 * time.Minute)), Actor: "ops", Method: "POST", Path: "/api/queue/execute", Status: 200},
			}},
			Now: func() time.Time { return testNow },
		})
		rec := serveMux(api, httptest.NewRequest(http.MethodGet, "/api/notifications", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s, want 200", rec.Code, rec.Body.String())
		}
		var resp struct {
			Notifications []TimelineEvent `json:"notifications"`
			Warnings      []string        `json:"warnings"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(resp.Notifications) != 1 || len(resp.Warnings) != 1 || !strings.Contains(resp.Warnings[0], "alerts:") {
			t.Fatalf("resp = %+v, want 1 notification and 1 alerts warning", resp)
		}
	})
}

func TestAPIContextTimeoutReturns504(t *testing.T) {
	api := NewAPI(APIOptions{
		Hosts: &fakeHosts{hosts: []hostcache.NodeRecord{{ID: "h1"}}},
		Now:   func() time.Time { return testNow },
	})

	for _, path := range []string{"/api/incidents", "/api/incidents/abc123", "/api/notifications"} {
		t.Run("Canceled_"+path, func(t *testing.T) {
			ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			defer cancel()
			req := httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
			rec := serveMux(api, req)
			if rec.Code != http.StatusGatewayTimeout {
				t.Fatalf("GET %s status=%d body=%s, want 504", path, rec.Code, rec.Body.String())
			}
		})
	}

	// Also verify a store returning context.DeadlineExceeded triggers 504 rather than a warning.
	deadlineAPI := NewAPI(APIOptions{
		Alerts: &fakeAlerts{err: context.DeadlineExceeded},
		Now:    func() time.Time { return testNow },
	})
	rec := serveMux(deadlineAPI, httptest.NewRequest(http.MethodGet, "/api/incidents", nil))
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("store DeadlineExceeded status=%d body=%s, want 504", rec.Code, rec.Body.String())
	}
}

func TestAPISQLiteIntegration(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")

	hcStore, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	t.Cleanup(func() { _ = hcStore.Close() })

	alertStore, err := alertsapi.OpenHistoryStore(dbPath)
	if err != nil {
		t.Fatalf("OpenHistoryStore: %v", err)
	}
	t.Cleanup(func() { _ = alertStore.Close() })

	queueStore := ansqueue.New(hcStore.SQLDB())
	if err := queueStore.Err(); err != nil {
		t.Fatalf("ansqueue.New: %v", err)
	}

	auditStore, err := auditapi.OpenAuditStore(dbPath)
	if err != nil {
		t.Fatalf("OpenAuditStore: %v", err)
	}
	t.Cleanup(func() { _ = auditStore.Close() })

	t0 := testNow.Add(-30 * time.Minute)
	if err := hcStore.UpsertHost(hostcache.NodeRecord{
		ID: "node-1", Name: "proxmox-01", ShortName: "pve1", Group: "rack-a",
		IP: "192.168.10.5", TailscaleIP: "100.64.10.5", Status: "online",
	}); err != nil {
		t.Fatalf("UpsertHost: %v", err)
	}
	if err := alertStore.Record([]alertsapi.HistoryEntry{
		{RecordedAt: ts(t0), Transition: alertsapi.TransitionFired, HostID: "node-1", Hostname: "proxmox-01", Datacenter: "rack-a", Severity: "critical", Kind: "zfs_degraded", Source: "tank", Message: "Pool tank DEGRADED"},
	}); err != nil {
		t.Fatalf("alertStore.Record: %v", err)
	}
	if _, err := queueStore.RecordExecution(ansqueue.ExecutionRecord{
		TaskID: "task-zfs", Title: "Run zpool status", TargetNode: "proxmox-01", TargetHost: "192.168.10.5",
		Category: "storage", Actor: "admin", Success: true, StartedAt: t0.Add(4 * time.Minute).UnixMilli(), FinishedAt: t0.Add(5 * time.Minute).UnixMilli(),
	}); err != nil {
		t.Fatalf("queueStore.RecordExecution: %v", err)
	}
	if err := auditStore.Record(auditapi.Entry{
		Timestamp: ts(t0.Add(6 * time.Minute)), Actor: "admin", Role: "admin", Method: "POST", Path: "/api/nodes/node-1/storage/scrub", Status: 200,
	}); err != nil {
		t.Fatalf("auditStore.Record: %v", err)
	}

	api := NewAPI(APIOptions{
		Hosts:      hcStore,
		Alerts:     alertStore,
		Executions: queueStore,
		Audits:     auditStore,
		Now:        func() time.Time { return testNow },
	})

	rec := serveMux(api, httptest.NewRequest(http.MethodGet, "/api/incidents?since=24h", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/incidents status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Success   bool           `json:"success"`
		Incidents []Incident     `json:"incidents"`
		Totals    IncidentTotals `json:"totals"`
		Warnings  []string       `json:"warnings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !resp.Success || len(resp.Warnings) != 0 || len(resp.Incidents) != 1 {
		t.Fatalf("unexpected integration resp: %+v", resp)
	}
	inc := resp.Incidents[0]
	if inc.EventCount != 3 || inc.Severity != SeverityCritical || inc.HostID != "node-1" {
		t.Fatalf("incident = %+v, want 3 correlated events (alert + exec + audit) for node-1", inc)
	}

	// Verify /api/incidents/{id} and /api/notifications against the same live SQLite stores.
	recDetail := serveMux(api, httptest.NewRequest(http.MethodGet, "/api/incidents/"+inc.ID, nil))
	if recDetail.Code != http.StatusOK {
		t.Fatalf("GET /api/incidents/%s status=%d body=%s", inc.ID, recDetail.Code, recDetail.Body.String())
	}
	recNotif := serveMux(api, httptest.NewRequest(http.MethodGet, "/api/notifications?since=24h", nil))
	if recNotif.Code != http.StatusOK {
		t.Fatalf("GET /api/notifications status=%d body=%s", recNotif.Code, recNotif.Body.String())
	}
}

func TestPackageImportGuard(t *testing.T) {
	forbidden := map[string]bool{
		"os/exec":                             true,
		"net":                                 true,
		"air-traffic-control/backend/pkg/ssh": true,
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("ParseFile(%s): %v", name, err)
		}
		checked++
		for _, imp := range file.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if forbidden[path] {
				t.Errorf("%s imports forbidden package %q", name, path)
			}
		}
	}
	if checked == 0 {
		t.Fatal("import guard checked 0 Go files")
	}
}

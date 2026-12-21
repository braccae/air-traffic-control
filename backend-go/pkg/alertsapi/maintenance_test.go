package alertsapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/maintenance"
)

// maintenanceWindowsField is the maintenance settings page field pkg/maintenance
// reads. The in-memory fake ignores the page name, so only the field matters.
const maintenanceWindowsField = "windows"

// maintenanceStore seeds a fake settings store with stored maintenance windows.
func maintenanceStore(windows []maintenance.Window) *fakeSettings {
	return &fakeSettings{values: map[string]any{maintenanceWindowsField: windows}}
}

// newMaintenanceAPI opens a host cache and the alerts API with both the alert
// settings and the maintenance windows store, so a test exercises the same
// Options wiring the daemon uses.
func newMaintenanceAPI(t *testing.T, settings Settings, maintenanceSettings maintenance.Settings) (*API, *hostcache.Store) {
	t.Helper()
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	api, err := NewAPI(Options{Store: store, Settings: settings, Maintenance: maintenanceSettings})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	return api, store
}

// seedAlertHost seeds one host whose single / mount is used of 100G, so it
// emits exactly one disk usage alert.
func seedAlertHost(t *testing.T, store *hostcache.Store, hostID, name, used string) {
	t.Helper()
	seedHost(t, store, fmt.Sprintf(`{"id":%q,"name":%q}`, hostID, name))
	seedSection(t, store, hostID, sectionStorage, storageJSON(t,
		findmntText(t, map[string]any{"target": "/", "source": "/dev/sda1", "size": "100G", "used": used}), ""))
}

// coveringWindow is one window covering the host at testNow.
func coveringWindow(hostID string) maintenance.Window {
	return maintenance.Window{HostID: hostID, StartsAt: testNow.Add(-time.Hour), EndsAt: testNow.Add(time.Hour)}
}

// TestSnapshotMaintainedHostAlertsAreMuted pins that a window covering host A
// marks every one of its alerts maintained (hence muted) while host B stays
// untouched, and that the maintained alerts are still counted in the totals.
func TestSnapshotMaintainedHostAlertsAreMuted(t *testing.T) {
	api, store := newMaintenanceAPI(t, &fakeSettings{}, maintenanceStore([]maintenance.Window{coveringWindow("node-a")}))
	api.now = func() time.Time { return testNow }
	seedAlertHost(t, store, "node-a", "alpha", "99G")
	seedAlertHost(t, store, "node-b", "beta", "99G")

	result, err := api.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if !reflect.DeepEqual(result.Drained, []string{"node-a"}) {
		t.Fatalf("drained = %v, want [node-a]", result.Drained)
	}
	if result.Totals != (Totals{Critical: 2, Hosts: 2}) {
		t.Fatalf("totals = %+v, want the maintained alert still counted", result.Totals)
	}

	seen := map[string]bool{}
	for _, alert := range result.Alerts {
		seen[alert.HostID] = true
		wantMaintained := alert.HostID == "node-a"
		if alert.Maintained != wantMaintained || alert.Muted() != wantMaintained {
			t.Fatalf("%s alert = %+v, want maintained=%v", alert.HostID, alert, wantMaintained)
		}
		encoded, err := json.Marshal(alert)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if strings.Contains(string(encoded), `"maintained"`) != wantMaintained {
			t.Fatalf("%s encoded as %s, want the maintained field present=%v", alert.HostID, encoded, wantMaintained)
		}
	}
	if !seen["node-a"] || !seen["node-b"] {
		t.Fatalf("hosts with alerts = %v, want both", seen)
	}
}

// TestSnapshotMaintenanceWindowBoundaries pins the half-open interval through
// the snapshot: startsAt is inclusive, endsAt exclusive.
func TestSnapshotMaintenanceWindowBoundaries(t *testing.T) {
	cases := []struct {
		name   string
		window maintenance.Window
		want   bool
	}{
		{"startsAt exactly now is active", maintenance.Window{HostID: "node-a", StartsAt: testNow, EndsAt: testNow.Add(time.Hour)}, true},
		{"one second after startsAt is not active", maintenance.Window{HostID: "node-a", StartsAt: testNow.Add(time.Second), EndsAt: testNow.Add(time.Hour)}, false},
		{"endsAt exactly now is not active", maintenance.Window{HostID: "node-a", StartsAt: testNow.Add(-time.Hour), EndsAt: testNow}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api, store := newMaintenanceAPI(t, &fakeSettings{}, maintenanceStore([]maintenance.Window{tc.window}))
			api.now = func() time.Time { return testNow }
			seedAlertHost(t, store, "node-a", "alpha", "99G")

			result, err := api.Snapshot(context.Background())
			if err != nil {
				t.Fatalf("Snapshot: %v", err)
			}
			if got := len(result.Drained) == 1; got != tc.want {
				t.Fatalf("drained = %v, want drained=%v", result.Drained, tc.want)
			}
			if len(result.Alerts) != 1 || result.Alerts[0].Maintained != tc.want {
				t.Fatalf("alerts = %+v, want maintained=%v", result.Alerts, tc.want)
			}
		})
	}
}

// TestSnapshotDrainedHostsDistinctAndSorted pins that overlapping windows for
// one host yield one entry, expired and future windows are excluded, and the
// list is sorted.
func TestSnapshotDrainedHostsDistinctAndSorted(t *testing.T) {
	windows := []maintenance.Window{
		coveringWindow("node-b"),
		coveringWindow("node-a"),
		{HostID: "node-a", StartsAt: testNow.Add(-2 * time.Hour), EndsAt: testNow.Add(2 * time.Hour)},
		{HostID: "expired", StartsAt: testNow.Add(-3 * time.Hour), EndsAt: testNow.Add(-time.Hour)},
		{HostID: "future", StartsAt: testNow.Add(time.Hour), EndsAt: testNow.Add(2 * time.Hour)},
	}
	api, _ := newMaintenanceAPI(t, &fakeSettings{}, maintenanceStore(windows))
	api.now = func() time.Time { return testNow }

	result, err := api.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if !reflect.DeepEqual(result.Drained, []string{"node-a", "node-b"}) {
		t.Fatalf("drained = %v, want [node-a node-b]", result.Drained)
	}
}

// TestSnapshotMaintenanceLoadErrorDegrades pins that a broken maintenance store
// never fails the snapshot: nothing is suppressed and drained stays [].
func TestSnapshotMaintenanceLoadErrorDegrades(t *testing.T) {
	api, store := newMaintenanceAPI(t, &fakeSettings{}, &fakeSettings{loadErr: errors.New("db gone")})
	api.now = func() time.Time { return testNow }
	seedAlertHost(t, store, "node-a", "alpha", "99G")

	result, err := api.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if result.Drained == nil || len(result.Drained) != 0 {
		t.Fatalf("drained = %v, want an empty list", result.Drained)
	}
	if len(result.Alerts) != 1 {
		t.Fatalf("alerts = %+v, want the one disk alert", result.Alerts)
	}
	if alert := result.Alerts[0]; alert.Maintained || alert.Muted() {
		t.Fatalf("alert = %+v, want no mute when the windows cannot be read", alert)
	}
}

// TestSnapshotMalformedMaintenanceValueIsTolerated pins the tolerant decode: a
// wrongly typed stored value suppresses nothing, and one invalid entry does not
// discard the valid ones next to it.
func TestSnapshotMalformedMaintenanceValueIsTolerated(t *testing.T) {
	valid := map[string]any{
		"hostId":   "node-a",
		"startsAt": testNow.Add(-time.Hour).Format(time.RFC3339),
		"endsAt":   testNow.Add(time.Hour).Format(time.RFC3339),
	}
	cases := []struct {
		name   string
		stored any
		want   []string
	}{
		{"string instead of an array", "not an array", []string{}},
		{"invalid entry among valid ones", []any{valid, "junk"}, []string{"node-a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api, _ := newMaintenanceAPI(t, &fakeSettings{}, &fakeSettings{values: map[string]any{maintenanceWindowsField: tc.stored}})
			api.now = func() time.Time { return testNow }

			result, err := api.Snapshot(context.Background())
			if err != nil {
				t.Fatalf("Snapshot: %v", err)
			}
			if !reflect.DeepEqual(result.Drained, tc.want) {
				t.Fatalf("drained = %v, want %v", result.Drained, tc.want)
			}
		})
	}
}

// TestSnapshotNilMaintenanceSuppressesNothing pins the default: without a
// maintenance store the response still carries drained as [] and no alert is
// muted.
func TestSnapshotNilMaintenanceSuppressesNothing(t *testing.T) {
	api, store := newMaintenanceAPI(t, &fakeSettings{}, nil)
	api.now = func() time.Time { return testNow }
	seedAlertHost(t, store, "node-a", "alpha", "99G")

	mux := http.NewServeMux()
	api.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/alerts", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/alerts = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"drained":[]`) {
		t.Fatalf("payload = %s, want drained as []", rec.Body.String())
	}
	var body struct {
		Alerts  []Alert  `json:"alerts"`
		Drained []string `json:"drained"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	if len(body.Drained) != 0 {
		t.Fatalf("drained = %v, want none", body.Drained)
	}
	for _, alert := range body.Alerts {
		if alert.Maintained || alert.Muted() {
			t.Fatalf("alert = %+v, want no mute without a maintenance store", alert)
		}
	}
}

// TestAlertsHandlerReportsDrainedHosts pins the wire contract: GET /api/alerts
// on a store with a drained host lists it in drained and keeps its alert with
// maintained:true.
func TestAlertsHandlerReportsDrainedHosts(t *testing.T) {
	api, store := newMaintenanceAPI(t, &fakeSettings{}, maintenanceStore([]maintenance.Window{coveringWindow("node-a")}))
	api.now = func() time.Time { return testNow }
	seedAlertHost(t, store, "node-a", "alpha", "99G")

	mux := http.NewServeMux()
	api.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/alerts", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/alerts = %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Success bool     `json:"success"`
		Alerts  []Alert  `json:"alerts"`
		Drained []string `json:"drained"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	if !body.Success || !reflect.DeepEqual(body.Drained, []string{"node-a"}) {
		t.Fatalf("payload = %+v, want success with drained [node-a]", body)
	}
	if len(body.Alerts) != 1 || !body.Alerts[0].Maintained {
		t.Fatalf("alerts = %+v, want the one maintained alert", body.Alerts)
	}
	if !strings.Contains(rec.Body.String(), `"maintained":true`) {
		t.Fatalf("payload = %s, want maintained:true", rec.Body.String())
	}
}

// TestMuted pins the mute predicate: each flag alone mutes, and none does not.
func TestMuted(t *testing.T) {
	cases := []struct {
		name  string
		alert Alert
		want  bool
	}{
		{"none", Alert{}, false},
		{"silenced", Alert{Silenced: true}, true},
		{"acknowledged", Alert{Acknowledged: true}, true},
		{"maintained", Alert{Maintained: true}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.alert.Muted(); got != tc.want {
				t.Fatalf("Muted = %v, want %v", got, tc.want)
			}
		})
	}
}

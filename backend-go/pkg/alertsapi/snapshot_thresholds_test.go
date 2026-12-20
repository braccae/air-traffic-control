package alertsapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

// newSnapshotAPI opens a host cache and the alerts API with settings, so a
// test can seed sections and evaluate the same Snapshot path the webhook
// notifier uses.
func newSnapshotAPI(t *testing.T, settings Settings) (*API, *hostcache.Store) {
	t.Helper()
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	api, err := NewAPI(Options{Store: store, Settings: settings})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	return api, store
}

// seedMountHost seeds one host whose single findmnt entry is /data, size 100G,
// used mountUsed. The storage section is exactly the shape the read-only
// storage handler caches.
func seedMountHost(t *testing.T, store *hostcache.Store, mountUsed string) {
	t.Helper()
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", sectionStorage, storageJSON(t,
		findmntText(t, map[string]any{"target": "/data", "source": "/dev/sdb1", "size": "100G", "used": mountUsed}), ""))
}

// TestSnapshotUsesStoredThresholds pins the notifier path to the persisted
// set. The seeded section is one /data mount at 55G of 100G (55% usage):
// stored disk_warn=50/disk_crit=60 makes it a warning, while the built-in
// 90/95 defaults produce no alert at all.
func TestSnapshotUsesStoredThresholds(t *testing.T) {
	cases := []struct {
		name     string
		settings Settings
		want     []string
	}{
		{"persisted 50/60", &fakeSettings{values: map[string]any{"disk_warn": 50.0, "disk_crit": 60.0}}, []string{"warning/disk_usage//data"}},
		{"defaults without a store", nil, nil},
		{"stored defaults", &fakeSettings{values: thresholdsMap(DefaultThresholds())}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api, store := newSnapshotAPI(t, tc.settings)
			seedMountHost(t, store, "55G")

			result, err := api.Snapshot(context.Background())
			if err != nil {
				t.Fatalf("Snapshot: %v", err)
			}
			if got := strings.Join(alertKeys(result.Alerts), " "); got != strings.Join(tc.want, " ") {
				t.Fatalf("alerts = %q, want %q", got, strings.Join(tc.want, " "))
			}
			if len(tc.want) > 0 && !strings.Contains(result.Alerts[0].Message, "warning threshold 50%") {
				t.Fatalf("message = %q, want it to name the stored 50%% warning threshold", result.Alerts[0].Message)
			}
		})
	}
}

// TestSnapshotUsesStoredCPUThresholds pins the notifier path to the persisted
// CPU set too: a 65°C reading is quiet under the 85/95 defaults but a warning
// under stored 60/70, and the message names the stored threshold.
func TestSnapshotUsesStoredCPUThresholds(t *testing.T) {
	api, store := newSnapshotAPI(t, &fakeSettings{values: map[string]any{"cpu_warn": 60.0, "cpu_crit": 70.0}})
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedTelemetry(t, store, "node-a", json.RawMessage(`{"cpuTempC": 65}`), 0)

	result, err := api.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(result.Alerts) != 1 {
		t.Fatalf("alerts = %+v, want exactly one", result.Alerts)
	}
	alert := result.Alerts[0]
	if alert.Kind != KindCPUTemperature || alert.Severity != SeverityWarning {
		t.Fatalf("alert = %+v, want a warning cpu_temperature", alert)
	}
	if !strings.Contains(alert.Message, "warning threshold (60°C)") {
		t.Fatalf("message = %q, want it to name the stored 60°C warning threshold", alert.Message)
	}
}

// TestSnapshotStoredThresholdsFallBackToDefaults covers the tolerant load: a
// stored set that cannot be used never errors the notifier and evaluates with
// the built-in defaults. The mount is 92G of 100G, a warning under 90/95.
func TestSnapshotStoredThresholdsFallBackToDefaults(t *testing.T) {
	cases := []struct {
		name   string
		stored map[string]any
	}{
		{"unparseable string", map[string]any{"disk_warn": "abc"}},
		{"negative number", map[string]any{"disk_warn": -5.0, "disk_crit": 60.0}},
		{"warning at critical", map[string]any{"disk_warn": 96.0, "disk_crit": 95.0}},
		{"array instead of number", map[string]any{"disk_warn": []any{1.0}}},
		{"cpu warning at critical", map[string]any{"cpu_warn": 96.0, "cpu_crit": 95.0}},
		{"cpu out of range", map[string]any{"cpu_warn": 0.0}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api, store := newSnapshotAPI(t, &fakeSettings{values: tc.stored})
			seedMountHost(t, store, "92G")

			if got := api.evaluationThresholds(); got != DefaultThresholds() {
				t.Fatalf("evaluationThresholds = %+v, want the defaults", got)
			}
			// The second load sees the same bad state: the fallback log is
			// suppressed, but evaluation still uses the defaults.
			result, err := api.Snapshot(context.Background())
			if err != nil {
				t.Fatalf("Snapshot: %v", err)
			}
			if got := strings.Join(alertKeys(result.Alerts), " "); got != "warning/disk_usage//data" {
				t.Fatalf("alerts = %q, want the default-threshold warning", got)
			}
		})
	}
}

// TestSnapshotSettingsLoadErrorUsesDefaults keeps a broken settings store from
// stopping delivery: the snapshot still evaluates with the defaults.
func TestSnapshotSettingsLoadErrorUsesDefaults(t *testing.T) {
	api, store := newSnapshotAPI(t, &fakeSettings{loadErr: errors.New("db gone")})
	seedMountHost(t, store, "92G")

	result, err := api.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot with a load error = %v, want it to fall back silently", err)
	}
	if got := strings.Join(alertKeys(result.Alerts), " "); got != "warning/disk_usage//data" {
		t.Fatalf("alerts = %q, want the default-threshold warning", got)
	}
}

// TestAlertsQueryOverridesStoredThresholds keeps the per-request parameters
// authoritative over the persisted set: the stored 50/60 flags the 55% mount,
// and disk_warn=90&disk_crit=95 on the request silences it again.
func TestAlertsQueryOverridesStoredThresholds(t *testing.T) {
	api, store := newSnapshotAPI(t, &fakeSettings{values: map[string]any{"disk_warn": 50.0, "disk_crit": 60.0}})
	seedMountHost(t, store, "55G")

	rec, body := getAlerts(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/alerts = %d: %s", rec.Code, rec.Body.String())
	}
	if got := strings.Join(alertKeys(body.Alerts), " "); got != "warning/disk_usage//data" {
		t.Fatalf("stored-threshold alerts = %q, want the warning", got)
	}

	rec, body = getAlertsQuery(t, api, "disk_warn=90&disk_crit=95")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/alerts?disk_warn=90&disk_crit=95 = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Alerts) != 0 {
		t.Fatalf("query-override alerts = %+v, want none", body.Alerts)
	}
}

// TestSettingsFallbackLogOnce covers the de-duplication directly: one reason
// logs once, another reason logs again.
func TestSettingsFallbackLogOnce(t *testing.T) {
	var fallback settingsFallbackLog
	if !fallback.first("stored disk_warn is not a number") {
		t.Fatal("first reason should log")
	}
	if fallback.first("stored disk_warn is not a number") {
		t.Fatal("repeated reason should not log again")
	}
	if !fallback.first("load failed: db gone") {
		t.Fatal("a distinct reason should log")
	}
}

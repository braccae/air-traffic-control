package alertsapi

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

// seedTelemetry stores raw as hostID's cached telemetry blob. A positive age
// backdates the row's updated_at (UpsertHostTelemetry always writes "now") so
// staleness can be exercised through the real store.
func seedTelemetry(t *testing.T, store *hostcache.Store, hostID string, raw json.RawMessage, age time.Duration) {
	t.Helper()
	if err := store.UpsertHostTelemetry(hostID, raw); err != nil {
		t.Fatalf("seed telemetry for %s: %v", hostID, err)
	}
	if age > 0 {
		if _, err := store.SQLDB().Exec(
			`UPDATE host_telemetry_cache SET updated_at = ? WHERE host_id = ?`,
			time.Now().Add(-age).UnixMilli(), hostID); err != nil {
			t.Fatalf("backdate telemetry for %s: %v", hostID, err)
		}
	}
}

// snapshot runs one snapshot over the real temp SQLite store.
func snapshot(t *testing.T, api *API) Result {
	t.Helper()
	result, err := api.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	return result
}

func TestSnapshotCPUTemperatureFromFreshTelemetry(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha","datacenter":"dc-1"}`)
	seedTelemetry(t, store, "node-a", json.RawMessage(`{"cpuTempC": 96}`), 0)

	result := snapshot(t, api)
	if len(result.Warnings) != 0 {
		t.Fatalf("warnings = %v, want none", result.Warnings)
	}
	if len(result.Alerts) != 1 {
		t.Fatalf("alerts = %+v, want exactly one", result.Alerts)
	}
	alert := result.Alerts[0]
	if alert.Kind != KindCPUTemperature || alert.Severity != SeverityCritical || alert.Source != "cpu" {
		t.Fatalf("alert = %+v, want a critical cpu_temperature from cpu", alert)
	}
	if alert.HostID != "node-a" || alert.Hostname != "alpha" || alert.Datacenter != "dc-1" {
		t.Fatalf("alert metadata = %+v", alert)
	}
	if result.Totals != (Totals{Critical: 1, Warning: 0, Hosts: 1}) {
		t.Fatalf("totals = %+v", result.Totals)
	}
}

func TestSnapshotSkipsTelemetryOlderThanMaxAge(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedTelemetry(t, store, "node-a", json.RawMessage(`{"cpuTempC": 96}`), telemetryMaxAge+time.Minute)

	result := snapshot(t, api)
	if len(result.Alerts) != 0 || len(result.Warnings) != 0 {
		t.Fatalf("alerts = %+v warnings = %v, want nothing for a stale telemetry row", result.Alerts, result.Warnings)
	}
	if result.Totals != (Totals{}) {
		t.Fatalf("totals = %+v, want zero", result.Totals)
	}
}

func TestSnapshotEvaluatesTelemetryWithinMaxAge(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedTelemetry(t, store, "node-a", json.RawMessage(`{"cpuTempC": 96}`), telemetryMaxAge-time.Minute)

	result := snapshot(t, api)
	if len(result.Alerts) != 1 || result.Alerts[0].Kind != KindCPUTemperature {
		t.Fatalf("alerts = %+v, want one cpu_temperature alert for a fresh row", result.Alerts)
	}
}

func TestSnapshotWithoutTelemetryRow(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)

	result := snapshot(t, api)
	if len(result.Alerts) != 0 || len(result.Warnings) != 0 {
		t.Fatalf("alerts = %+v warnings = %v, want nothing without a telemetry row", result.Alerts, result.Warnings)
	}
}

func TestSnapshotTelemetryLeavesStorageAlertsAlone(t *testing.T) {
	cases := []struct {
		name      string
		telemetry json.RawMessage
		age       time.Duration
		wantKinds []string
	}{
		{
			name:      "fresh hot telemetry adds to the storage alert",
			telemetry: json.RawMessage(`{"cpuTempC": 96}`),
			wantKinds: []string{"cpu_temperature", "disk_usage"},
		},
		{
			name:      "stale hot telemetry leaves only the storage alert",
			telemetry: json.RawMessage(`{"cpuTempC": 96}`),
			age:       telemetryMaxAge + time.Minute,
			wantKinds: []string{"disk_usage"},
		},
		{
			name:      "cool telemetry leaves only the storage alert",
			telemetry: json.RawMessage(`{"cpuTempC": 50}`),
			wantKinds: []string{"disk_usage"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api, store := newTestAPI(t)
			seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
			seedSection(t, store, "node-a", sectionStorage, storageJSON(t,
				findmntText(t, map[string]any{"target": "/", "source": "/dev/sda1", "size": "100G", "used": "96G"}), ""))
			seedTelemetry(t, store, "node-a", tc.telemetry, tc.age)

			result := snapshot(t, api)
			if len(result.Warnings) != 0 {
				t.Fatalf("warnings = %v, want none", result.Warnings)
			}
			got := make(map[string]int, len(result.Alerts))
			for _, alert := range result.Alerts {
				got[alert.Kind]++
			}
			if len(result.Alerts) != len(tc.wantKinds) {
				t.Fatalf("alerts = %+v, want kinds %v", result.Alerts, tc.wantKinds)
			}
			for _, kind := range tc.wantKinds {
				if got[kind] != 1 {
					t.Fatalf("alerts = %+v, want exactly one %s", result.Alerts, kind)
				}
			}
		})
	}
}

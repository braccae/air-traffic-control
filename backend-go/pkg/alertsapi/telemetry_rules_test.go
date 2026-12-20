package alertsapi

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestEvaluateTelemetryCPUTemperature(t *testing.T) {
	cases := []struct {
		name         string
		raw          json.RawMessage
		wantSeverity string
		wantWarnings int
		wantMessage  string
	}{
		{name: "hot is critical", raw: json.RawMessage(`{"cpuTempC": 96}`), wantSeverity: SeverityCritical,
			wantMessage: "CPU temperature 96.0°C is at or above the critical threshold (95°C)"},
		{name: "warning threshold is inclusive", raw: json.RawMessage(`{"cpuTempC": 85}`), wantSeverity: SeverityWarning,
			wantMessage: "CPU temperature 85.0°C is at or above the warning threshold (85°C)"},
		{name: "critical threshold is inclusive", raw: json.RawMessage(`{"cpuTempC": 95}`), wantSeverity: SeverityCritical},
		{name: "just below warning", raw: json.RawMessage(`{"cpuTempC": 84.9}`)},
		{name: "zero is unknown", raw: json.RawMessage(`{"cpuTempC": 0}`)},
		{name: "missing field", raw: json.RawMessage(`{"cpuUsage": 12}`)},
		{name: "negative is unknown", raw: json.RawMessage(`{"cpuTempC": -5}`)},
		{name: "numeric string", raw: json.RawMessage(`{"cpuTempC": "92"}`), wantSeverity: SeverityWarning},
		{name: "non-numeric string", raw: json.RawMessage(`{"cpuTempC": "hot"}`), wantWarnings: 1},
		{name: "non-numeric type", raw: json.RawMessage(`{"cpuTempC": true}`), wantWarnings: 1},
		{name: "invalid json", raw: json.RawMessage(`not-json`), wantWarnings: 1},
		{name: "invalid object json", raw: json.RawMessage(`{not json`), wantWarnings: 1},
		{name: "non-object json", raw: json.RawMessage(`[]`), wantWarnings: 1},
		{name: "empty blob", raw: json.RawMessage(""), wantWarnings: 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			alerts, warnings := Evaluate(testHost("node-a", "alpha", "dc-1"), map[string]json.RawMessage{sectionTelemetry: tc.raw})

			if len(warnings) != tc.wantWarnings {
				t.Fatalf("warnings = %v, want %d", warnings, tc.wantWarnings)
			}
			if tc.wantSeverity == "" {
				if len(alerts) != 0 {
					t.Fatalf("alerts = %+v, want none", alerts)
				}
				return
			}
			if len(alerts) != 1 {
				t.Fatalf("alerts = %+v, want exactly one", alerts)
			}
			alert := alerts[0]
			if alert.Severity != tc.wantSeverity || alert.Kind != KindCPUTemperature || alert.Source != "cpu" {
				t.Fatalf("alert = %+v, want %s cpu_temperature from cpu", alert, tc.wantSeverity)
			}
			if alert.HostID != "node-a" || alert.Hostname != "alpha" || alert.Datacenter != "dc-1" {
				t.Fatalf("alert metadata = %+v", alert)
			}
			if tc.wantMessage != "" && alert.Message != tc.wantMessage {
				t.Fatalf("message = %q, want %q", alert.Message, tc.wantMessage)
			}
		})
	}
}

// TestEvaluateTelemetryCPUThresholds drives the CPU rule with explicit
// thresholds: the severity boundaries and the threshold named in the message
// both follow the effective set, not the defaults.
func TestEvaluateTelemetryCPUThresholds(t *testing.T) {
	thresholds := Thresholds{DiskWarning: 90, DiskCritical: 95, PoolWarning: 90, PoolCritical: 95, CPUWarning: 60, CPUCritical: 70}
	cases := []struct {
		name         string
		raw          json.RawMessage
		wantSeverity string
		wantWarnings int
		wantMessage  string
	}{
		{name: "below warning", raw: json.RawMessage(`{"cpuTempC": 59}`)},
		{name: "at warning", raw: json.RawMessage(`{"cpuTempC": 60}`), wantSeverity: SeverityWarning,
			wantMessage: "CPU temperature 60.0°C is at or above the warning threshold (60°C)"},
		{name: "between thresholds", raw: json.RawMessage(`{"cpuTempC": 65}`), wantSeverity: SeverityWarning,
			wantMessage: "CPU temperature 65.0°C is at or above the warning threshold (60°C)"},
		{name: "at critical", raw: json.RawMessage(`{"cpuTempC": 70}`), wantSeverity: SeverityCritical,
			wantMessage: "CPU temperature 70.0°C is at or above the critical threshold (70°C)"},
		{name: "above critical", raw: json.RawMessage(`{"cpuTempC": 71}`), wantSeverity: SeverityCritical},
		{name: "zero stays unknown", raw: json.RawMessage(`{"cpuTempC": 0}`)},
		{name: "non-numeric stays a warning", raw: json.RawMessage(`{"cpuTempC": "hot"}`), wantWarnings: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			alerts, warnings := EvaluateWithThresholds(testHost("node-a", "alpha", "dc-1"),
				map[string]json.RawMessage{sectionTelemetry: tc.raw}, thresholds)
			if len(warnings) != tc.wantWarnings {
				t.Fatalf("warnings = %v, want %d", warnings, tc.wantWarnings)
			}
			if tc.wantSeverity == "" {
				if len(alerts) != 0 {
					t.Fatalf("alerts = %+v, want none", alerts)
				}
				return
			}
			if len(alerts) != 1 {
				t.Fatalf("alerts = %+v, want exactly one", alerts)
			}
			if alerts[0].Severity != tc.wantSeverity || alerts[0].Kind != KindCPUTemperature {
				t.Fatalf("alert = %+v, want %s cpu_temperature", alerts[0], tc.wantSeverity)
			}
			if tc.wantMessage != "" && alerts[0].Message != tc.wantMessage {
				t.Fatalf("message = %q, want %q", alerts[0].Message, tc.wantMessage)
			}
		})
	}
}

func TestEvaluateTelemetryWarningText(t *testing.T) {
	cases := []struct {
		name string
		raw  json.RawMessage
		want string
	}{
		{name: "empty", raw: json.RawMessage(""), want: "telemetry section is empty"},
		{name: "not json", raw: json.RawMessage(`not-json`), want: "telemetry section: not a JSON object"},
		{name: "array", raw: json.RawMessage(`[]`), want: "telemetry section: not a JSON object"},
		{name: "bad temperature", raw: json.RawMessage(`{"cpuTempC":"hot"}`), want: "telemetry section: cpuTempC is not a number"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, warnings := Evaluate(testHost("node-a", "alpha", ""), map[string]json.RawMessage{sectionTelemetry: tc.raw})
			if len(warnings) != 1 || warnings[0] != tc.want {
				t.Fatalf("warnings = %v, want [%q]", warnings, tc.want)
			}
		})
	}
}

func TestEvaluateTelemetryDeterministic(t *testing.T) {
	host := testHost("node-a", "alpha", "dc-1")
	sections := map[string]json.RawMessage{sectionTelemetry: json.RawMessage(`{"cpuTempC": 96, "nodeId": "node-a", "futureField": {"nested": 1}}`)}
	explicit := Thresholds{DiskWarning: 90, DiskCritical: 95, PoolWarning: 90, PoolCritical: 95, CPUWarning: 60, CPUCritical: 70}

	evaluations := map[string]func() ([]Alert, []string){
		"defaults":            func() ([]Alert, []string) { return Evaluate(host, sections) },
		"explicit thresholds": func() ([]Alert, []string) { return EvaluateWithThresholds(host, sections, explicit) },
	}
	for name, evaluate := range evaluations {
		t.Run(name, func(t *testing.T) {
			firstAlerts, firstWarnings := evaluate()
			secondAlerts, secondWarnings := evaluate()

			if !reflect.DeepEqual(firstAlerts, secondAlerts) {
				t.Fatalf("alerts differ between runs: %+v vs %+v", firstAlerts, secondAlerts)
			}
			if !reflect.DeepEqual(firstWarnings, secondWarnings) {
				t.Fatalf("warnings differ between runs: %v vs %v", firstWarnings, secondWarnings)
			}
		})
	}
}

func TestEvaluateTelemetryIgnoresUnknownFields(t *testing.T) {
	raw := json.RawMessage(`{"nodeId":"node-a","timestamp":"2026-01-02T03:04:05Z","cpuUsage":12.5,"cpuTempC":96,"futureMetric":42}`)
	alerts, warnings := Evaluate(testHost("node-a", "alpha", ""), map[string]json.RawMessage{sectionTelemetry: raw})
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none", warnings)
	}
	if len(alerts) != 1 || alerts[0].Severity != SeverityCritical {
		t.Fatalf("alerts = %+v, want one critical CPU temperature alert", alerts)
	}
}

func TestEvaluateTelemetryWithOtherSections(t *testing.T) {
	sections := map[string]json.RawMessage{
		sectionStorage:   storageJSON(t, findmntText(t, map[string]any{"target": "/", "size": "100G", "used": "96G"}), ""),
		sectionTelemetry: json.RawMessage(`{"cpuTempC": 96}`),
	}
	alerts, warnings := Evaluate(testHost("node-a", "alpha", ""), sections)
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none", warnings)
	}
	got := strings.Join(alertKeys(alerts), " ")
	if len(alerts) != 2 || !strings.Contains(got, "critical/disk_usage//") || !strings.Contains(got, "critical/cpu_temperature/cpu") {
		t.Fatalf("alerts = %s, want a disk and a CPU temperature alert", got)
	}
}

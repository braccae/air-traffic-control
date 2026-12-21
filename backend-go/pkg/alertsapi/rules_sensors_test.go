package alertsapi

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// sensorRow is one sensor row rendered into a cached sensors section.
type sensorRow struct {
	chip   string
	label  string
	path   string
	value  float64
	unit   string
	status string
}

// sensorsSection renders a cached system/sensors State from flat rows grouped
// by chip name in first-seen order. A nil summary omits the summary field; the
// warnings list is noise the rule must ignore.
func sensorsSection(t *testing.T, summary map[string]any, rows ...sensorRow) json.RawMessage {
	t.Helper()
	chips := []map[string]any{}
	index := map[string]int{}
	for _, row := range rows {
		i, ok := index[row.chip]
		if !ok {
			i = len(chips)
			index[row.chip] = i
			chips = append(chips, map[string]any{
				"name": row.chip, "path": fmt.Sprintf("/sys/class/hwmon/hwmon%d", i), "sensors": []map[string]any{},
			})
		}
		sensor := map[string]any{"kind": "temperature", "value": row.value, "unit": row.unit, "status": row.status}
		if row.label != "" {
			sensor["label"] = row.label
		}
		if row.path != "" {
			sensor["path"] = row.path
		}
		chips[i]["sensors"] = append(chips[i]["sensors"].([]map[string]any), sensor)
	}
	payload := map[string]any{"source": "hwmon", "chips": chips, "warnings": []string{"a plugin warning the rule must not alert on"}}
	if summary != nil {
		payload["summary"] = summary
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal sensors section: %v", err)
	}
	return raw
}

// sensorAlerts evaluates one cached sensors payload for a standard host.
func sensorAlerts(t *testing.T, raw json.RawMessage) ([]Alert, []string) {
	t.Helper()
	return Evaluate(testHost("node-a", "alpha", "dc-1"), map[string]json.RawMessage{sectionSensors: raw})
}

// wantAlerts compares the alerts' severity, kind, source and message in order.
func wantSensorAlerts(t *testing.T, alerts []Alert, want ...[4]string) {
	t.Helper()
	if len(alerts) != len(want) {
		t.Fatalf("alerts = %+v, want %d", alerts, len(want))
	}
	for i, w := range want {
		got := alerts[i]
		if got.Severity != w[0] || got.Kind != w[1] || got.Source != w[2] || got.Message != w[3] {
			t.Fatalf("alert %d = %+v, want %v", i, got, w)
		}
	}
}

// TestEvaluateSensorsCriticalAndWarning covers both kinds at once: one alert
// per severity, source hwmon and the readings in payload order.
func TestEvaluateSensorsCriticalAndWarning(t *testing.T) {
	raw := sensorsSection(t, map[string]any{"critical": 1, "warning": 2, "truncated": false},
		sensorRow{chip: "coretemp", label: "Package id 0", value: 100, unit: "°C", status: "critical"},
		sensorRow{chip: "nvme", label: "Composite", value: 70.5, unit: "°C", status: "warning"},
		sensorRow{chip: "thinkpad", label: "fan1", value: 1200, unit: "RPM", status: "warning"},
	)
	alerts, warnings := sensorAlerts(t, raw)
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none", warnings)
	}
	wantSensorAlerts(t, alerts,
		[4]string{SeverityCritical, KindSensorCritical, "hwmon", "1 sensor critical: coretemp Package id 0 100 °C"},
		[4]string{SeverityWarning, KindSensorWarning, "hwmon", "2 sensors warning: nvme Composite 70.5 °C; thinkpad fan1 1200 RPM"},
	)
}

// TestEvaluateSensorsNamesCapped pins the three-name cap with no summary: the
// count comes from the listed rows and the remainder from the excess.
func TestEvaluateSensorsNamesCapped(t *testing.T) {
	rows := make([]sensorRow, 0, 5)
	for i := 1; i <= 5; i++ {
		rows = append(rows, sensorRow{
			chip: fmt.Sprintf("chip%d", i), label: fmt.Sprintf("sensor%d", i), value: float64(90 + i), unit: "°C", status: "critical",
		})
	}
	alerts, warnings := sensorAlerts(t, sensorsSection(t, nil, rows...))
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none", warnings)
	}
	wantSensorAlerts(t, alerts,
		[4]string{SeverityCritical, KindSensorCritical, "hwmon",
			"5 sensors critical: chip1 sensor1 91 °C; chip2 sensor2 92 °C; chip3 sensor3 93 °C; and 2 more"},
	)
}

// TestEvaluateSensorsSummaryTruncated pins the summary as the count source:
// seven critical findings before the cap with one visible row.
func TestEvaluateSensorsSummaryTruncated(t *testing.T) {
	raw := sensorsSection(t, map[string]any{"critical": 7, "truncated": true},
		sensorRow{chip: "coretemp", label: "Package id 0", value: 100, unit: "°C", status: "critical"},
	)
	alerts, warnings := sensorAlerts(t, raw)
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none", warnings)
	}
	wantSensorAlerts(t, alerts,
		[4]string{SeverityCritical, KindSensorCritical, "hwmon",
			"7 sensors critical: coretemp Package id 0 100 °C; and 6 more (list truncated)"},
	)
}

// TestEvaluateSensorsAbsentSummary counts the listed rows when the payload has
// no summary at all.
func TestEvaluateSensorsAbsentSummary(t *testing.T) {
	raw := sensorsSection(t, nil,
		sensorRow{chip: "nvme", label: "Composite", value: 70, unit: "°C", status: "warning"},
		sensorRow{chip: "nvme", label: "Sensor 2", value: 71, unit: "°C", status: "warning"},
	)
	alerts, warnings := sensorAlerts(t, raw)
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none", warnings)
	}
	wantSensorAlerts(t, alerts,
		[4]string{SeverityWarning, KindSensorWarning, "hwmon", "2 sensors warning: nvme Composite 70 °C; nvme Sensor 2 71 °C"},
	)
}

// TestEvaluateSensorsDuplicateNames names one reading once even when several
// sensors share it, while the count still covers all of them.
func TestEvaluateSensorsDuplicateNames(t *testing.T) {
	raw := sensorsSection(t, nil,
		sensorRow{chip: "coretemp", label: "Package id 0", value: 100, unit: "°C", status: "critical"},
		sensorRow{chip: "coretemp", label: "Package id 0", value: 101, unit: "°C", status: "critical"},
	)
	alerts, _ := sensorAlerts(t, raw)
	wantSensorAlerts(t, alerts,
		[4]string{SeverityCritical, KindSensorCritical, "hwmon",
			"2 sensors critical: coretemp Package id 0 100 °C; and 1 more"},
	)
}

// TestEvaluateSensorsNameFallbacks falls back from chip and label to the
// sensor path and then to its index.
func TestEvaluateSensorsNameFallbacks(t *testing.T) {
	raw := json.RawMessage(`{"chips":[{"sensors":[
		{"path":"/sys/class/hwmon/hwmon0/temp1_input","value":1,"unit":"°C","status":"critical"},
		{"value":2,"unit":"V","status":"warning"}
	]}]}`)
	alerts, warnings := sensorAlerts(t, raw)
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none", warnings)
	}
	wantSensorAlerts(t, alerts,
		[4]string{SeverityCritical, KindSensorCritical, "hwmon", "1 sensor critical: /sys/class/hwmon/hwmon0/temp1_input 1 °C"},
		[4]string{SeverityWarning, KindSensorWarning, "hwmon", "1 sensor warning: sensor[1] 2 V"},
	)
}

// TestEvaluateSensorsStatusNormalization matches the status case- and
// space-insensitively and ignores every value that is not critical or warning.
func TestEvaluateSensorsStatusNormalization(t *testing.T) {
	raw := sensorsSection(t, nil,
		sensorRow{chip: "coretemp", label: "one", value: 100, unit: "°C", status: " Critical "},
		sensorRow{chip: "coretemp", label: "two", value: 80, unit: "°C", status: "WARNING"},
		sensorRow{chip: "coretemp", label: "three", value: 45, unit: "°C", status: "ok"},
		sensorRow{chip: "coretemp", label: "four", value: 45, unit: "°C", status: "investigating"},
		sensorRow{chip: "coretemp", label: "five", value: 45, unit: "°C", status: ""},
	)
	alerts, _ := sensorAlerts(t, raw)
	wantSensorAlerts(t, alerts,
		[4]string{SeverityCritical, KindSensorCritical, "hwmon", "1 sensor critical: coretemp one 100 °C"},
		[4]string{SeverityWarning, KindSensorWarning, "hwmon", "1 sensor warning: coretemp two 80 °C"},
	)
}

// TestEvaluateSensorsQuiet covers the payloads that never alert: ok-only rows,
// an empty list, an unknown status, null, a zero summary over a critical row
// and an absent section.
func TestEvaluateSensorsQuiet(t *testing.T) {
	cases := []struct {
		name     string
		sections map[string]json.RawMessage
	}{
		{
			name: "ok only",
			sections: map[string]json.RawMessage{
				sectionSensors: sensorsSection(t, map[string]any{"critical": 0, "warning": 0},
					sensorRow{chip: "coretemp", label: "Package id 0", value: 45, unit: "°C", status: "ok"}),
			},
		},
		{
			name:     "empty list",
			sections: map[string]json.RawMessage{sectionSensors: sensorsSection(t, nil)},
		},
		{
			name: "unknown status",
			sections: map[string]json.RawMessage{
				sectionSensors: sensorsSection(t, nil, sensorRow{chip: "chip", status: "unheard-of"}),
			},
		},
		{
			name:     "null",
			sections: map[string]json.RawMessage{sectionSensors: json.RawMessage(`null`)},
		},
		{
			name: "zero summary over a critical row",
			sections: map[string]json.RawMessage{
				sectionSensors: sensorsSection(t, map[string]any{"critical": 0},
					sensorRow{chip: "coretemp", label: "Package id 0", value: 100, unit: "°C", status: "critical"}),
			},
		},
		{
			name:     "absent section",
			sections: map[string]json.RawMessage{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			alerts, warnings := Evaluate(testHost("node-a", "alpha", "dc-1"), tc.sections)
			if len(alerts) != 0 || len(warnings) != 0 {
				t.Fatalf("alerts = %v warnings = %v, want nothing", alerts, warnings)
			}
		})
	}
}

// TestEvaluateSensorsUndecodable pins the documented warnings for an empty
// blob and for values that are not a JSON object.
func TestEvaluateSensorsUndecodable(t *testing.T) {
	cases := []struct {
		raw  json.RawMessage
		want string
	}{
		{json.RawMessage(``), "sensors section is empty"},
		{json.RawMessage(`[]`), "sensors section is not a JSON object"},
		{json.RawMessage(`"posture"`), "sensors section is not a JSON object"},
		{json.RawMessage(`42`), "sensors section is not a JSON object"},
	}
	for _, tc := range cases {
		alerts, warnings := sensorAlerts(t, tc.raw)
		if len(alerts) != 0 {
			t.Fatalf("alerts(%q) = %v, want none", tc.raw, alerts)
		}
		if len(warnings) != 1 || warnings[0] != tc.want {
			t.Fatalf("warnings(%q) = %v, want %q", tc.raw, warnings, tc.want)
		}
	}

	// Malformed JSON under a leading brace is one warning carrying the error.
	alerts, warnings := sensorAlerts(t, json.RawMessage(`{not json`))
	if len(alerts) != 0 || len(warnings) != 1 || !strings.HasPrefix(warnings[0], "sensors section:") {
		t.Fatalf("alerts = %v warnings = %v, want one section warning", alerts, warnings)
	}
}

// TestEvaluateSensorsMalformedEntries pins that a bad list, chip or sensor
// costs only itself: the remaining sensors still alert. Go's json error text is
// matched by prefix, not pinned.
func TestEvaluateSensorsMalformedEntries(t *testing.T) {
	cases := []struct {
		name            string
		raw             json.RawMessage
		warningPrefixes []string
		alerts          [][4]string
	}{
		{
			name:            "chips is not a list",
			raw:             json.RawMessage(`{"chips":"nope"}`),
			warningPrefixes: []string{"sensors chips: not a list"},
		},
		{
			name:            "chip is not an object",
			raw:             json.RawMessage(`{"chips":[42]}`),
			warningPrefixes: []string{"sensors chip 0: json:"},
		},
		{
			name:            "chip fields are wrong-typed",
			raw:             json.RawMessage(`{"chips":[{"name":42,"sensors":"nope"}]}`),
			warningPrefixes: []string{"sensors chip 0: json:"},
		},
		{
			name:            "sensor is not an object",
			raw:             json.RawMessage(`{"chips":[{"sensors":[42]}]}`),
			warningPrefixes: []string{"sensors chip 0 sensor 0: json:"},
		},
		{
			name: "one bad sensor keeps its siblings",
			raw: json.RawMessage(`{"chips":[{"name":"coretemp","sensors":[
				{"status":42,"label":"bad"},
				{"status":"critical","label":"good","value":99,"unit":"°C"}
			]}]}`),
			warningPrefixes: []string{"sensors chip 0 sensor 0: json:"},
			alerts: [][4]string{
				{SeverityCritical, KindSensorCritical, "hwmon", "1 sensor critical: coretemp good 99 °C"},
			},
		},
		{
			name:            "value is not a number",
			raw:             json.RawMessage(`{"chips":[{"sensors":[{"status":"warning","value":"hot"}]}]}`),
			warningPrefixes: []string{"sensors chip 0 sensor 0: json:"},
		},
		{
			name:            "summary is not an object",
			raw:             json.RawMessage(`{"summary":[]}`),
			warningPrefixes: []string{"sensors summary: not a JSON object"},
		},
		{
			name:            "summary fields are wrong-typed",
			raw:             json.RawMessage(`{"summary":{"critical":2,"warning":"x","truncated":"yes"}}`),
			warningPrefixes: []string{"sensors summary: not a JSON object"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			alerts, warnings := sensorAlerts(t, tc.raw)
			if len(warnings) != len(tc.warningPrefixes) {
				t.Fatalf("warnings = %v, want %v", warnings, tc.warningPrefixes)
			}
			for i := range tc.warningPrefixes {
				if !strings.HasPrefix(warnings[i], tc.warningPrefixes[i]) {
					t.Fatalf("warnings = %v, want prefixes %v", warnings, tc.warningPrefixes)
				}
			}
			wantSensorAlerts(t, alerts, tc.alerts...)
		})
	}
}

// TestEvaluateSensorsEnvelope unwraps a one-level data envelope and ignores a
// data field that is not an object.
func TestEvaluateSensorsEnvelope(t *testing.T) {
	raw := json.RawMessage(`{"data":{"chips":[{"name":"c","sensors":[{"status":"warning","value":1,"unit":"V"}]}]}}`)
	alerts, warnings := sensorAlerts(t, raw)
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none", warnings)
	}
	wantSensorAlerts(t, alerts,
		[4]string{SeverityWarning, KindSensorWarning, "hwmon", "1 sensor warning: c 1 V"},
	)

	alerts, warnings = sensorAlerts(t, json.RawMessage(`{"data":"not an envelope","chips":[]}`))
	if len(alerts) != 0 || len(warnings) != 0 {
		t.Fatalf("alerts = %v warnings = %v, want nothing", alerts, warnings)
	}
}

// TestSensorKindsAreAlertKinds keeps the new kinds mutable: a kind missing
// from alertKinds could never be silenced or acknowledged.
func TestSensorKindsAreAlertKinds(t *testing.T) {
	for _, kind := range []string{KindSensorCritical, KindSensorWarning} {
		if !isAlertKind(kind) {
			t.Fatalf("isAlertKind(%q) = false, want true", kind)
		}
	}
}

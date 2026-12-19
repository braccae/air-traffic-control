package alertsapi

import (
	"encoding/json"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

// testHost builds a host record the way the store returns one: the JSON blob
// carries id/name/datacenter and the indexed columns mirror it.
func testHost(id, name, datacenter string) hostcache.NodeRecord {
	nodeJSON, _ := json.Marshal(map[string]string{"id": id, "name": name, "datacenter": datacenter})
	return hostcache.NodeRecord{ID: id, Name: name, NodeJSON: nodeJSON}
}

// storageJSON builds the cached storage section exactly as the read-only
// storage handler writes it: raw command output kept as strings.
func storageJSON(t *testing.T, findmnt, zpoolList string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]string{
		"findmnt":     findmnt,
		"zfsList":     "",
		"zpoolStatus": "",
		"zpoolList":   zpoolList,
		"btrfs":       "",
	})
	if err != nil {
		t.Fatalf("marshal storage section: %v", err)
	}
	return raw
}

// findmntText renders a `findmnt -J -l` document.
func findmntText(t *testing.T, mounts ...map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"filesystems": mounts})
	if err != nil {
		t.Fatalf("marshal findmnt: %v", err)
	}
	return string(raw)
}

// upsJSON builds the cached ups section as the system/ups plugin writes it.
func upsJSON(t *testing.T, devices ...map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"devices": devices, "source": "upsc"})
	if err != nil {
		t.Fatalf("marshal ups section: %v", err)
	}
	return raw
}

// zpoolLine renders one `zpool list -H` row.
func zpoolLine(name, size, allocated string) string {
	return strings.Join([]string{name, size, allocated, "0B", "-", "-", "1%", "0%", "1.00x", "ONLINE", "-"}, "\t")
}

func alertKeys(alerts []Alert) []string {
	keys := make([]string, 0, len(alerts))
	for _, alert := range alerts {
		keys = append(keys, alert.Severity+"/"+alert.Kind+"/"+alert.Source)
	}
	return keys
}

func TestEvaluateMountUsageThresholds(t *testing.T) {
	cases := []struct {
		name string
		size string
		used string
		want string
	}{
		{name: "below warning", size: "100G", used: "89.9G", want: ""},
		{name: "at warning", size: "100G", used: "90G", want: SeverityWarning},
		{name: "at critical", size: "100G", used: "95G", want: SeverityCritical},
		{name: "above critical", size: "100G", used: "99G", want: SeverityCritical},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sections := map[string]json.RawMessage{
				sectionStorage: storageJSON(t, findmntText(t, map[string]any{
					"target": "/", "source": "/dev/sda1", "fstype": "ext4",
					"size": tc.size, "used": tc.used,
				}), ""),
			}
			alerts, warnings := Evaluate(testHost("node-a", "alpha", "dc-1"), sections)
			if len(warnings) != 0 {
				t.Fatalf("warnings = %v, want none", warnings)
			}
			if tc.want == "" {
				if len(alerts) != 0 {
					t.Fatalf("alerts = %v, want none", alerts)
				}
				return
			}
			if len(alerts) != 1 || alerts[0].Kind != KindDiskUsage || alerts[0].Severity != tc.want {
				t.Fatalf("alerts = %+v, want one %s disk_usage", alerts, tc.want)
			}
		})
	}
}

func TestEvaluateMountUsageFallsBackToUsePercent(t *testing.T) {
	sections := map[string]json.RawMessage{
		sectionStorage: storageJSON(t, findmntText(t, map[string]any{
			"target": "/srv", "source": "/dev/sdb1", "fstype": "xfs", "use%": "96%",
		}), ""),
	}
	alerts, warnings := Evaluate(testHost("node-a", "alpha", ""), sections)
	if len(warnings) != 0 || len(alerts) != 1 {
		t.Fatalf("alerts = %+v warnings = %v, want one alert and no warnings", alerts, warnings)
	}
	if alerts[0].Severity != SeverityCritical || alerts[0].Source != "/srv" {
		t.Fatalf("alert = %+v", alerts[0])
	}
}

func TestEvaluatePoolUsageThresholds(t *testing.T) {
	cases := []struct {
		name string
		size string
		used string
		want string
	}{
		{name: "below warning", size: "100G", used: "89.9G", want: ""},
		{name: "at warning", size: "100G", used: "90G", want: SeverityWarning},
		{name: "at critical", size: "100G", used: "95G", want: SeverityCritical},
		{name: "above critical", size: "100G", used: "99G", want: SeverityCritical},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sections := map[string]json.RawMessage{
				sectionStorage: storageJSON(t, "", zpoolLine("tank", tc.size, tc.used)),
			}
			alerts, warnings := Evaluate(testHost("node-a", "alpha", ""), sections)
			if len(warnings) != 0 {
				t.Fatalf("warnings = %v, want none", warnings)
			}
			if tc.want == "" {
				if len(alerts) != 0 {
					t.Fatalf("alerts = %v, want none", alerts)
				}
				return
			}
			if len(alerts) != 1 || alerts[0].Kind != KindPoolUsage || alerts[0].Severity != tc.want || alerts[0].Source != "tank" {
				t.Fatalf("alerts = %+v, want one %s pool_usage for tank", alerts, tc.want)
			}
		})
	}
}

func TestEvaluatePoolUsageSkipsUnavailableColumns(t *testing.T) {
	sections := map[string]json.RawMessage{
		sectionStorage: storageJSON(t, "", "tank\t-\t-\t-\t-\t-\t-\t-\t-\tONLINE\t-"),
	}
	alerts, warnings := Evaluate(testHost("node-a", "alpha", ""), sections)
	if len(alerts) != 0 || len(warnings) != 0 {
		t.Fatalf("alerts = %v warnings = %v, want nothing for unavailable columns", alerts, warnings)
	}
}

func TestEvaluateUPSStates(t *testing.T) {
	sections := map[string]json.RawMessage{
		sectionUPS: upsJSON(t,
			map[string]any{"name": "ups-healthy", "status": []string{"OL", "CHRG"}},
			map[string]any{"name": "ups-battery", "onBattery": true},
			map[string]any{"name": "ups-low", "lowBattery": true},
			map[string]any{"name": "ups-over", "overloaded": true},
			map[string]any{"name": "ups-words", "status": "OB, LB, OVER"},
		),
	}
	alerts, warnings := Evaluate(testHost("node-a", "alpha", ""), sections)
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none", warnings)
	}

	got := strings.Join(alertKeys(alerts), " ")
	for _, want := range []string{
		"warning/ups_on_battery/ups-battery",
		"critical/ups_low_battery/ups-low",
		"critical/ups_overloaded/ups-over",
		"warning/ups_on_battery/ups-words",
		"critical/ups_low_battery/ups-words",
		"critical/ups_overloaded/ups-words",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("alerts = %s, missing %s", got, want)
		}
	}
	if len(alerts) != 6 {
		t.Fatalf("alerts = %d (%s), want 6", len(alerts), got)
	}
	if strings.Contains(got, "ups-healthy") {
		t.Fatalf("healthy UPS produced an alert: %s", got)
	}
}

func TestEvaluateUPSAcceptsEnvelopeAndArrayShapes(t *testing.T) {
	shapes := map[string]json.RawMessage{
		"envelope": json.RawMessage(`{"ups":{"devices":[{"name":"ups","onBattery":true}]}}`),
		"data":     json.RawMessage(`{"data":{"devices":[{"name":"ups","onBattery":true}]}}`),
		"array":    json.RawMessage(`[{"name":"ups","onBattery":true}]`),
	}
	for name, raw := range shapes {
		t.Run(name, func(t *testing.T) {
			alerts, warnings := Evaluate(testHost("node-a", "alpha", ""), map[string]json.RawMessage{sectionUPS: raw})
			if len(warnings) != 0 || len(alerts) != 1 || alerts[0].Kind != KindUPSOnBattery {
				t.Fatalf("alerts = %+v warnings = %v", alerts, warnings)
			}
		})
	}
}

func TestEvaluateMalformedSectionsAreWarnings(t *testing.T) {
	sections := map[string]json.RawMessage{
		sectionStorage: json.RawMessage(`{not json`),
		sectionUPS:     json.RawMessage(`42`),
	}
	alerts, warnings := Evaluate(testHost("node-a", "alpha", ""), sections)
	if len(alerts) != 0 {
		t.Fatalf("alerts = %+v, want none", alerts)
	}
	joined := strings.Join(warnings, " | ")
	if !strings.Contains(joined, "storage section") {
		t.Fatalf("warnings = %v, want a storage warning", warnings)
	}
	if !strings.Contains(joined, "not a JSON object or device list") {
		t.Fatalf("warnings = %v, want a ups warning", warnings)
	}
}

func TestEvaluatePartialPayloads(t *testing.T) {
	cases := []struct {
		name         string
		sections     map[string]json.RawMessage
		wantAlerts   int
		wantWarnings int
	}{
		{
			name:     "empty storage object",
			sections: map[string]json.RawMessage{sectionStorage: json.RawMessage(`{}`)},
		},
		{
			name:     "empty blob placeholder",
			sections: map[string]json.RawMessage{sectionStorage: json.RawMessage(`[]`), sectionUPS: json.RawMessage(`null`)},
		},
		{
			name:     "empty command output",
			sections: map[string]json.RawMessage{sectionStorage: storageJSON(t, "", "")},
		},
		{
			name:     "no zfs pools",
			sections: map[string]json.RawMessage{sectionStorage: storageJSON(t, "", "NO_ZPOOL_LIST")},
		},
		{
			name: "mount without capacity columns",
			sections: map[string]json.RawMessage{sectionStorage: storageJSON(t,
				findmntText(t, map[string]any{"target": "/", "fstype": "btrfs"}), "")},
		},
		{
			name:         "ups without devices list",
			sections:     map[string]json.RawMessage{sectionUPS: json.RawMessage(`{"source":"upsc"}`)},
			wantWarnings: 1,
		},
		{
			name:         "ups device without name",
			sections:     map[string]json.RawMessage{sectionUPS: json.RawMessage(`{"devices":[{"onBattery":true}]}`)},
			wantWarnings: 1,
		},
		{
			name:         "findmnt wrong type",
			sections:     map[string]json.RawMessage{sectionStorage: json.RawMessage(`{"findmnt":42}`)},
			wantWarnings: 1,
		},
		{
			name:         "device flag wrong type",
			sections:     map[string]json.RawMessage{sectionUPS: json.RawMessage(`{"devices":[{"name":"ups","onBattery":"yes"}]}`)},
			wantWarnings: 1,
		},
		{
			name:         "status wrong type",
			sections:     map[string]json.RawMessage{sectionUPS: json.RawMessage(`{"devices":[{"name":"ups","status":42}]}`)},
			wantWarnings: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			alerts, warnings := Evaluate(testHost("node-a", "alpha", ""), tc.sections)
			if len(alerts) != tc.wantAlerts {
				t.Fatalf("alerts = %+v, want %d", alerts, tc.wantAlerts)
			}
			if len(warnings) != tc.wantWarnings {
				t.Fatalf("warnings = %v, want %d", warnings, tc.wantWarnings)
			}
		})
	}
}

func TestEvaluateIgnoresUnknownFields(t *testing.T) {
	sections := map[string]json.RawMessage{
		sectionStorage: json.RawMessage(`{"findmnt":` + mustQuote(t, findmntText(t, map[string]any{
			"target": "/", "source": "/dev/sda1", "size": "100G", "used": "96G", "futureField": true,
		})) + `,"zpoolList":"","futureSection":{"nested":1}}`),
		sectionUPS: json.RawMessage(`{"devices":[{"name":"ups","onBattery":true,"futureFlag":true,"extra":{"a":1}}],"source":"upsc","futureTop":42}`),
	}
	alerts, warnings := Evaluate(testHost("node-a", "alpha", ""), sections)
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none", warnings)
	}
	if len(alerts) != 2 {
		t.Fatalf("alerts = %+v, want a disk and a UPS alert", alerts)
	}
}

// mustQuote renders s as a JSON string literal.
func mustQuote(t *testing.T, s string) string {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("quote %q: %v", s, err)
	}
	return string(raw)
}

func TestEvaluateNoSections(t *testing.T) {
	alerts, warnings := Evaluate(testHost("node-a", "alpha", "dc-1"), nil)
	if alerts == nil || warnings == nil {
		t.Fatalf("Evaluate returned nil slices: alerts=%v warnings=%v", alerts, warnings)
	}
	if len(alerts) != 0 || len(warnings) != 0 {
		t.Fatalf("alerts = %v warnings = %v, want empty", alerts, warnings)
	}
}

func TestEvaluateAlertMetadata(t *testing.T) {
	sections := map[string]json.RawMessage{
		sectionUPS: upsJSON(t, map[string]any{"name": "ups-1", "onBattery": true}),
	}
	alerts, _ := Evaluate(testHost("node-a", "alpha", "dc-1"), sections)
	if len(alerts) != 1 {
		t.Fatalf("alerts = %+v, want one", alerts)
	}
	alert := alerts[0]
	if alert.HostID != "node-a" || alert.Hostname != "alpha" || alert.Datacenter != "dc-1" {
		t.Fatalf("alert metadata = %+v", alert)
	}
	if alert.Source != "ups-1" || !strings.Contains(alert.Message, "ups-1") || !strings.Contains(alert.Message, "battery") {
		t.Fatalf("alert = %+v", alert)
	}
}

func TestHostDisplayNameFallbacks(t *testing.T) {
	cases := []struct {
		host hostcache.NodeRecord
		want string
	}{
		{host: hostcache.NodeRecord{ID: "id-1", Name: " name ", ShortName: "short"}, want: "name"},
		{host: hostcache.NodeRecord{ID: "id-1", ShortName: "short"}, want: "short"},
		{host: hostcache.NodeRecord{ID: "id-1"}, want: "id-1"},
		{host: hostcache.NodeRecord{}, want: "unknown"},
	}
	for _, tc := range cases {
		if got := hostDisplayName(tc.host); got != tc.want {
			t.Fatalf("hostDisplayName(%+v) = %q, want %q", tc.host, got, tc.want)
		}
	}
}

func TestParseSizeBytes(t *testing.T) {
	cases := []struct {
		in   string
		want float64
		ok   bool
	}{
		{in: "1024", want: 1024, ok: true},
		{in: "1K", want: 1 << 10, ok: true},
		{in: "1.5M", want: 1.5 * (1 << 20), ok: true},
		{in: "2G", want: 2 * (1 << 30), ok: true},
		{in: "1TiB", want: 1 << 40, ok: true},
		{in: "0B", want: 0, ok: true},
		{in: "-", ok: false},
		{in: "", ok: false},
		{in: "12X", ok: false},
		{in: "abc", ok: false},
	}
	for _, tc := range cases {
		got, ok := parseSizeBytes(tc.in)
		if ok != tc.ok || (ok && got != tc.want) {
			t.Fatalf("parseSizeBytes(%q) = %v, %v; want %v, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

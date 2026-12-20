package alertsapi

import (
	"encoding/json"
	"math"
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
		{
			name:         "findmnt not JSON",
			sections:     map[string]json.RawMessage{sectionStorage: storageJSON(t, "not json", "")},
			wantWarnings: 1,
		},
		{
			// Bare-array findmnt with a source fallback plus one entry per
			// malformed capacity field: bad entry, missing identity, size,
			// used, zero size, use% type and unreadable use%.
			name: "findmnt mixed entries",
			sections: map[string]json.RawMessage{sectionStorage: storageJSON(t,
				`[42,{"size":"100G","used":"96G"},{"target":"/a","size":true,"used":"1G"},{"target":"/b","size":"1G","used":true},{"target":"/c","size":"0B","used":"1G"},{"target":"/d","use%":true},{"target":"/e","use%":"abc"},{"source":"/dev/sdf","size":"100G","used":"96G"}]`,
				"")},
			wantAlerts:   1,
			wantWarnings: 6,
		},
		{
			name:         "zpoolList wrong type",
			sections:     map[string]json.RawMessage{sectionStorage: json.RawMessage(`{"zpoolList":42}`)},
			wantWarnings: 1,
		},
		{
			// Header and short lines are skipped; unreadable size, zero size
			// and unreadable allocated each take their own branch.
			name:         "zpool stray lines",
			sections:     map[string]json.RawMessage{sectionStorage: storageJSON(t, "", "NAME\tSIZE\tALLOC\tFREE\ngarbage\ntank\tabc\t1G\t0B\ntank\t0B\t1G\t0B\ntank\t100G\tabc\t0B")},
			wantWarnings: 2,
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

// disksJSON builds the cached disks section as the disk/smart plugin writes
// it: the disk list plus the additive SMART summary fields.
func disksJSON(t *testing.T, smartHealth map[string]int, disks ...map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"disks":          disks,
		"smartAvailable": true,
		"smartHealth":    smartHealth,
	})
	if err != nil {
		t.Fatalf("marshal disks section: %v", err)
	}
	return raw
}

// smartDisk is one top-level disk entry with a SMART verdict.
func smartDisk(name, smartStatus string) map[string]any {
	return map[string]any{"name": name, "type": "disk", "smartStatus": smartStatus}
}

func TestEvaluateSMARTHealth(t *testing.T) {
	summary := map[string]int{"passed": 0, "failed": 0, "unknown": 0}
	cases := []struct {
		name       string
		raw        json.RawMessage
		wantAlerts []string
		wantWarn   int
		wantMsg    string
	}{
		{
			name:       "failed disk",
			raw:        disksJSON(t, summary, smartDisk("sda", "FAILED")),
			wantAlerts: []string{"critical/smart_health/sda"},
			wantMsg:    "SMART health FAILED on disk sda",
		},
		{
			name: "passed disk is quiet",
			raw:  disksJSON(t, summary, smartDisk("sda", "PASSED")),
		},
		{
			name: "legacy passed text is quiet",
			raw:  disksJSON(t, summary, smartDisk("sda", "PASSED (0 Errors)")),
		},
		{
			name: "kernel sysfs marker is quiet",
			raw:  disksJSON(t, summary, smartDisk("sda", "Kernel sysfs: Live")),
		},
		{
			name:       "unknown and missing aggregate into one warning",
			raw:        disksJSON(t, summary, smartDisk("sda", "UNKNOWN"), map[string]any{"name": "sdb", "type": "disk"}),
			wantAlerts: []string{"warning/smart_health/smart"},
			wantMsg:    "SMART health unknown for 2 disks",
		},
		{
			name:       "single unknown uses the singular",
			raw:        disksJSON(t, summary, smartDisk("sda", "UNKNOWN")),
			wantAlerts: []string{"warning/smart_health/smart"},
			wantMsg:    "SMART health unknown for 1 disk",
		},
		{
			name:       "other non-empty status counts as unknown",
			raw:        disksJSON(t, summary, smartDisk("sda", "NOT REPORTED")),
			wantAlerts: []string{"warning/smart_health/smart"},
		},
		{
			name: "non-disk entries are skipped",
			raw: disksJSON(t, summary,
				map[string]any{"name": "sda1", "type": "part", "smartStatus": "FAILED"},
				map[string]any{"name": "sr0", "type": "rom", "smartStatus": "FAILED"},
				map[string]any{"name": "loop0", "type": "loop", "smartStatus": "UNKNOWN"}),
		},
		{
			name:       "two failing disks are sorted",
			raw:        disksJSON(t, summary, smartDisk("sdb", "FAILED"), smartDisk("sda", "FAILED")),
			wantAlerts: []string{"critical/smart_health/sda", "critical/smart_health/sdb"},
		},
		{
			name:       "missing name falls back to the index",
			raw:        disksJSON(t, summary, map[string]any{"type": "disk", "smartStatus": "FAILED"}),
			wantAlerts: []string{"critical/smart_health/disk[0]"},
		},
		{
			name:     "malformed entry is skipped with a warning",
			raw:      json.RawMessage(`{"disks":[42,{"name":"sda","type":"disk","smartStatus":"PASSED"}]}`),
			wantWarn: 1,
		},
		{
			name:     "wrong-typed field skips the entry",
			raw:      json.RawMessage(`{"disks":[{"name":42,"type":"disk","smartStatus":"FAILED"}]}`),
			wantWarn: 1,
		},
		{
			name:     "empty section",
			raw:      json.RawMessage(``),
			wantWarn: 1,
		},
		{
			name: "null section is silent",
			raw:  json.RawMessage(`null`),
		},
		{
			name:     "malformed JSON",
			raw:      json.RawMessage(`{not json`),
			wantWarn: 1,
		},
		{
			name:     "object without a disks list",
			raw:      json.RawMessage(`{"smartAvailable":true}`),
			wantWarn: 1,
		},
		{
			name:     "disks field is not a list",
			raw:      json.RawMessage(`{"disks":42}`),
			wantWarn: 1,
		},
		{
			name:     "not an object or list",
			raw:      json.RawMessage(`42`),
			wantWarn: 1,
		},
		{
			name:       "bare array shape",
			raw:        json.RawMessage(`[{"name":"sda","type":"disk","smartStatus":"FAILED"}]`),
			wantAlerts: []string{"critical/smart_health/sda"},
		},
		{
			name:       "data envelope shape",
			raw:        json.RawMessage(`{"data":{"disks":[{"name":"sda","type":"disk","smartStatus":"FAILED"}]}}`),
			wantAlerts: []string{"critical/smart_health/sda"},
		},
		{
			name: "smartHealth summary is not trusted",
			raw:  disksJSON(t, map[string]int{"passed": 1, "failed": 5, "unknown": 3}, smartDisk("sda", "PASSED")),
		},
		{
			name:       "status is trimmed and case-folded",
			raw:        disksJSON(t, summary, smartDisk("sda", "  failed ")),
			wantAlerts: []string{"critical/smart_health/sda"},
			wantMsg:    "SMART health FAILED on disk sda",
		},
		{
			name:       "failed and unknown both surface",
			raw:        disksJSON(t, summary, smartDisk("sda", "FAILED"), smartDisk("sdb", "UNKNOWN")),
			wantAlerts: []string{"critical/smart_health/sda", "warning/smart_health/smart"},
			wantMsg:    "SMART health unknown for 1 disk",
		},
		{
			name: "non-disk unknown does not count",
			raw: disksJSON(t, summary,
				map[string]any{"name": "sda1", "type": "part", "smartStatus": "UNKNOWN"},
				map[string]any{"name": "sr0", "type": "rom"},
				smartDisk("sda", "PASSED")),
		},
		{
			name:       "empty status counts as unknown",
			raw:        disksJSON(t, summary, smartDisk("sda", "")),
			wantAlerts: []string{"warning/smart_health/smart"},
		},
		{
			name:     "every malformed entry warns",
			raw:      json.RawMessage(`{"disks":[42,{"name":"sda","type":"disk","smartStatus":7}]}`),
			wantWarn: 2,
		},
		{
			name:     "array with malformed JSON",
			raw:      json.RawMessage(`[42`),
			wantWarn: 1,
		},
		{
			name:     "envelope without a disks list",
			raw:      json.RawMessage(`{"data":{"smartAvailable":true}}`),
			wantWarn: 1,
		},
		{
			name:       "non-object data field is ignored",
			raw:        json.RawMessage(`{"data":42,"disks":[{"name":"sda","type":"disk","smartStatus":"FAILED"}]}`),
			wantAlerts: []string{"critical/smart_health/sda"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			alerts, warnings := Evaluate(testHost("node-a", "alpha", ""), map[string]json.RawMessage{sectionDisks: tc.raw})
			if got := strings.Join(alertKeys(alerts), " "); got != strings.Join(tc.wantAlerts, " ") {
				t.Fatalf("alerts = %q, want %q", got, strings.Join(tc.wantAlerts, " "))
			}
			if len(warnings) != tc.wantWarn {
				t.Fatalf("warnings = %v, want %d", warnings, tc.wantWarn)
			}
			if tc.wantMsg != "" {
				messages := make([]string, 0, len(alerts))
				for _, alert := range alerts {
					messages = append(messages, alert.Message)
				}
				if joined := strings.Join(messages, " | "); !strings.Contains(joined, tc.wantMsg) {
					t.Fatalf("messages = %q, want %q", joined, tc.wantMsg)
				}
			}
		})
	}
}

func TestEvaluateSMARTAbsentSection(t *testing.T) {
	alerts, warnings := Evaluate(testHost("node-a", "alpha", ""), map[string]json.RawMessage{
		sectionStorage: storageJSON(t, "", ""),
	})
	if len(alerts) != 0 || len(warnings) != 0 {
		t.Fatalf("alerts = %v warnings = %v, want nothing without a disks section", alerts, warnings)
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

// usageSections builds a storage section with one mount and one pool, each
// sized 100G and used by the given amounts.
func usageSections(t *testing.T, mountUsed, poolAllocated string) map[string]json.RawMessage {
	t.Helper()
	return map[string]json.RawMessage{
		sectionStorage: storageJSON(t,
			findmntText(t, map[string]any{"target": "/", "source": "/dev/sda1", "size": "100G", "used": mountUsed}),
			zpoolLine("tank", "100G", poolAllocated)),
	}
}

func TestEvaluateWithThresholdsBoundaries(t *testing.T) {
	// Disk and pool pairs are independent: 50/60 for disks, 70/80 for pools;
	// the CPU thresholds are set but no telemetry section is evaluated here.
	thresholds := Thresholds{DiskWarning: 50, DiskCritical: 60, PoolWarning: 70, PoolCritical: 80, CPUWarning: 60, CPUCritical: 70}
	cases := []struct {
		name      string
		mountUsed string
		poolAlloc string
		wantDisk  string
		wantPool  string
	}{
		{name: "below both", mountUsed: "49.9G", poolAlloc: "69.9G"},
		{name: "disk at warning", mountUsed: "50G", poolAlloc: "0G", wantDisk: SeverityWarning},
		{name: "disk at critical", mountUsed: "60G", poolAlloc: "0G", wantDisk: SeverityCritical},
		{name: "disk above critical", mountUsed: "99G", poolAlloc: "0G", wantDisk: SeverityCritical},
		{name: "pool at warning", mountUsed: "0G", poolAlloc: "70G", wantPool: SeverityWarning},
		{name: "pool at critical", mountUsed: "0G", poolAlloc: "80G", wantPool: SeverityCritical},
		{name: "pool above critical", mountUsed: "0G", poolAlloc: "99G", wantPool: SeverityCritical},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			alerts, warnings := EvaluateWithThresholds(testHost("node-a", "alpha", ""), usageSections(t, tc.mountUsed, tc.poolAlloc), thresholds)
			if len(warnings) != 0 {
				t.Fatalf("warnings = %v, want none", warnings)
			}
			got := map[string]string{}
			for _, alert := range alerts {
				got[alert.Kind] = alert.Severity
			}
			if got[KindDiskUsage] != tc.wantDisk {
				t.Fatalf("disk severity = %q, want %q (alerts %+v)", got[KindDiskUsage], tc.wantDisk, alerts)
			}
			if got[KindPoolUsage] != tc.wantPool {
				t.Fatalf("pool severity = %q, want %q (alerts %+v)", got[KindPoolUsage], tc.wantPool, alerts)
			}
		})
	}
}

func TestEvaluateDefaultsAreUnchanged(t *testing.T) {
	if got, want := DefaultThresholds(), (Thresholds{DiskWarning: 90, DiskCritical: 95, PoolWarning: 90, PoolCritical: 95, CPUWarning: 85, CPUCritical: 95}); got != want {
		t.Fatalf("DefaultThresholds() = %+v, want %+v", got, want)
	}
	sections := usageSections(t, "90G", "96G")
	defaults, defaultsWarnings := Evaluate(testHost("node-a", "alpha", ""), sections)
	explicit, explicitWarnings := EvaluateWithThresholds(testHost("node-a", "alpha", ""), sections, DefaultThresholds())
	if strings.Join(alertKeys(defaults), " ") != strings.Join(alertKeys(explicit), " ") {
		t.Fatalf("Evaluate = %v, EvaluateWithThresholds(defaults) = %v", alertKeys(defaults), alertKeys(explicit))
	}
	if strings.Join(defaultsWarnings, " ") != strings.Join(explicitWarnings, " ") {
		t.Fatalf("warnings differ: %v vs %v", defaultsWarnings, explicitWarnings)
	}
	if len(defaults) != 2 {
		t.Fatalf("alerts = %+v, want a warning and a critical", defaults)
	}
}

func TestEvaluateWithThresholdsLeavesUPSAlone(t *testing.T) {
	sections := map[string]json.RawMessage{
		sectionUPS: upsJSON(t, map[string]any{"name": "ups-1", "onBattery": true, "lowBattery": true}),
	}
	tight := Thresholds{DiskWarning: 1, DiskCritical: 2, PoolWarning: 1, PoolCritical: 2, CPUWarning: 1, CPUCritical: 2}
	alerts, warnings := EvaluateWithThresholds(testHost("node-a", "alpha", ""), sections, tight)
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none", warnings)
	}
	got := strings.Join(alertKeys(alerts), " ")
	for _, want := range []string{"warning/ups_on_battery/ups-1", "critical/ups_low_battery/ups-1"} {
		if !strings.Contains(got, want) {
			t.Fatalf("alerts = %s, missing %s", got, want)
		}
	}
	if len(alerts) != 2 {
		t.Fatalf("alerts = %d (%s), want 2", len(alerts), got)
	}
}

func TestThresholdsValidate(t *testing.T) {
	cases := []struct {
		name       string
		thresholds Thresholds
		wantErr    string
	}{
		{name: "defaults", thresholds: DefaultThresholds()},
		{name: "custom", thresholds: Thresholds{DiskWarning: 10, DiskCritical: 20, PoolWarning: 30, PoolCritical: 40, CPUWarning: 50, CPUCritical: 60}},
		{name: "cpu bounds are inclusive", thresholds: Thresholds{DiskWarning: 90, DiskCritical: 95, PoolWarning: 90, PoolCritical: 95, CPUWarning: 100, CPUCritical: 150}},
		{name: "disk warning zero", thresholds: Thresholds{DiskWarning: 0, DiskCritical: 95, PoolWarning: 90, PoolCritical: 95, CPUWarning: 85, CPUCritical: 95}, wantErr: "diskWarning"},
		{name: "disk critical negative", thresholds: Thresholds{DiskWarning: 90, DiskCritical: -1, PoolWarning: 90, PoolCritical: 95, CPUWarning: 85, CPUCritical: 95}, wantErr: "diskCritical"},
		{name: "pool warning above 100", thresholds: Thresholds{DiskWarning: 90, DiskCritical: 95, PoolWarning: 101, PoolCritical: 102, CPUWarning: 85, CPUCritical: 95}, wantErr: "poolWarning"},
		{name: "pool critical NaN", thresholds: Thresholds{DiskWarning: 90, DiskCritical: 95, PoolWarning: 90, PoolCritical: math.NaN(), CPUWarning: 85, CPUCritical: 95}, wantErr: "poolCritical"},
		{name: "disk warning Inf", thresholds: Thresholds{DiskWarning: math.Inf(1), DiskCritical: 95, PoolWarning: 90, PoolCritical: 95, CPUWarning: 85, CPUCritical: 95}, wantErr: "diskWarning"},
		{name: "disk warning equals critical", thresholds: Thresholds{DiskWarning: 95, DiskCritical: 95, PoolWarning: 90, PoolCritical: 95, CPUWarning: 85, CPUCritical: 95}, wantErr: "diskWarning must be < diskCritical"},
		{name: "pool warning above critical", thresholds: Thresholds{DiskWarning: 90, DiskCritical: 95, PoolWarning: 96, PoolCritical: 95, CPUWarning: 85, CPUCritical: 95}, wantErr: "poolWarning must be < poolCritical"},
		{name: "cpu warning zero", thresholds: Thresholds{DiskWarning: 90, DiskCritical: 95, PoolWarning: 90, PoolCritical: 95, CPUWarning: 0, CPUCritical: 95}, wantErr: "cpuWarning"},
		{name: "cpu critical negative", thresholds: Thresholds{DiskWarning: 90, DiskCritical: 95, PoolWarning: 90, PoolCritical: 95, CPUWarning: 85, CPUCritical: -1}, wantErr: "cpuCritical"},
		{name: "cpu critical above 150", thresholds: Thresholds{DiskWarning: 90, DiskCritical: 95, PoolWarning: 90, PoolCritical: 95, CPUWarning: 85, CPUCritical: 151}, wantErr: "cpuCritical"},
		{name: "cpu warning NaN", thresholds: Thresholds{DiskWarning: 90, DiskCritical: 95, PoolWarning: 90, PoolCritical: 95, CPUWarning: math.NaN(), CPUCritical: 95}, wantErr: "cpuWarning"},
		{name: "cpu critical Inf", thresholds: Thresholds{DiskWarning: 90, DiskCritical: 95, PoolWarning: 90, PoolCritical: 95, CPUWarning: 85, CPUCritical: math.Inf(1)}, wantErr: "cpuCritical"},
		{name: "cpu warning equals critical", thresholds: Thresholds{DiskWarning: 90, DiskCritical: 95, PoolWarning: 90, PoolCritical: 95, CPUWarning: 95, CPUCritical: 95}, wantErr: "cpuWarning must be < cpuCritical"},
		{name: "cpu warning above critical", thresholds: Thresholds{DiskWarning: 90, DiskCritical: 95, PoolWarning: 90, PoolCritical: 95, CPUWarning: 96, CPUCritical: 95}, wantErr: "cpuWarning must be < cpuCritical"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.thresholds.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Validate() = %v, want an error naming %q", err, tc.wantErr)
			}
		})
	}
}

// mdraidSection wraps already-rendered array entries in the cached mdraid
// payload shape emitted by the storage/mdraid plugin.
func mdraidSection(arrays ...string) json.RawMessage {
	return json.RawMessage(`{"source":"mdstat","arrays":[` + strings.Join(arrays, ",") + `],"summary":{}}`)
}

func TestEvaluateMDRAID(t *testing.T) {
	cases := []struct {
		name       string
		raw        json.RawMessage
		wantAlerts []string
		wantWarn   int
		wantMsg    string
	}{
		{
			name:       "degraded mirror is a warning",
			raw:        mdraidSection(`{"name":"md0","state":["active"],"raidDevices":2,"workingDevices":1,"failedDevices":0,"degraded":true,"devices":[{"device":"sda1","slot":0},{"device":"sdb1","slot":1}]}`),
			wantAlerts: []string{"warning/mdraid_degraded/md0"},
			wantMsg:    "1/2 devices working",
		},
		{
			name:       "inactive array is critical",
			raw:        mdraidSection(`{"name":"md0","state":["inactive"],"raidDevices":2,"workingDevices":1,"degraded":false}`),
			wantAlerts: []string{"critical/mdraid_failed/md0"},
			wantMsg:    "is inactive",
		},
		{
			name:       "no working devices is critical",
			raw:        mdraidSection(`{"name":"md0","state":["active"],"raidDevices":2,"workingDevices":0,"degraded":true}`),
			wantAlerts: []string{"critical/mdraid_failed/md0"},
			wantMsg:    "0/2 devices working",
		},
		{
			name:       "failed member is in the message",
			raw:        mdraidSection(`{"name":"md1","state":["active"],"raidDevices":2,"workingDevices":1,"failedDevices":0,"degraded":true,"devices":[{"device":"sda1","slot":0},{"device":"sdb1","slot":1,"failed":true}]}`),
			wantAlerts: []string{"warning/mdraid_degraded/md1"},
			wantMsg:    "1 failed member",
		},
		{
			name:       "several failed members still yield one alert",
			raw:        mdraidSection(`{"name":"md1","state":["active"],"raidDevices":3,"workingDevices":1,"failedDevices":0,"degraded":true,"devices":[{"failed":true},{"failed":true},{"failed":false}]}`),
			wantAlerts: []string{"warning/mdraid_degraded/md1"},
			wantMsg:    "2 failed members",
		},
		{
			name: "several arrays are sorted by severity then name",
			raw: mdraidSection(
				`{"name":"md1","state":["active"],"raidDevices":2,"workingDevices":1,"degraded":true}`,
				`{"name":"md2","state":["inactive"],"raidDevices":2,"workingDevices":0,"degraded":true}`,
				`{"name":"md0","state":["active"],"raidDevices":2,"workingDevices":1,"degraded":true}`),
			wantAlerts: []string{"critical/mdraid_failed/md2", "warning/mdraid_degraded/md0", "warning/mdraid_degraded/md1"},
		},
		{
			name: "rebuild in progress is recovery",
			raw:  mdraidSection(`{"name":"md0","state":["active"],"raidDevices":2,"workingDevices":1,"degraded":true,"rebuild":{"action":"recovery","percent":42.5}}`),
		},
		{
			name:       "null rebuild is not a rebuild",
			raw:        mdraidSection(`{"name":"md0","state":["active"],"raidDevices":2,"workingDevices":1,"degraded":true,"rebuild":null}`),
			wantAlerts: []string{"warning/mdraid_degraded/md0"},
		},
		{
			name: "healthy array with unknown fields is quiet",
			raw:  mdraidSection(`{"name":"md0","state":["active"],"raidDevices":2,"workingDevices":2,"degraded":false,"futureField":true,"devices":[{"device":"sda1","slot":0,"failed":false,"future":1}]}`),
		},
		{
			name:     "malformed array entry is skipped with a warning",
			raw:      mdraidSection(`42`, `{"name":"md0","state":["active"],"raidDevices":2,"workingDevices":2}`),
			wantWarn: 1,
		},
		{
			name:     "missing name is skipped with a warning",
			raw:      mdraidSection(`{"state":["active"],"raidDevices":2,"workingDevices":1,"degraded":true}`),
			wantWarn: 1,
		},
		{
			name:     "malformed section is a warning",
			raw:      json.RawMessage(`{not json`),
			wantWarn: 1,
		},
		{
			name:     "arrays field is not a list",
			raw:      json.RawMessage(`{"arrays":42}`),
			wantWarn: 1,
		},
		{
			name:     "not an object",
			raw:      json.RawMessage(`42`),
			wantWarn: 1,
		},
		{
			name: "null section is quiet",
			raw:  json.RawMessage(`null`),
		},
		{
			name: "empty section is quiet",
			raw:  json.RawMessage(``),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			alerts, warnings := Evaluate(testHost("node-a", "alpha", ""), map[string]json.RawMessage{sectionMDRAID: tc.raw})
			if got := strings.Join(alertKeys(alerts), " "); got != strings.Join(tc.wantAlerts, " ") {
				t.Fatalf("alerts = %q, want %q", got, strings.Join(tc.wantAlerts, " "))
			}
			if len(warnings) != tc.wantWarn {
				t.Fatalf("warnings = %v, want %d", warnings, tc.wantWarn)
			}
			if tc.wantMsg != "" {
				messages := make([]string, 0, len(alerts))
				for _, alert := range alerts {
					messages = append(messages, alert.Message)
				}
				if joined := strings.Join(messages, " | "); !strings.Contains(joined, tc.wantMsg) {
					t.Fatalf("messages = %q, want %q", joined, tc.wantMsg)
				}
			}
		})
	}
}

func TestEvaluateMDRAIDAbsentSection(t *testing.T) {
	alerts, warnings := Evaluate(testHost("node-a", "alpha", ""), map[string]json.RawMessage{
		sectionStorage: storageJSON(t, "", ""),
	})
	if len(alerts) != 0 || len(warnings) != 0 {
		t.Fatalf("alerts = %v warnings = %v, want nothing without an mdraid section", alerts, warnings)
	}
}

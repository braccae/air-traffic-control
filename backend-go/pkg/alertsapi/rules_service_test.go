package alertsapi

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"
)

// serviceJSON builds the cached service section as the system/service plugin
// writes it.
func serviceJSON(t *testing.T, units ...map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"manager": "systemd", "services": units})
	if err != nil {
		t.Fatalf("marshal service section: %v", err)
	}
	return raw
}

// serviceUnitEntry is one unit as the plugin serialises it.
func serviceUnitEntry(unit, active, scope string) map[string]any {
	return map[string]any{"unit": unit, "active": active, "sub": active, "scope": scope}
}

// serviceSources returns the alert sources in sorted order for comparison.
func serviceSources(alerts []Alert) []string {
	sources := make([]string, 0, len(alerts))
	for _, alert := range alerts {
		sources = append(sources, alert.Source)
	}
	sort.Strings(sources)
	return sources
}

func TestEvaluateServiceFailed(t *testing.T) {
	failed25 := make([]map[string]any, 0, 25)
	for i := 0; i < 25; i++ {
		failed25 = append(failed25, serviceUnitEntry(fmt.Sprintf("unit-%02d.service", i), "failed", "system"))
	}
	cappedSources := make([]string, 0, maxServiceAlerts)
	for i := 0; i < maxServiceAlerts; i++ {
		cappedSources = append(cappedSources, fmt.Sprintf("unit-%02d.service", i))
	}

	cases := []struct {
		name                string
		raw                 json.RawMessage
		wantSources         []string
		wantWarnings        int
		wantWarningContains string
		wantMessageContains string
	}{
		{
			name:        "one failed unit",
			raw:         serviceJSON(t, serviceUnitEntry("nginx.service", "failed", "system")),
			wantSources: []string{"nginx.service"},
		},
		{
			name: "mixed states only failed alerts",
			raw: serviceJSON(t,
				serviceUnitEntry("running.service", "active", "system"),
				serviceUnitEntry("failed.service", "failed", "system"),
				serviceUnitEntry("exited.service", "exited", "system"),
				serviceUnitEntry("inactive.service", "inactive", "system"),
				serviceUnitEntry("dead.service", "dead", "system"),
				serviceUnitEntry("unknown.service", "unknown", "system"),
				map[string]any{"unit": "no-active.service", "sub": "failed"},
			),
			wantSources: []string{"failed.service"},
		},
		{
			name:                "user scope prefixed",
			raw:                 serviceJSON(t, serviceUnitEntry("app.service", "failed", "user")),
			wantSources:         []string{"user:app.service"},
			wantMessageContains: "user scope",
		},
		{
			name:        "envelope shape",
			raw:         json.RawMessage(`{"service":{"manager":"systemd","services":[{"unit":"env.service","active":"failed","scope":"system"}]}}`),
			wantSources: []string{"env.service"},
		},
		{
			name:        "bare array shape",
			raw:         json.RawMessage(`[{"unit":"array.service","active":"failed"}]`),
			wantSources: []string{"array.service"},
		},
		{
			name: "missing section is quiet",
		},
		{
			name:         "malformed section is one warning",
			raw:          json.RawMessage(`{not json`),
			wantWarnings: 1,
		},
		{
			name:                "25 failed units are capped",
			raw:                 serviceJSON(t, failed25...),
			wantSources:         cappedSources,
			wantWarnings:        1,
			wantWarningContains: "5 more failed units",
		},
		{
			name: "duplicate unit in two entries",
			raw: serviceJSON(t,
				serviceUnitEntry("dup.service", "failed", "system"),
				serviceUnitEntry("dup.service", "failed", "system"),
			),
			wantSources: []string{"dup.service"},
		},
		// Extra tolerant-decoding cases beyond the required matrix.
		{
			name: "null section is quiet",
			raw:  json.RawMessage(`null`),
		},
		{
			name:         "truncated array is one warning",
			raw:          json.RawMessage(`[{"unit":`),
			wantWarnings: 1,
		},
		{
			name:         "wrong top-level type is one warning",
			raw:          json.RawMessage(`42`),
			wantWarnings: 1,
		},
		{
			name:         "services field is not a list",
			raw:          json.RawMessage(`{"services":42}`),
			wantWarnings: 1,
		},
		{
			name: "object without services is quiet",
			raw:  json.RawMessage(`{"manager":"systemd"}`),
		},
		{
			name:        "data envelope shape",
			raw:         json.RawMessage(`{"data":{"services":[{"unit":"data.service","active":"failed"}]}}`),
			wantSources: []string{"data.service"},
		},
		{
			name: "malformed entries are one aggregated warning",
			raw: json.RawMessage(`[{"unit":"ok.service","active":"failed"},42,` +
				`{"unit":42,"active":"failed"},{"active":"failed"}]`),
			wantSources:         []string{"ok.service"},
			wantWarnings:        1,
			wantWarningContains: "3 malformed entries",
		},
		{
			name: "active is trimmed and case-insensitive",
			raw: serviceJSON(t,
				serviceUnitEntry("noisy.service", " Failed ", ""),
			),
			wantSources: []string{"noisy.service"},
		},
		{
			name: "same unit in two scopes is two alerts",
			raw: serviceJSON(t,
				serviceUnitEntry("shared.service", "failed", "system"),
				serviceUnitEntry("shared.service", "failed", "user"),
			),
			wantSources: []string{"shared.service", "user:shared.service"},
		},
		{
			name: "other scope keeps its prefix",
			raw: serviceJSON(t,
				serviceUnitEntry("machine.service", "failed", "machine"),
			),
			wantSources: []string{"machine:machine.service"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sections := map[string]json.RawMessage{}
			if tc.raw != nil {
				sections[sectionService] = tc.raw
			}
			alerts, warnings := Evaluate(testHost("node-a", "alpha", "dc-1"), sections)

			if len(warnings) != tc.wantWarnings {
				t.Fatalf("warnings = %v, want %d", warnings, tc.wantWarnings)
			}
			if tc.wantWarningContains != "" && !strings.Contains(strings.Join(warnings, " "), tc.wantWarningContains) {
				t.Fatalf("warnings = %v, want one containing %q", warnings, tc.wantWarningContains)
			}
			for _, alert := range alerts {
				if alert.Kind != KindServiceFailed || alert.Severity != SeverityCritical {
					t.Fatalf("alert = %+v, want a critical service_failed", alert)
				}
				if tc.wantMessageContains != "" && !strings.Contains(alert.Message, tc.wantMessageContains) {
					t.Fatalf("message = %q, want it to contain %q", alert.Message, tc.wantMessageContains)
				}
			}
			want := append([]string{}, tc.wantSources...)
			sort.Strings(want)
			if got := serviceSources(alerts); strings.Join(got, " ") != strings.Join(want, " ") {
				t.Fatalf("alert sources = %v, want %v", got, want)
			}
		})
	}
}

package bmcapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// TestOverviewSortsEqualHostnamesByID covers the host sort tiebreak: two hosts
// with the same hostname must both appear and be ordered by host id.
func TestOverviewSortsEqualHostnamesByID(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-b","name":"same"}`)
	seedSection(t, store, "node-b", `{"power":{"state":"on"}}`)
	seedHost(t, store, `{"id":"node-a","name":"same"}`)
	seedSection(t, store, "node-a", `{"power":{"state":"off"}}`)

	result, err := api.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if len(result.Hosts) != 2 {
		t.Fatalf("hosts = %+v, want 2", result.Hosts)
	}
	if result.Hosts[0].HostID != "node-a" || result.Hosts[1].HostID != "node-b" {
		t.Fatalf("host order = %q, %q; want node-a, node-b", result.Hosts[0].HostID, result.Hosts[1].HostID)
	}
	if result.Hosts[0].Hostname != "same" || result.Hosts[1].Hostname != "same" {
		t.Fatalf("hostnames = %q, %q; want both same", result.Hosts[0].Hostname, result.Hosts[1].Hostname)
	}
}

// TestPayloadNullBlocksAreTolerated covers the empty/null early returns of
// decodePower, decodeSensors, decodeController, decodeFRU and decodeWarnings.
func TestPayloadNullBlocksAreTolerated(t *testing.T) {
	decoded, warnings := decodePayload(json.RawMessage(`{"power":null,"controller":null,"sensors":null,"fru":null,"warnings":null}`))

	if len(warnings) != 0 {
		t.Fatalf("warnings = %+v, want none", warnings)
	}
	if decoded.Power.State != powerUnknown {
		t.Fatalf("power = %+v, want unknown", decoded.Power)
	}
	if decoded.Controller != (Controller{}) {
		t.Fatalf("controller = %+v, want zero", decoded.Controller)
	}
	if decoded.Sensors == nil || len(decoded.Sensors) != 0 {
		t.Fatalf("sensors = %+v, want non-nil empty", decoded.Sensors)
	}
	if decoded.FRU != nil {
		t.Fatalf("fru = %+v, want nil", decoded.FRU)
	}
	if decoded.Warnings != nil {
		t.Fatalf("warnings = %+v, want nil", decoded.Warnings)
	}
}

// TestPayloadExplicitUnknownPowerState covers the explicit "unknown" arm of
// decodePower normalization (distinct from the default warning arm).
func TestPayloadExplicitUnknownPowerState(t *testing.T) {
	decoded, warnings := decodePayload(json.RawMessage(`{"power":{"state":"unknown"}}`))

	if decoded.Power.State != powerUnknown {
		t.Fatalf("power = %+v, want unknown", decoded.Power)
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings = %+v, want none", warnings)
	}
}

// TestPayloadEmptyFRUObjectIsAbsent covers the all-empty FRU object arm: it is
// treated as absent with no warning.
func TestPayloadEmptyFRUObjectIsAbsent(t *testing.T) {
	decoded, warnings := decodePayload(json.RawMessage(`{"fru":{}}`))

	if decoded.FRU != nil {
		t.Fatalf("fru = %+v, want nil", decoded.FRU)
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings = %+v, want none", warnings)
	}
}

// TestPayloadNonStringSensorNameIsSkipped covers decodeString's non-string raw
// arm: the bad sensor is skipped with the missing-name warning while its
// sibling survives.
func TestPayloadNonStringSensorNameIsSkipped(t *testing.T) {
	decoded, warnings := decodePayload(json.RawMessage(`{"sensors":[{"name":5},{"name":"kept"}]}`))

	if len(decoded.Sensors) != 1 || decoded.Sensors[0].Name != "kept" {
		t.Fatalf("sensors = %+v, want only kept", decoded.Sensors)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "missing name") {
		t.Fatalf("warnings = %+v, want one missing-name warning", warnings)
	}
}

// TestPayloadNonFiniteSensorValueIsSkipped covers the non-finite arm of
// parseValue through the payload: "NaN" parses to a float but is rejected.
func TestPayloadNonFiniteSensorValueIsSkipped(t *testing.T) {
	decoded, warnings := decodePayload(json.RawMessage(`{"sensors":[{"name":"x","value":"NaN"},{"name":"y","value":1}]}`))

	if len(decoded.Sensors) != 1 || decoded.Sensors[0].Name != "y" {
		t.Fatalf("sensors = %+v, want only y", decoded.Sensors)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "non-numeric") {
		t.Fatalf("warnings = %+v, want one non-numeric warning", warnings)
	}
}

// TestParseValueRejectsInvalidAndNonFinite covers parseValue directly: a
// quoted-but-invalid JSON string and a non-finite number both error. The
// quoted-invalid input cannot come from a valid document, so it is an honest
// white-box call.
func TestParseValueRejectsInvalidAndNonFinite(t *testing.T) {
	cases := []struct{ name, raw string }{
		{"quoted but invalid", `"unterminated`},
		{"non-finite", `NaN`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseValue(json.RawMessage(tc.raw)); err == nil {
				t.Fatalf("parseValue(%s) = nil error, want error", tc.raw)
			}
		})
	}
}

// TestFirstNonEmptyFallsThrough covers the final return of firstNonEmpty when
// every candidate is empty after trimming.
func TestFirstNonEmptyFallsThrough(t *testing.T) {
	if got := firstNonEmpty("", "  "); got != "" {
		t.Fatalf("firstNonEmpty(empty candidates) = %q, want empty", got)
	}
	if got := firstNonEmpty(" ", " x "); got != "x" {
		t.Fatalf("firstNonEmpty = %q, want x", got)
	}
}

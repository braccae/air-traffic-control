package alertsapi

import (
	"encoding/json"
	"testing"
)

// clockAlerts evaluates one cached clock payload for a standard host.
func clockAlerts(t *testing.T, raw json.RawMessage) ([]Alert, []string) {
	t.Helper()
	return Evaluate(testHost("node-a", "alpha", "dc-1"), map[string]json.RawMessage{sectionClock: raw})
}

// TestEvaluateClockReachability pins the documented table: one warning only
// when NTP is enabled and unsynchronized, quiet when synchronized or when NTP
// is intentionally off, and one warning for an undecodable section.
func TestEvaluateClockReachability(t *testing.T) {
	cases := []struct {
		name         string
		raw          json.RawMessage
		wantAlerts   int
		wantWarnings int
	}{
		{
			name:       "ntp enabled and unsynchronized",
			raw:        json.RawMessage(`{"ntpEnabled":true,"ntpSynchronized":false,"ntpClient":"chrony","source":"timedatectl"}`),
			wantAlerts: 1,
		},
		{
			name: "synchronized",
			raw:  json.RawMessage(`{"ntpEnabled":true,"ntpSynchronized":true,"source":"timedatectl"}`),
		},
		{
			name: "ntp disabled",
			raw:  json.RawMessage(`{"ntpEnabled":false,"ntpSynchronized":false,"source":"timedatectl"}`),
		},
		{
			name:       "clock envelope",
			raw:        json.RawMessage(`{"clock":{"ntpEnabled":true,"ntpSynchronized":false}}`),
			wantAlerts: 1,
		},
		{
			name:       "data envelope",
			raw:        json.RawMessage(`{"data":{"ntpEnabled":true,"ntpSynchronized":false,"ntpClient":"systemd-timesyncd"}}`),
			wantAlerts: 1,
		},
		{
			name:         "wrong-typed flags",
			raw:          json.RawMessage(`{"ntpEnabled":"yes","ntpSynchronized":"no"}`),
			wantWarnings: 1,
		},
		{
			name:         "not json",
			raw:          json.RawMessage(`"not json`),
			wantWarnings: 1,
		},
		{
			name:         "wrong-typed client",
			raw:          json.RawMessage(`{"ntpEnabled":true,"ntpSynchronized":false,"ntpClient":42}`),
			wantWarnings: 1,
		},
		{
			name: "null is quiet",
			raw:  json.RawMessage(`null`),
		},
		{
			name: "empty is quiet",
			raw:  json.RawMessage(``),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			alerts, warnings := clockAlerts(t, tc.raw)
			if len(alerts) != tc.wantAlerts {
				t.Fatalf("alerts = %+v, want %d", alerts, tc.wantAlerts)
			}
			if len(warnings) != tc.wantWarnings {
				t.Fatalf("warnings = %v, want %d", warnings, tc.wantWarnings)
			}
		})
	}

	// An absent section is skipped silently.
	alerts, warnings := Evaluate(testHost("node-a", "alpha", "dc-1"), map[string]json.RawMessage{})
	if len(alerts) != 0 || len(warnings) != 0 {
		t.Fatalf("alerts = %v warnings = %v, want nothing for an absent section", alerts, warnings)
	}
}

// TestEvaluateClockMessage pins the exact warning text with and without a
// detected NTP client, and that the alert names the clock source.
func TestEvaluateClockMessage(t *testing.T) {
	cases := []struct {
		name    string
		raw     json.RawMessage
		message string
	}{
		{
			name:    "with client",
			raw:     json.RawMessage(`{"ntpEnabled":true,"ntpSynchronized":false,"ntpClient":"chrony"}`),
			message: "Clock not synchronized (NTP enabled, client chrony)",
		},
		{
			name:    "without client",
			raw:     json.RawMessage(`{"ntpEnabled":true,"ntpSynchronized":false}`),
			message: "Clock not synchronized (NTP enabled)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			alerts, warnings := clockAlerts(t, tc.raw)
			if len(warnings) != 0 {
				t.Fatalf("warnings = %v, want none", warnings)
			}
			if len(alerts) != 1 {
				t.Fatalf("alerts = %+v, want one", alerts)
			}
			alert := alerts[0]
			if alert.Severity != SeverityWarning || alert.Kind != KindClockUnsynchronized || alert.Source != "clock" {
				t.Fatalf("alert = %+v, want a warning clock_unsynchronized from clock", alert)
			}
			if alert.Message != tc.message {
				t.Fatalf("message = %q, want %q", alert.Message, tc.message)
			}
		})
	}
}

// TestEvaluateClockNoCrossHostLeakage seeds an unsynchronized and a clean host
// in one snapshot: only the unsynchronized one alerts.
func TestEvaluateClockNoCrossHostLeakage(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha","datacenter":"dc-1"}`)
	seedSection(t, store, "node-a", sectionClock,
		json.RawMessage(`{"ntpEnabled":true,"ntpSynchronized":false,"ntpClient":"chrony"}`))

	seedHost(t, store, `{"id":"node-b","name":"beta","datacenter":"dc-1"}`)
	seedSection(t, store, "node-b", sectionClock,
		json.RawMessage(`{"ntpEnabled":true,"ntpSynchronized":true}`))

	rec, body := getAlerts(t, api)
	if rec.Code != 200 {
		t.Fatalf("GET /api/alerts = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Warnings) != 0 {
		t.Fatalf("warnings = %v, want none", body.Warnings)
	}
	if len(body.Alerts) != 1 {
		t.Fatalf("alerts = %+v, want exactly the unsynchronized host", body.Alerts)
	}
	if got := body.Alerts[0]; got.HostID != "node-a" || got.Hostname != "alpha" || got.Kind != KindClockUnsynchronized {
		t.Fatalf("alert = %+v, want node-a/alpha clock_unsynchronized", got)
	}
	if body.Totals != (Totals{Warning: 1, Hosts: 1}) {
		t.Fatalf("totals = %+v, want one warning on one host", body.Totals)
	}
}

// TestClockKindIsAlertKind keeps the new kind mutable: a kind missing from
// alertKinds could never be silenced or acknowledged.
func TestClockKindIsAlertKind(t *testing.T) {
	if !isAlertKind(KindClockUnsynchronized) {
		t.Fatalf("isAlertKind(%q) = false, want true", KindClockUnsynchronized)
	}
}

package alertsapi

import (
	"encoding/json"
	"testing"
)

// kernelAlerts evaluates one cached kernel payload for a standard host.
func kernelAlerts(t *testing.T, raw json.RawMessage) ([]Alert, []string) {
	t.Helper()
	return Evaluate(testHost("node-a", "alpha", "dc-1"), map[string]json.RawMessage{sectionKernel: raw})
}

// TestEvaluateKernelReachability pins the documented table: one warning per
// true flag (top-level or summary, direct or enveloped), both when both are
// true, quiet when they are false, and per-field warnings for bad types.
func TestEvaluateKernelReachability(t *testing.T) {
	cases := []struct {
		name         string
		raw          json.RawMessage
		wantAlerts   int
		wantWarnings int
	}{
		{
			name:       "reboot required with a package",
			raw:        json.RawMessage(`{"rebootRequired":true,"rebootPackages":["linux-image-6.8.0-45-generic"],"release":"6.8.0-44-generic"}`),
			wantAlerts: 1,
		},
		{
			name:       "both flags",
			raw:        json.RawMessage(`{"rebootRequired":true,"kernelUpdatePending":true,"release":"6.8.0-44","newestInstalledKernel":"6.8.0-45"}`),
			wantAlerts: 2,
		},
		{
			name:       "summary reboot required",
			raw:        json.RawMessage(`{"summary":{"rebootRequired":true}}`),
			wantAlerts: 1,
		},
		{
			name:       "summary kernel update pending",
			raw:        json.RawMessage(`{"summary":{"kernelUpdatePending":true},"release":"6.8.0-44","newestInstalledKernel":"6.8.0-45"}`),
			wantAlerts: 1,
		},
		{
			name:       "kernel envelope",
			raw:        json.RawMessage(`{"kernel":{"rebootRequired":true}}`),
			wantAlerts: 1,
		},
		{
			name:       "data envelope",
			raw:        json.RawMessage(`{"data":{"kernelUpdatePending":true,"release":"6.8.0-44"}}`),
			wantAlerts: 1,
		},
		{
			name: "both flags false",
			raw:  json.RawMessage(`{"rebootRequired":false,"kernelUpdatePending":false}`),
		},
		{
			name: "empty object",
			raw:  json.RawMessage(`{}`),
		},
		{
			name: "null is quiet",
			raw:  json.RawMessage(`null`),
		},
		{
			name: "empty is quiet",
			raw:  json.RawMessage(``),
		},
		{
			name:         "not json",
			raw:          json.RawMessage(`"not json`),
			wantWarnings: 1,
		},
		{
			name:         "wrong-typed flag and packages",
			raw:          json.RawMessage(`{"rebootRequired":"yes","rebootPackages":"x"}`),
			wantWarnings: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			alerts, warnings := kernelAlerts(t, tc.raw)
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

// TestEvaluateKernelKinds pins that both flags produce exactly one alert of
// their own kind, with the warning severity and the kernel source.
func TestEvaluateKernelKinds(t *testing.T) {
	alerts, warnings := kernelAlerts(t,
		json.RawMessage(`{"rebootRequired":true,"kernelUpdatePending":true,"release":"6.8.0-44","newestInstalledKernel":"6.8.0-45"}`))
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none", warnings)
	}
	if len(alerts) != 2 {
		t.Fatalf("alerts = %+v, want one per kind", alerts)
	}
	kinds := map[string]bool{}
	for _, alert := range alerts {
		if alert.Severity != SeverityWarning || alert.Source != "kernel" {
			t.Fatalf("alert = %+v, want a warning from kernel", alert)
		}
		kinds[alert.Kind] = true
	}
	if !kinds[KindRebootRequired] || !kinds[KindKernelUpdatePending] {
		t.Fatalf("kinds = %v, want %q and %q", kinds, KindRebootRequired, KindKernelUpdatePending)
	}
}

// TestEvaluateKernelMessages pins the exact text: the package cap with its
// remainder, and the kernel update message degrading as release/newest empty.
func TestEvaluateKernelMessages(t *testing.T) {
	cases := []struct {
		name    string
		raw     json.RawMessage
		kind    string
		message string
	}{
		{
			name:    "reboot without packages",
			raw:     json.RawMessage(`{"rebootRequired":true}`),
			kind:    KindRebootRequired,
			message: "Reboot required",
		},
		{
			name:    "reboot with one package",
			raw:     json.RawMessage(`{"rebootRequired":true,"rebootPackages":["linux-image-6.8.0-45-generic"]}`),
			kind:    KindRebootRequired,
			message: "Reboot required (packages: linux-image-6.8.0-45-generic)",
		},
		{
			name:    "reboot keeps three packages and counts the rest",
			raw:     json.RawMessage(`{"rebootRequired":true,"rebootPackages":["linux-image-6.8.0-45","linux-headers-6.8.0-45","libc6","systemd"]}`),
			kind:    KindRebootRequired,
			message: "Reboot required (packages: linux-image-6.8.0-45, linux-headers-6.8.0-45, libc6) (+1 more)",
		},
		{
			name:    "update with release and newest",
			raw:     json.RawMessage(`{"kernelUpdatePending":true,"release":"6.8.0-44","newestInstalledKernel":"6.8.0-45"}`),
			kind:    KindKernelUpdatePending,
			message: "Kernel update pending: running 6.8.0-44, newest installed 6.8.0-45",
		},
		{
			name:    "update with release only",
			raw:     json.RawMessage(`{"kernelUpdatePending":true,"release":"6.8.0-44"}`),
			kind:    KindKernelUpdatePending,
			message: "Kernel update pending: running 6.8.0-44",
		},
		{
			name:    "update without release",
			raw:     json.RawMessage(`{"kernelUpdatePending":true}`),
			kind:    KindKernelUpdatePending,
			message: "Kernel update pending",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			alerts, warnings := kernelAlerts(t, tc.raw)
			if len(warnings) != 0 {
				t.Fatalf("warnings = %v, want none", warnings)
			}
			if len(alerts) != 1 {
				t.Fatalf("alerts = %+v, want one", alerts)
			}
			if alerts[0].Kind != tc.kind || alerts[0].Message != tc.message {
				t.Fatalf("alert = %+v, want %q %q", alerts[0], tc.kind, tc.message)
			}
		})
	}
}

// TestEvaluateKernelNoCrossHostLeakage seeds a host needing a reboot and a
// clean host in one snapshot: only the first one alerts.
func TestEvaluateKernelNoCrossHostLeakage(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha","datacenter":"dc-1"}`)
	seedSection(t, store, "node-a", sectionKernel,
		json.RawMessage(`{"rebootRequired":true,"kernelUpdatePending":true,"release":"6.8.0-44","newestInstalledKernel":"6.8.0-45"}`))

	seedHost(t, store, `{"id":"node-b","name":"beta","datacenter":"dc-1"}`)
	seedSection(t, store, "node-b", sectionKernel,
		json.RawMessage(`{"rebootRequired":false,"kernelUpdatePending":false,"release":"6.8.0-45"}`))

	rec, body := getAlerts(t, api)
	if rec.Code != 200 {
		t.Fatalf("GET /api/alerts = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Warnings) != 0 {
		t.Fatalf("warnings = %v, want none", body.Warnings)
	}
	if len(body.Alerts) != 2 {
		t.Fatalf("alerts = %+v, want exactly the two from node-a", body.Alerts)
	}
	for _, alert := range body.Alerts {
		if alert.HostID != "node-a" || alert.Hostname != "alpha" {
			t.Fatalf("alert = %+v, want it on node-a/alpha", alert)
		}
	}
	if body.Totals != (Totals{Warning: 2, Hosts: 1}) {
		t.Fatalf("totals = %+v, want two warnings on one host", body.Totals)
	}
}

// TestKernelKindsAreAlertKinds keeps the new kinds mutable: a kind missing from
// alertKinds could never be silenced or acknowledged.
func TestKernelKindsAreAlertKinds(t *testing.T) {
	for _, kind := range []string{KindRebootRequired, KindKernelUpdatePending} {
		if !isAlertKind(kind) {
			t.Fatalf("isAlertKind(%q) = false, want true", kind)
		}
	}
}

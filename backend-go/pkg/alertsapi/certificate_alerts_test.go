package alertsapi

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// certNow is the fixed clock every certificate rule test evaluates against.
var certNow = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

// certMeta is the host identity the rule must copy into every alert.
var certMeta = hostMeta{hostID: "host-1", hostname: "web-1", datacenter: "dc-1"}

// ingressSection wraps already-rendered certificate entries in the cached
// ingress payload shape emitted by the network/ingress plugin.
func ingressSection(certs ...string) json.RawMessage {
	return json.RawMessage(`{"certificates":[` + strings.Join(certs, ",") + `],"routes":[],"warnings":[]}`)
}

// ingressCert renders one certificate entry. A zero notAfter is rendered as
// the JSON zero time, which decodes back to a zero time.
func ingressCert(t *testing.T, path, cn string, notAfter time.Time) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"path": path, "subjectCn": cn, "notAfter": notAfter})
	if err != nil {
		t.Fatalf("marshal certificate: %v", err)
	}
	return string(raw)
}

func TestEvaluateIngress(t *testing.T) {
	const path = "/etc/letsencrypt/live/app/fullchain.pem"
	cn := "app.example.com"

	cases := []struct {
		name       string
		raw        json.RawMessage
		wantAlerts []string
		wantWarn   int
		wantMsg    string
	}{
		{
			name:       "expired is critical",
			raw:        ingressSection(ingressCert(t, path, cn, certNow.Add(-time.Hour))),
			wantAlerts: []string{"critical/certificate_expiry/" + cn},
			wantMsg:    "certificate " + cn + " expired (" + path + ")",
		},
		{
			name:       "path identity omits the redundant path suffix",
			raw:        ingressSection(ingressCert(t, path, "", certNow.Add(-time.Hour))),
			wantAlerts: []string{"critical/certificate_expiry/" + path},
			wantMsg:    "certificate " + path + " expired",
		},
		{
			name:       "one day is critical",
			raw:        ingressSection(ingressCert(t, path, cn, certNow.Add(24*time.Hour))),
			wantAlerts: []string{"critical/certificate_expiry/" + cn},
			wantMsg:    "expires in 1 day",
		},
		{
			name:       "six days is critical",
			raw:        ingressSection(ingressCert(t, path, cn, certNow.Add(6*24*time.Hour))),
			wantAlerts: []string{"critical/certificate_expiry/" + cn},
			wantMsg:    "expires in 6 days",
		},
		{
			name:       "exactly seven days is critical",
			raw:        ingressSection(ingressCert(t, path, cn, certNow.Add(7*24*time.Hour))),
			wantAlerts: []string{"critical/certificate_expiry/" + cn},
			wantMsg:    "expires in 7 days",
		},
		{
			name:       "seven days and one second is a warning",
			raw:        ingressSection(ingressCert(t, path, cn, certNow.Add(7*24*time.Hour+time.Second))),
			wantAlerts: []string{"warning/certificate_expiry/" + cn},
			wantMsg:    "expires in 7 days",
		},
		{
			name:       "twelve hours is critical and says less than a day",
			raw:        ingressSection(ingressCert(t, path, cn, certNow.Add(12*time.Hour))),
			wantAlerts: []string{"critical/certificate_expiry/" + cn},
			wantMsg:    "expires in less than a day",
		},
		{
			name:       "ten days is a warning",
			raw:        ingressSection(ingressCert(t, path, cn, certNow.Add(10*24*time.Hour))),
			wantAlerts: []string{"warning/certificate_expiry/" + cn},
			wantMsg:    "expires in 10 days",
		},
		{
			name:       "exactly twenty-one days is a warning",
			raw:        ingressSection(ingressCert(t, path, cn, certNow.Add(21*24*time.Hour))),
			wantAlerts: []string{"warning/certificate_expiry/" + cn},
			wantMsg:    "expires in 21 days",
		},
		{
			name: "twenty-one days and one second is quiet",
			raw:  ingressSection(ingressCert(t, path, cn, certNow.Add(21*24*time.Hour+time.Second))),
		},
		{
			name: "twenty-two days is quiet",
			raw:  ingressSection(ingressCert(t, path, cn, certNow.Add(22*24*time.Hour))),
		},
		{
			name: "thirty days is quiet",
			raw:  ingressSection(ingressCert(t, path, cn, certNow.Add(30*24*time.Hour))),
		},
		{
			name:       "ingress envelope is unwrapped",
			raw:        json.RawMessage(`{"ingress":` + string(ingressSection(ingressCert(t, path, cn, certNow.Add(6*24*time.Hour)))) + `}`),
			wantAlerts: []string{"critical/certificate_expiry/" + cn},
		},
		{
			name:       "data envelope is unwrapped",
			raw:        json.RawMessage(`{"data":` + string(ingressSection(ingressCert(t, path, cn, certNow.Add(10*24*time.Hour)))) + `}`),
			wantAlerts: []string{"warning/certificate_expiry/" + cn},
		},
		{
			name:     "malformed payload is one warning",
			raw:      json.RawMessage(`{not json`),
			wantWarn: 1,
		},
		{
			name:     "empty payload is one warning",
			raw:      json.RawMessage(``),
			wantWarn: 1,
		},
		{
			name:     "whitespace payload is one warning",
			raw:      json.RawMessage("  \n\t "),
			wantWarn: 1,
		},
		{
			name:     "not an object is one warning",
			raw:      json.RawMessage(`42`),
			wantWarn: 1,
		},
		{
			name:     "certificates field is not a list",
			raw:      json.RawMessage(`{"certificates":42}`),
			wantWarn: 1,
		},
		{
			name:     "malformed certificate entry is skipped with a warning",
			raw:      json.RawMessage(`{"certificates":[42]}`),
			wantWarn: 1,
		},
		{
			name:     "certificate without notAfter is skipped with a warning",
			raw:      json.RawMessage(`{"certificates":[{"path":"` + path + `","subjectCn":"` + cn + `"}]}`),
			wantWarn: 1,
		},
		{
			name:     "certificate without identity is skipped with a warning",
			raw:      json.RawMessage(`{"certificates":[{"notAfter":"2026-06-02T12:00:00Z"}]}`),
			wantWarn: 1,
		},
		{
			name: "null payload is quiet",
			raw:  json.RawMessage(`null`),
		},
		{
			name: "object without certificates is quiet",
			raw:  json.RawMessage(`{"routes":[]}`),
		},
		{
			name: "two identities are two alerts",
			raw: ingressSection(
				ingressCert(t, "/etc/letsencrypt/live/a/fullchain.pem", "a.example.com", certNow.Add(6*24*time.Hour)),
				ingressCert(t, "/etc/letsencrypt/live/b/fullchain.pem", "b.example.com", certNow.Add(10*24*time.Hour)),
			),
			wantAlerts: []string{"critical/certificate_expiry/a.example.com", "warning/certificate_expiry/b.example.com"},
		},
		{
			name: "archive duplicate keeps the newest notAfter",
			raw: ingressSection(
				ingressCert(t, "/etc/letsencrypt/live/app/fullchain.pem", cn, certNow.Add(10*24*time.Hour)),
				ingressCert(t, "/etc/letsencrypt/archive/app/cert1.pem", cn, certNow.Add(24*time.Hour)),
			),
			wantAlerts: []string{"warning/certificate_expiry/" + cn},
			wantMsg:    "expires in 10 days",
		},
		{
			name: "archive duplicate in reverse order still keeps the newest",
			raw: ingressSection(
				ingressCert(t, "/etc/letsencrypt/archive/app/cert1.pem", cn, certNow.Add(-time.Hour)),
				ingressCert(t, "/etc/letsencrypt/live/app/fullchain.pem", cn, certNow.Add(30*24*time.Hour)),
			),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			alerts, warnings := evaluateIngress(certMeta, tc.raw, certNow)
			if alerts == nil || warnings == nil {
				t.Fatalf("alerts = %v warnings = %v, want non-nil slices", alerts, warnings)
			}
			if got := strings.Join(alertKeys(alerts), " "); got != strings.Join(tc.wantAlerts, " ") {
				t.Fatalf("alerts = %q, want %q", got, strings.Join(tc.wantAlerts, " "))
			}
			if len(warnings) != tc.wantWarn {
				t.Fatalf("warnings = %v, want %d", warnings, tc.wantWarn)
			}
			for _, alert := range alerts {
				if alert.HostID != certMeta.hostID || alert.Hostname != certMeta.hostname || alert.Datacenter != certMeta.datacenter {
					t.Fatalf("alert lost host metadata: %+v", alert)
				}
				if alert.Kind != KindCertificateExpiry {
					t.Fatalf("alert kind = %q, want %q", alert.Kind, KindCertificateExpiry)
				}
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

// TestEvaluateIngressThroughEvaluate pins the section key: a cached ingress
// payload reaches the certificate rule through the normal sections map.
func TestEvaluateIngressThroughEvaluate(t *testing.T) {
	raw := ingressSection(ingressCert(t, "/etc/letsencrypt/live/app/fullchain.pem", "app.example.com", time.Now().Add(6*24*time.Hour)))
	alerts, warnings := Evaluate(testHost("node-a", "alpha", ""), map[string]json.RawMessage{sectionIngress: raw})
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none", warnings)
	}
	if len(alerts) != 1 || alerts[0].Kind != KindCertificateExpiry || alerts[0].Severity != SeverityCritical {
		t.Fatalf("alerts = %+v, want one critical certificate expiry", alerts)
	}

	alerts, warnings = Evaluate(testHost("node-a", "alpha", ""), map[string]json.RawMessage{sectionIngress: json.RawMessage(`{not json`)})
	if len(alerts) != 0 || len(warnings) != 1 {
		t.Fatalf("malformed ingress: alerts = %v warnings = %v, want none and one warning", alerts, warnings)
	}
}

// TestEvaluatedSectionsIncludeIngress guards the per-host section read list: a
// section missing there is invisible to every rule.
func TestEvaluatedSectionsIncludeIngress(t *testing.T) {
	for _, section := range evaluatedSections {
		if section == sectionIngress {
			return
		}
	}
	t.Fatalf("evaluatedSections = %v, want %q", evaluatedSections, sectionIngress)
}

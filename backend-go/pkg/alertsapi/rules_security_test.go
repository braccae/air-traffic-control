package alertsapi

import (
	"encoding/json"
	"testing"
)

// securityRow is one finding row rendered into a cached security section.
type securityRow struct {
	severity string
	title    string
}

// securitySection renders the cached system/security State with the given
// summary counts, finding rows and truncated flag. The extra fields are noise
// the rule must ignore.
func securitySection(t *testing.T, critical, warning, info int, truncated bool, rows ...securityRow) json.RawMessage {
	t.Helper()
	findings := make([]map[string]string, 0, len(rows))
	for _, row := range rows {
		findings = append(findings, map[string]string{
			"severity": row.severity,
			"category": "ssh",
			"title":    row.title,
			"detail":   "ignored by the rule",
			"source":   "sshd_config",
		})
	}
	raw, err := json.Marshal(map[string]any{
		"summary": map[string]int{
			"findings": critical + warning + info,
			"critical": critical,
			"warning":  warning,
			"info":     info,
			"checks":   7,
		},
		"findings":  findings,
		"truncated": truncated,
		"warnings":  []string{"ssh: a plugin warning the rule must not alert on"},
	})
	if err != nil {
		t.Fatalf("marshal security section: %v", err)
	}
	return raw
}

// securityAlerts evaluates one cached security payload for a standard host.
func securityAlerts(t *testing.T, raw json.RawMessage) ([]Alert, []string) {
	t.Helper()
	return Evaluate(testHost("node-a", "alpha", "dc-1"), map[string]json.RawMessage{sectionSecurity: raw})
}

// TestEvaluateSecurityCriticalAndWarning covers both kinds at once: one alert
// per severity, the exact source and the title lists in payload order.
func TestEvaluateSecurityCriticalAndWarning(t *testing.T) {
	raw := securitySection(t, 2, 1, 3, false,
		securityRow{"critical", "root SSH login is unrestricted"},
		securityRow{"warning", "SSH password authentication is enabled"},
		securityRow{"critical", "world-writable /etc/shadow"},
		securityRow{"info", "SSH agent forwarding is enabled"},
	)
	alerts, warnings := securityAlerts(t, raw)
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none", warnings)
	}
	want := []struct{ severity, kind, source, message string }{
		{SeverityCritical, KindSecurityCritical, "posture",
			"2 critical security findings: root SSH login is unrestricted; world-writable /etc/shadow"},
		{SeverityWarning, KindSecurityWarning, "posture",
			"1 warning security finding: SSH password authentication is enabled"},
	}
	if len(alerts) != len(want) {
		t.Fatalf("alerts = %+v, want %d", alerts, len(want))
	}
	for i, w := range want {
		got := alerts[i]
		if got.Severity != w.severity || got.Kind != w.kind || got.Source != w.source || got.Message != w.message {
			t.Fatalf("alert %d = %+v, want %+v", i, got, w)
		}
	}
}

// TestEvaluateSecurityTruncated pins the "and m more" suffix and the truncated
// marker: the count comes from the summary, not the two rows shown.
func TestEvaluateSecurityTruncated(t *testing.T) {
	raw := securitySection(t, 5, 0, 0, true,
		securityRow{"critical", "a"},
		securityRow{"critical", "b"},
	)
	alerts, warnings := securityAlerts(t, raw)
	if len(warnings) != 0 || len(alerts) != 1 {
		t.Fatalf("alerts = %v warnings = %v, want one alert and no warnings", alerts, warnings)
	}
	if got, want := alerts[0].Message, "5 critical security findings: a; b; and 3 more (list truncated)"; got != want {
		t.Fatalf("message = %q, want %q", got, want)
	}
}

// TestEvaluateSecurityCapsTitles shows at most three distinct non-empty
// titles, skipping blanks and duplicates, while m stays the summary remainder.
func TestEvaluateSecurityCapsTitles(t *testing.T) {
	raw := securitySection(t, 5, 0, 0, false,
		securityRow{"critical", "a"},
		securityRow{"critical", ""},
		securityRow{"critical", "a"},
		securityRow{"critical", "b"},
		securityRow{"critical", "c"},
		securityRow{"critical", "d"},
	)
	alerts, _ := securityAlerts(t, raw)
	if len(alerts) != 1 {
		t.Fatalf("alerts = %+v, want one", alerts)
	}
	if got, want := alerts[0].Message, "5 critical security findings: a; b; c; and 2 more"; got != want {
		t.Fatalf("message = %q, want %q", got, want)
	}
}

// TestEvaluateSecurityWithoutRows keeps the count-only shape: no colon and no
// titles when the summary counts a finding the rows do not list.
func TestEvaluateSecurityWithoutRows(t *testing.T) {
	alerts, warnings := securityAlerts(t, securitySection(t, 1, 0, 0, false))
	if len(warnings) != 0 || len(alerts) != 1 {
		t.Fatalf("alerts = %v warnings = %v, want one alert and no warnings", alerts, warnings)
	}
	if got, want := alerts[0].Message, "1 critical security finding"; got != want {
		t.Fatalf("message = %q, want %q", got, want)
	}
}

// TestEvaluateSecurityDuplicateTitles counts distinct titles only, so the
// remainder still reflects the summary.
func TestEvaluateSecurityDuplicateTitles(t *testing.T) {
	raw := securitySection(t, 2, 0, 0, false,
		securityRow{"critical", "same"},
		securityRow{"critical", "same"},
	)
	alerts, _ := securityAlerts(t, raw)
	if len(alerts) != 1 {
		t.Fatalf("alerts = %+v, want one", alerts)
	}
	if got, want := alerts[0].Message, "2 critical security findings: same; and 1 more"; got != want {
		t.Fatalf("message = %q, want %q", got, want)
	}
}

// TestEvaluateSecurityQuiet covers the payloads that never alert: info-only
// findings, zero summary counts even with a critical row, and an absent
// section.
func TestEvaluateSecurityQuiet(t *testing.T) {
	cases := []struct {
		name     string
		sections map[string]json.RawMessage
	}{
		{
			name: "info findings",
			sections: map[string]json.RawMessage{
				sectionSecurity: securitySection(t, 0, 0, 2, false,
					securityRow{"info", "one"}, securityRow{"info", "two"}),
			},
		},
		{
			name: "summary zeros with a critical row",
			sections: map[string]json.RawMessage{
				sectionSecurity: securitySection(t, 0, 0, 0, false,
					securityRow{"critical", "the summary is authoritative"}),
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

// TestEvaluateSecurityUndecodable pins the one warning for every payload that
// is not a JSON object, including null, an array, an empty blob and a
// wrong-typed summary.
func TestEvaluateSecurityUndecodable(t *testing.T) {
	for _, raw := range []json.RawMessage{
		json.RawMessage(`{not json`),
		json.RawMessage(`[]`),
		json.RawMessage(`null`),
		json.RawMessage(``),
		json.RawMessage(`"posture"`),
		json.RawMessage(`{"summary":{"critical":"two"}}`),
	} {
		alerts, warnings := securityAlerts(t, raw)
		if len(alerts) != 0 {
			t.Fatalf("alerts(%q) = %v, want none", raw, alerts)
		}
		if len(warnings) != 1 || warnings[0] != "security: cannot decode cached payload" {
			t.Fatalf("warnings(%q) = %v, want the decode warning", raw, warnings)
		}
	}
}

// TestSecurityKindsAreAlertKinds keeps the new kinds mutable: a kind missing
// from alertKinds could never be silenced or acknowledged.
func TestSecurityKindsAreAlertKinds(t *testing.T) {
	for _, kind := range []string{KindSecurityCritical, KindSecurityWarning} {
		if !isAlertKind(kind) {
			t.Fatalf("isAlertKind(%q) = false, want true", kind)
		}
	}
}

package ufw_test

import (
	"testing"

	"air-traffic-control/backend/plugins/firewall/ufw"
)

func TestParseUfwStatus_NumberedRules(t *testing.T) {
	raw := `Status: active

To                         Action      From
--                         ------      ----
[ 1] 22/tcp                ALLOW IN    Anywhere
[ 2] 80/tcp                ALLOW IN    Anywhere (v6)
[ 3] 53/udp                ALLOW OUT   Anywhere                   # DNS out
[ 4] 8080/tcp              DENY IN     10.0.0.0/8
[ 5] 9000/tcp              REJECT IN   192.168.1.0/24
[ 6] 9100/tcp              LIMIT IN    Anywhere
[ 7] 22/tcp on eth0        ALLOW IN    Anywhere
[ 8] 25/tcp                ALLOW       Anywhere
`
	status, rules := ufw.ParseUfwStatus(raw)
	if status != "active" {
		t.Fatalf("expected active status, got %q", status)
	}
	if len(rules) != 8 {
		t.Fatalf("expected 8 rules, got %d: %+v", len(rules), rules)
	}

	byID := map[string]ufw.ParsedFirewallRule{}
	for _, r := range rules {
		byID[r.ID] = r
	}

	if r := byID["ufw-1"]; r.Port != "22" || r.Proto != "tcp" || r.Source != "0.0.0.0/0" || r.Policy != "ACCEPT" || r.Chain != "INPUT" {
		t.Errorf("unexpected rule 1: %+v", r)
	}
	if r := byID["ufw-2"]; r.Source != "0.0.0.0/0" {
		t.Errorf("expected Anywhere (v6) to normalize to 0.0.0.0/0, got %+v", r)
	}
	if r := byID["ufw-3"]; r.Chain != "OUTPUT" || r.Comment != "DNS out" || r.Port != "53" || r.Proto != "udp" {
		t.Errorf("unexpected rule 3: %+v", r)
	}
	if r := byID["ufw-4"]; r.Policy != "DROP" || r.Source != "10.0.0.0/8" {
		t.Errorf("unexpected rule 4: %+v", r)
	}
	if r := byID["ufw-5"]; r.Policy != "REJECT" {
		t.Errorf("unexpected rule 5: %+v", r)
	}
	if r := byID["ufw-6"]; r.Policy != "ACCEPT" {
		t.Errorf("unexpected rule 6: %+v", r)
	}
	if r := byID["ufw-7"]; r.Interface != "eth0" || r.Port != "22" {
		t.Errorf("unexpected rule 7: %+v", r)
	}
	if r := byID["ufw-8"]; r.Comment != "UFW ALLOW 25/tcp from 0.0.0.0/0" {
		t.Errorf("expected synthesized comment, got %+v", r)
	}
}

func TestParseUfwStatus_VerboseRulesWithoutNumbers(t *testing.T) {
	raw := `Status: active
Logging: on (low)
Default: deny (incoming), allow (outgoing), disabled (routed)
New profiles: skip

To                         Action      From
--                         ------      ----
80/tcp                     ALLOW IN    203.0.113.5
443/tcp                    ALLOW IN    Anywhere                   #
`
	status, rules := ufw.ParseUfwStatus(raw)
	if status != "active" {
		t.Fatalf("expected active status, got %q", status)
	}
	if len(rules) != 2 {
		t.Fatalf("expected 2 rules, got %d: %+v", len(rules), rules)
	}
	if rules[0].ID != "ufw-1" || rules[0].Source != "203.0.113.5" {
		t.Errorf("unexpected first rule: %+v", rules[0])
	}
	// Empty source after comment stripping falls back to the wildcard.
	if rules[1].ID != "ufw-2" || rules[1].Source != "0.0.0.0/0" || rules[1].Comment != "UFW ALLOW IN 443/tcp from 0.0.0.0/0" {
		t.Errorf("unexpected second rule: %+v", rules[1])
	}
}

func TestParseUfwStatus_InactiveAndMalformed(t *testing.T) {
	raw := `Status: inactive

To                         Action      From
--                         ------      ----
not a rule line at all
22/tcp                     ALLOW IN    Anywhere
`
	status, rules := ufw.ParseUfwStatus(raw)
	if status != "inactive" {
		t.Fatalf("expected inactive status, got %q", status)
	}
	if len(rules) != 1 || rules[0].Port != "22" {
		t.Fatalf("expected only the well-formed rule, got %+v", rules)
	}
}

func TestParseUfwStatus_NoRulesSection(t *testing.T) {
	status, rules := ufw.ParseUfwStatus("Status: active\n")
	if status != "active" {
		t.Fatalf("expected active status, got %q", status)
	}
	if len(rules) != 0 {
		t.Fatalf("expected no rules without a rules section, got %+v", rules)
	}

	status, rules = ufw.ParseUfwStatus("")
	if status != "inactive" || len(rules) != 0 {
		t.Fatalf("expected inactive with no rules for empty input, got %q %+v", status, rules)
	}
}

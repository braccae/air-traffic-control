package readonlyapi

import (
	"testing"
)

// TestParseFirewallListAllEdgeCases pins the zone/source parsing, the rich-rule
// section reset, reject policies and the no-tailscale rule branch.
func TestParseFirewallListAllEdgeCases(t *testing.T) {
	activeZones := "  target: default\n" +
		"public (active)\n  interfaces: eth0\n" +
		"trusted (active)\n  sources: 10.0.0.0/8 192.168.0.0/16"
	listAll := "public (active)\n" +
		"  services: ssh\n" +
		"  rich rules:\n" +
		"\trule family=\"ipv4\" protocol value=\"icmp\" accept\n" +
		"\trule family=\"ipv4\" source address=\"10.0.0.0/8\" reject\n" +
		"next section without indent\n"

	parsed := parseFirewallListAll(listAll, activeZones)
	if got := parsed.Zones["public"].Interfaces; len(got) != 1 || got[0] != "eth0" {
		t.Errorf("public interfaces = %v", got)
	}
	if got := parsed.Zones["trusted"].Sources; len(got) != 2 || got[0] != "10.0.0.0/8" {
		t.Errorf("trusted sources = %v", got)
	}
	if len(parsed.RichRules) != 2 {
		t.Fatalf("rich rules = %v", parsed.RichRules)
	}
	policies := map[string]string{}
	for _, rule := range parsed.Rules {
		if rule.RawRule != "" {
			policies[rule.RawRule] = rule.Policy
		}
	}
	if len(policies) != 2 || policies[parsed.RichRules[1]] != "REJECT" {
		t.Errorf("rich rule policies = %v", policies)
	}
	for _, rule := range parsed.Rules {
		if rule.ID == "fw-ts" {
			t.Errorf("no tailscale rule expected without tailscale0: %+v", rule)
		}
	}
}

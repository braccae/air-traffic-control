package firewalld

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseFirewallListAll(t *testing.T) {
	t.Run("full output", func(t *testing.T) {
		listAll := strings.Join([]string{
			"public (active)",
			"  target: default",
			"  interfaces: eth0 eth1",
			"  sources: 10.0.0.0/8 192.168.0.0/16",
			"  services: ssh http",
			"  ports: 8080/tcp 9000 5353/udp",
			"  rich rules:",
			`    rule family="ipv4" source address="1.2.3.4" accept`,
			`    rule family="ipv6" source address="::1" accept`,
			"masquerade: true",
			"  forward-ports: port=8080:proto=tcp:toport=80",
			"    port=9090:proto=udp:toport=90",
			"trusted",
			"  interfaces: tailscale0",
		}, "\n")
		zonesRaw := strings.Join([]string{
			"public",
			"  interfaces: eth0 eth1",
			"  sources: 10.0.0.0/8",
			"trusted",
			"  interfaces: tailscale0",
		}, "\n")

		zones, services, ports, _, rules, forwardPorts, masquerade := parseFirewallListAll(listAll, zonesRaw)

		public, ok := zones["public"].(map[string][]string)
		if !ok {
			t.Fatalf("public zone is %T, want map[string][]string", zones["public"])
		}
		if !reflect.DeepEqual(public["interfaces"], []string{"eth0", "eth1"}) {
			t.Errorf("public interfaces = %v", public["interfaces"])
		}

		if !reflect.DeepEqual(services, []string{"ssh", "http"}) {
			t.Errorf("services = %v", services)
		}
		if !reflect.DeepEqual(ports, []string{"8080/tcp", "9000", "5353/udp"}) {
			t.Errorf("ports = %v", ports)
		}
		if !masquerade {
			t.Errorf("expected masquerade=true")
		}
		wantForward := []ForwardPort{
			{Port: "8080", Proto: "tcp", ToPort: "80"},
			{Port: "9090", Proto: "udp", ToPort: "90"},
		}
		if !reflect.DeepEqual(forwardPorts, wantForward) {
			t.Errorf("forward ports = %+v, want %+v", forwardPorts, wantForward)
		}

		if len(rules) != 6 {
			t.Fatalf("expected 6 parsed rules, got %d: %+v", len(rules), rules)
		}
		if rules[0].ID != "fw-ts" || rules[0].Interface != "tailscale0" {
			t.Errorf("unexpected tailscale rule: %+v", rules[0])
		}
		if rules[5].Port != "5353" || rules[5].Proto != "udp" {
			t.Errorf("unexpected udp port rule: %+v", rules[5])
		}
	})

	t.Run("internal zone trusts tailscale", func(t *testing.T) {
		_, _, _, _, rules, _, _ := parseFirewallListAll(
			"internal (active)\n  interfaces: tailscale0\n",
			"internal\n  interfaces: tailscale0\n",
		)
		if len(rules) != 1 || rules[0].ID != "fw-ts" {
			t.Fatalf("expected the tailscale rule from the internal zone, got %+v", rules)
		}
	})

	t.Run("sudo error is not a zone", func(t *testing.T) {
		zones, services, ports, _, rules, _, _ := parseFirewallListAll(
			"sudo: firewall-cmd: command not found",
			"sudo: firewall-cmd: command not found",
		)
		if len(zones) != 0 {
			t.Fatalf("sudo error parsed as zones: %+v", zones)
		}
		if len(services) != 0 || len(ports) != 0 || len(rules) != 0 {
			t.Errorf("error output produced data: services=%v ports=%v rules=%v", services, ports, rules)
		}
	})

	t.Run("daemon not running is not a zone", func(t *testing.T) {
		zones, _, _, _, _, _, _ := parseFirewallListAll(
			"FirewallD is not running",
			"FirewallD is not running",
		)
		if len(zones) != 0 {
			t.Fatalf("not-running message parsed as a zone: %+v", zones)
		}
	})

	t.Run("no trusted interface", func(t *testing.T) {
		_, _, _, _, rules, _, _ := parseFirewallListAll(
			"public (active)\n  interfaces: eth0\n",
			"public\n  interfaces: eth0\n",
		)
		if len(rules) != 0 {
			t.Fatalf("expected no rules, got %+v", rules)
		}
	})
}

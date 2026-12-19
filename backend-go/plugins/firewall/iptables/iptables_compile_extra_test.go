package iptables_test

import (
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/firewall/iptables"
)

func TestCompile_PortActionBranches(t *testing.T) {
	p := iptables.New()
	facts := plugin.HostFacts{NodeID: "node1", OSFamily: "linux"}

	if _, err := p.Compile(facts, "allow_port", map[string]any{}); err == nil {
		t.Fatal("expected a missing port to fail validation")
	}
	if _, err := p.Compile(facts, "allow_port", map[string]any{"port": "not-a-port"}); err == nil {
		t.Fatal("expected a malformed port to fail normalization")
	}

	// Protocol inferred from the "port/proto" suffix.
	task, err := p.Compile(facts, "allow_port", map[string]any{"port": "443/tcp"})
	if err != nil {
		t.Fatalf("Compile 443/tcp: %v", err)
	}
	if got := task.Steps[0].Params["protocol"]; got != "tcp" {
		t.Errorf("protocol from port suffix = %v, want tcp", got)
	}

	// Protocol falls back to the plugin default when nothing supplies one.
	task, err = p.Compile(facts, "allow_port", map[string]any{"port": "80"})
	if err != nil {
		t.Fatalf("Compile 80: %v", err)
	}
	if got := task.Steps[0].Params["protocol"]; got != "tcp" {
		t.Errorf("default protocol = %v, want tcp", got)
	}

	if _, err := p.Compile(facts, "allow_port", map[string]any{"port": "80", "proto": "icmp"}); err == nil {
		t.Fatal("expected an unsupported protocol to fail")
	}

	// delete_port honors an explicit jump target.
	task, err = p.Compile(facts, "delete_port", map[string]any{"port": "8443", "jump": "REJECT"})
	if err != nil {
		t.Fatalf("Compile delete_port: %v", err)
	}
	if params := task.Steps[0].Params; params["jump"] != "REJECT" || params["state"] != "absent" {
		t.Errorf("unexpected delete_port params: %+v", params)
	}

	// allow_port with state=disabled is compiled as an absent rule.
	task, err = p.Compile(facts, "allow_port", map[string]any{"port": "80", "state": "disabled"})
	if err != nil {
		t.Fatalf("Compile disabled allow_port: %v", err)
	}
	if got := task.Steps[0].Params["state"]; got != "absent" {
		t.Errorf("state = %v, want absent", got)
	}

	// Port ranges are normalized to the iptables start:end form.
	task, err = p.Compile(facts, "allow_port", map[string]any{"port": "8000:8080"})
	if err != nil {
		t.Fatalf("Compile port range: %v", err)
	}
	if got := task.Steps[0].Params["destination_port"]; got != "8000:8080" {
		t.Errorf("destination_port = %v, want 8000:8080", got)
	}

	if _, err := p.Compile(facts, "bogus_action", nil); err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("expected an unsupported action error, got %v", err)
	}
}

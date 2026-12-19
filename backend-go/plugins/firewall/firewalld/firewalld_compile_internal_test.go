package firewalld

import (
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestCompileAllowPort(t *testing.T) {
	p := New()
	facts := plugin.HostFacts{NodeID: "node1"}

	task, err := p.Compile(facts, "allow_port", map[string]any{})
	if err != nil {
		t.Fatalf("Compile allow_port: %v", err)
	}
	if len(task.Steps) != 1 {
		t.Fatalf("expected 1 step, got %+v", task.Steps)
	}
	params := task.Steps[0].Params
	if params["port"] != "80/tcp" {
		t.Errorf("default port = %v, want 80/tcp", params["port"])
	}
	if params["state"] != "enabled" {
		t.Errorf("default state = %v, want enabled", params["state"])
	}
	if _, ok := params["zone"]; ok {
		t.Errorf("zone should be omitted when not supplied: %+v", params)
	}

	task, err = p.Compile(facts, "port", map[string]any{
		"port":  "443/udp",
		"proto": "udp",
		"state": "disabled",
		"zone":  "public",
	})
	if err != nil {
		t.Fatalf("Compile port alias: %v", err)
	}
	params = task.Steps[0].Params
	if params["port"] != "443/udp" {
		t.Errorf("port with protocol = %v, want 443/udp", params["port"])
	}
	if params["state"] != "disabled" || params["zone"] != "public" {
		t.Errorf("unexpected params: %+v", params)
	}
}

func TestCompileAllowService(t *testing.T) {
	p := New()
	facts := plugin.HostFacts{NodeID: "node1"}

	if _, err := p.Compile(facts, "allow_service", map[string]any{}); err == nil {
		t.Fatalf("expected an error when the service name is missing")
	}

	task, err := p.Compile(facts, "service", map[string]any{"service": "https"})
	if err != nil {
		t.Fatalf("Compile service alias: %v", err)
	}
	params := task.Steps[0].Params
	if params["service"] != "https" || params["state"] != "enabled" {
		t.Errorf("unexpected service params: %+v", params)
	}
	if _, ok := params["zone"]; ok {
		t.Errorf("zone should be omitted when not supplied: %+v", params)
	}

	task, err = p.Compile(facts, "allow_service", map[string]any{"service": "dns", "state": "disabled", "zone": "internal"})
	if err != nil {
		t.Fatalf("Compile allow_service: %v", err)
	}
	params = task.Steps[0].Params
	if params["state"] != "disabled" || params["zone"] != "internal" {
		t.Errorf("unexpected service params: %+v", params)
	}
}

func TestCompileForwardPortBranches(t *testing.T) {
	p := New()
	facts := plugin.HostFacts{NodeID: "node1"}

	task, err := p.Compile(facts, "forward_port", map[string]any{"port": "8080", "toport": "80"})
	if err != nil {
		t.Fatalf("Compile forward_port defaults: %v", err)
	}
	if len(task.Steps) != 2 {
		t.Fatalf("expected 2 steps for an enabled forward, got %+v", task.Steps)
	}
	if task.Steps[0].Params["zone"] != "public" {
		t.Errorf("default zone = %v, want public", task.Steps[0].Params["zone"])
	}
	pf, ok := task.Steps[1].Params["port_forward"].([]map[string]any)
	if !ok || len(pf) != 1 {
		t.Fatalf("unexpected port_forward payload: %+v", task.Steps[1].Params["port_forward"])
	}
	if pf[0]["proto"] != "tcp" {
		t.Errorf("default forward protocol = %v, want tcp", pf[0]["proto"])
	}
	if _, ok := pf[0]["toaddr"]; ok {
		t.Errorf("toaddr should be omitted when not supplied: %+v", pf[0])
	}

	task, err = p.Compile(facts, "port_forward", map[string]any{
		"port":   "8000-8010",
		"proto":  "udp",
		"toport": "90-100",
		"toaddr": "10.0.0.0/24",
		"zone":   "trusted",
		"state":  "disabled",
	})
	if err != nil {
		t.Fatalf("Compile disabled forward: %v", err)
	}
	if len(task.Steps) != 1 {
		t.Fatalf("expected 1 step for a disabled forward, got %+v", task.Steps)
	}
	if task.Steps[0].Params["state"] != "disabled" {
		t.Errorf("expected disabled state, got %+v", task.Steps[0].Params)
	}
	pf = task.Steps[0].Params["port_forward"].([]map[string]any)
	if pf[0]["toaddr"] != "10.0.0.0/24" || pf[0]["proto"] != "udp" {
		t.Errorf("unexpected disabled forward spec: %+v", pf[0])
	}

	invalid := []map[string]any{
		{"port": "  ", "toport": "80"},
		{"port": "70000", "toport": "80"},
		{"port": "8080", "proto": "icmp", "toport": "80"},
		{"port": "8080", "proto": "tcp"},
		{"port": "8080", "proto": "tcp", "toport": "0"},
		{"port": "8080", "proto": "tcp", "toport": "80", "toaddr": "not-an-ip"},
	}
	for _, opts := range invalid {
		if _, err := p.Compile(facts, "forward_port", opts); err == nil {
			t.Errorf("expected an error for forward_port options %+v", opts)
		}
	}
}

func TestCompileMasqueradeBranches(t *testing.T) {
	p := New()
	facts := plugin.HostFacts{NodeID: "node1"}

	task, err := p.Compile(facts, "toggle_masquerade", map[string]any{})
	if err != nil {
		t.Fatalf("Compile masquerade defaults: %v", err)
	}
	params := task.Steps[0].Params
	if params["zone"] != "public" || params["state"] != "enabled" {
		t.Errorf("unexpected default masquerade params: %+v", params)
	}

	task, err = p.Compile(facts, "masquerade", map[string]any{"enabled": false, "zone": "trusted"})
	if err != nil {
		t.Fatalf("Compile masquerade disable: %v", err)
	}
	if task.Steps[0].Params["state"] != "disabled" {
		t.Errorf("expected disabled state, got %+v", task.Steps[0].Params)
	}

	if _, err := p.Compile(facts, "masquerade", map[string]any{"zone": "bad zone"}); err == nil {
		t.Errorf("expected an error for an invalid zone")
	}
	if _, err := p.Compile(facts, "masquerade", map[string]any{"enabled": "maybe"}); err == nil {
		t.Errorf("expected an error for an invalid enabled value")
	}
	if _, err := p.Compile(facts, "unknown", nil); err == nil {
		t.Errorf("expected an error for an unsupported action")
	}
}

func TestValidateActionBranches(t *testing.T) {
	p := New()
	facts := plugin.HostFacts{NodeID: "node1", OSFamily: "linux"}

	cases := []struct {
		name    string
		action  string
		opts    map[string]any
		wantErr bool
	}{
		{"valid forward range", "forward_port", map[string]any{"port": "8000-8010", "proto": "udp", "toport": "90-100", "toaddr": "10.0.0.0/24"}, false},
		{"invalid forward protocol", "forward_port", map[string]any{"port": "8080", "proto": "icmp", "toport": "80"}, true},
		{"invalid forward destination port", "forward_port", map[string]any{"port": "8080", "proto": "tcp", "toport": "70000"}, true},
		{"invalid forward destination address", "forward_port", map[string]any{"port": "8080", "proto": "tcp", "toport": "80", "toaddr": "not-an-ip"}, true},
		{"valid masquerade bool", "masquerade", map[string]any{"enabled": false}, false},
		{"invalid masquerade value", "masquerade", map[string]any{"enabled": "maybe"}, true},
		{"valid service", "allow_service", map[string]any{"service": "ssh"}, false},
		{"unknown action", "does-not-exist", map[string]any{}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := p.ValidateAction(facts, tc.action, tc.opts)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateAction(%q, %+v) error = %v, wantErr %v", tc.action, tc.opts, err, tc.wantErr)
			}
		})
	}
}

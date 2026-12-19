package interfaces_test

import (
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/network/interfaces"
)

func TestInterfacesPlugin_CompileConnectDefaults(t *testing.T) {
	p := interfaces.New()
	facts := plugin.HostFacts{NodeID: "node1", OSFamily: "linux"}

	task, err := p.Compile(facts, "connect_interface", map[string]any{})
	if err != nil {
		t.Fatalf("Compile failed: %v", err)
	}
	if task.Name != "Configure network interface eth0" {
		t.Errorf("task name = %q, want %q", task.Name, "Configure network interface eth0")
	}
	if len(task.Steps) != 1 {
		t.Fatalf("expected 1 step, got %d", len(task.Steps))
	}
	step := task.Steps[0]
	if step.Module != "ansible.builtin.template" {
		t.Errorf("module = %q, want ansible.builtin.template", step.Module)
	}
	if step.Params["interface"] != "eth0" {
		t.Errorf("interface = %v, want eth0", step.Params["interface"])
	}
	if step.Params["type"] != "wireguard" {
		t.Errorf("type = %v, want wireguard", step.Params["type"])
	}
	if step.Params["become"] != true {
		t.Errorf("become = %v, want true", step.Params["become"])
	}
	for _, optional := range []string{"cidr", "gateway", "dns"} {
		if _, ok := step.Params[optional]; ok {
			t.Errorf("unexpected optional param %q in %+v", optional, step.Params)
		}
	}
}

func TestInterfacesPlugin_CompileConnectInterfaceAliasAndType(t *testing.T) {
	p := interfaces.New()
	facts := plugin.HostFacts{NodeID: "node1", OSFamily: "linux"}

	task, err := p.Compile(facts, "connect_interface", map[string]any{
		"interface": "wg1",
		"type":      "vlan",
		"cidr":      "",
		"gateway":   "",
		"dns":       "",
	})
	if err != nil {
		t.Fatalf("Compile failed: %v", err)
	}
	params := task.Steps[0].Params
	if params["interface"] != "wg1" {
		t.Errorf("interface = %v, want wg1", params["interface"])
	}
	if params["type"] != "vlan" {
		t.Errorf("type = %v, want vlan", params["type"])
	}
	for _, optional := range []string{"cidr", "gateway", "dns"} {
		if _, ok := params[optional]; ok {
			t.Errorf("empty optional %q should be omitted: %+v", optional, params)
		}
	}
}

func TestInterfacesPlugin_CompileConnectOptionalParams(t *testing.T) {
	p := interfaces.New()
	facts := plugin.HostFacts{NodeID: "node1", OSFamily: "linux"}

	task, err := p.Compile(facts, "Connect_Interface", map[string]any{
		"name":    "wg0",
		"cidr":    "10.10.0.1/24",
		"gateway": "10.10.0.254",
		"dns":     "1.1.1.1",
	})
	if err != nil {
		t.Fatalf("Compile failed: %v", err)
	}
	params := task.Steps[0].Params
	if params["cidr"] != "10.10.0.1/24" {
		t.Errorf("cidr = %v, want 10.10.0.1/24", params["cidr"])
	}
	if params["gateway"] != "10.10.0.254" {
		t.Errorf("gateway = %v, want 10.10.0.254", params["gateway"])
	}
	if params["dns"] != "1.1.1.1" {
		t.Errorf("dns = %v, want 1.1.1.1", params["dns"])
	}
}

func TestInterfacesPlugin_CompileToggleVariants(t *testing.T) {
	p := interfaces.New()
	facts := plugin.HostFacts{NodeID: "node1", OSFamily: "linux"}

	cases := []struct {
		name    string
		action  string
		opts    map[string]any
		wantCmd string
		wantErr bool
	}{
		{
			name:    "toggle alias with interface key",
			action:  "toggle",
			opts:    map[string]any{"interface": "wg0", "state": "down"},
			wantCmd: "ip link set wg0 down",
		},
		{
			name:    "missing state defaults to up",
			action:  "toggle_interface",
			opts:    map[string]any{"name": "eth0"},
			wantCmd: "ip link set eth0 up",
		},
		{
			name:    "unknown state falls back to up",
			action:  "toggle_interface",
			opts:    map[string]any{"name": "eth0", "state": "sideways"},
			wantCmd: "ip link set eth0 up",
		},
		{
			// Regression: the state was lowercased only for the comparison and
			// then emitted verbatim, producing `ip link set eth0 DOWN`, which
			// iproute2 rejects because link states are case-sensitive.
			name:    "uppercase DOWN is normalized",
			action:  "toggle_interface",
			opts:    map[string]any{"name": "eth0", "state": "DOWN"},
			wantCmd: "ip link set eth0 down",
		},
		{
			name:    "missing interface name",
			action:  "toggle_interface",
			opts:    map[string]any{},
			wantErr: true,
		},
		{
			name:    "unsupported action",
			action:  "bogus_action",
			opts:    map[string]any{"name": "eth0"},
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task, err := p.Compile(facts, tc.action, tc.opts)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got task %+v", task)
				}
				return
			}
			if err != nil {
				t.Fatalf("Compile failed: %v", err)
			}
			if len(task.Steps) != 1 {
				t.Fatalf("expected 1 step, got %d", len(task.Steps))
			}
			step := task.Steps[0]
			if step.Module != "ansible.builtin.command" {
				t.Errorf("module = %q, want ansible.builtin.command", step.Module)
			}
			if step.Params["cmd"] != tc.wantCmd {
				t.Errorf("cmd = %v, want %q", step.Params["cmd"], tc.wantCmd)
			}
			if step.Params["become"] != true {
				t.Errorf("become = %v, want true", step.Params["become"])
			}
		})
	}
}

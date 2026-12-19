package ufw_test

import (
	"context"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/plugins/firewall/ufw"
)

var ufwFacts = plugin.HostFacts{NodeID: "node1", OSFamily: "linux"}

func compileUfw(t *testing.T, action string, opts map[string]any) plugin.TaskSpec {
	t.Helper()
	task, err := ufw.New().Compile(ufwFacts, action, opts)
	if err != nil {
		t.Fatalf("Compile(%q, %v) failed: %v", action, opts, err)
	}
	return task
}

func TestCompile_PortNormalization(t *testing.T) {
	cases := []struct {
		port string
		want string
	}{
		{"80/tcp", "80"},
		{"443", "443"},
		{"8000:8080", "8000:8080"},
		{"8000-8080", "8000:8080"},
		{" 8000 - 8080 ", "8000:8080"},
		{"53/udp", "53"},
	}
	for _, tc := range cases {
		t.Run(tc.port, func(t *testing.T) {
			task := compileUfw(t, "allow_port", map[string]any{"port": tc.port})
			if got := task.Steps[0].Params["port"]; got != tc.want {
				t.Fatalf("port %q normalized to %v, want %q", tc.port, got, tc.want)
			}
		})
	}
}

func TestCompile_InvalidPorts(t *testing.T) {
	for _, port := range []any{
		"  ",
		"1:2:3",
		"0:10",
		"100:100",
		"abc:10",
		"abc",
		"0",
		"65536",
	} {
		if _, err := ufw.New().Compile(ufwFacts, "allow_port", map[string]any{"port": port}); err == nil {
			t.Errorf("expected error for port %v", port)
		}
	}
}

func TestCompile_ProtocolResolution(t *testing.T) {
	// Explicit protocol wins over a suffix on the port.
	task := compileUfw(t, "allow_port", map[string]any{"port": "80/tcp", "proto": "udp"})
	if got := task.Steps[0].Params["proto"]; got != "udp" {
		t.Fatalf("expected explicit udp protocol, got %v", got)
	}

	// No protocol and no suffix falls back to the default (tcp).
	task = compileUfw(t, "allow_port", map[string]any{"port": "443"})
	if got := task.Steps[0].Params["proto"]; got != "tcp" {
		t.Fatalf("expected default tcp protocol, got %v", got)
	}

	// A trailing slash with no protocol also falls back to the default.
	task = compileUfw(t, "allow_port", map[string]any{"port": "80/"})
	if got := task.Steps[0].Params["proto"]; got != "tcp" {
		t.Fatalf("expected default tcp protocol for empty suffix, got %v", got)
	}

	if _, err := ufw.New().Compile(ufwFacts, "allow_port", map[string]any{"port": "80", "proto": "sctp"}); err == nil {
		t.Fatal("expected error for unsupported protocol")
	}
}

func TestCompile_RuleVariants(t *testing.T) {
	task := compileUfw(t, "deny_port", map[string]any{"port": "23"})
	if got := task.Steps[0].Params["rule"]; got != "deny" {
		t.Fatalf("expected deny rule, got %v", got)
	}

	// delete_port honours an explicit rule type.
	task = compileUfw(t, "delete_port", map[string]any{"port": "443", "rule": "reject"})
	if got := task.Steps[0].Params["rule"]; got != "reject" {
		t.Fatalf("expected reject rule, got %v", got)
	}
	if task.Steps[0].Params["delete"] != true {
		t.Fatalf("expected delete=true, got %+v", task.Steps[0].Params)
	}

	// Disabling an allow rule compiles to a delete.
	task = compileUfw(t, "allow_port", map[string]any{"port": "80", "state": "disabled"})
	if task.Steps[0].Params["delete"] != true {
		t.Fatalf("expected delete=true for disabled state, got %+v", task.Steps[0].Params)
	}

	// source is used as from_ip when from_ip is absent, but "any" is ignored.
	task = compileUfw(t, "allow_port", map[string]any{"port": "80", "source": "10.0.0.5"})
	if got := task.Steps[0].Params["from_ip"]; got != "10.0.0.5" {
		t.Fatalf("expected from_ip from source, got %v", got)
	}
	task = compileUfw(t, "allow_port", map[string]any{"port": "80", "source": "any"})
	if _, ok := task.Steps[0].Params["from_ip"]; ok {
		t.Fatalf("expected source=any to be ignored, got %+v", task.Steps[0].Params)
	}

	// from_ip takes precedence over source.
	task = compileUfw(t, "allow_port", map[string]any{"port": "80", "from_ip": "192.0.2.1", "source": "10.0.0.5"})
	if got := task.Steps[0].Params["from_ip"]; got != "192.0.2.1" {
		t.Fatalf("expected from_ip to win over source, got %v", got)
	}

	// The "port" alias maps to allow.
	task = compileUfw(t, "port", map[string]any{"port": "8080"})
	if got := task.Steps[0].Params["rule"]; got != "allow" {
		t.Fatalf("expected allow rule for port alias, got %v", got)
	}

	if _, err := ufw.New().Compile(ufwFacts, "nope", nil); err == nil {
		t.Fatal("expected error for unsupported action")
	}
}

func TestCompile_MissingPortFailsValidation(t *testing.T) {
	if _, err := ufw.New().Compile(ufwFacts, "allow_port", map[string]any{}); err == nil {
		t.Fatal("expected validation error for missing port")
	}
}

func TestValidateAction_PortAlias(t *testing.T) {
	if err := ufw.New().ValidateAction(ufwFacts, "port", map[string]any{"port": "80"}); err != nil {
		t.Fatalf("expected port alias to validate, got %v", err)
	}
}

func TestCompileTask_ActionResolution(t *testing.T) {
	tcp := ufw.New()

	// Action falls back to the params map when the request field is empty.
	task, err := tcp.CompileTask(context.Background(), ufwFacts, newapi.TaskRequest{
		Params: map[string]any{"action": "allow_port", "port": "80"},
	})
	if err != nil {
		t.Fatalf("CompileTask from params failed: %v", err)
	}
	if got := task.Steps[0].Params["rule"]; got != "allow" {
		t.Fatalf("expected allow rule, got %v", got)
	}

	// A non-string action param is ignored, leaving no action.
	if _, err := tcp.CompileTask(context.Background(), ufwFacts, newapi.TaskRequest{
		Params: map[string]any{"action": 42},
	}); err == nil {
		t.Fatal("expected error when action param is not a string")
	}

	// No action at all.
	if _, err := tcp.CompileTask(context.Background(), ufwFacts, newapi.TaskRequest{}); err == nil {
		t.Fatal("expected error when action is missing")
	}

	// The explicit Action field wins over the params map.
	task, err = tcp.CompileTask(context.Background(), ufwFacts, newapi.TaskRequest{
		Action: "deny_port",
		Params: map[string]any{"action": "allow_port", "port": "23"},
	})
	if err != nil {
		t.Fatalf("CompileTask with explicit action failed: %v", err)
	}
	if got := task.Steps[0].Params["rule"]; got != "deny" {
		t.Fatalf("expected deny rule from explicit action, got %v", got)
	}
}

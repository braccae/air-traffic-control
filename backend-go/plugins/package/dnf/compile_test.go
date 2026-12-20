package dnf_test

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/plugins/package/dnf"
)

func TestDnfPlugin_CompileTaskActionFromParams(t *testing.T) {
	p := dnf.New()
	facts := plugin.HostFacts{NodeID: "node-1", OSFamily: "linux"}

	spec, err := p.CompileTask(context.Background(), facts, newapi.TaskRequest{
		Action: "   ",
		Params: map[string]any{"action": " install ", "name": "vim"},
	})
	if err != nil {
		t.Fatalf("CompileTask with action in params failed: %v", err)
	}
	if len(spec.Steps) != 1 || spec.Steps[0].Params["name"] != "vim" || spec.Steps[0].Params["state"] != "present" {
		t.Errorf("unexpected compiled spec: %+v", spec)
	}

	if _, err := p.CompileTask(context.Background(), facts, newapi.TaskRequest{
		Action: "",
		Params: map[string]any{"action": 42},
	}); err == nil || !strings.Contains(err.Error(), "action is required") {
		t.Errorf("expected action-required error for non-string params action, got %v", err)
	}
}

func TestDnfPlugin_CompileErrors(t *testing.T) {
	p := dnf.New()
	facts := plugin.HostFacts{NodeID: "node-1", OSFamily: "linux"}

	if _, err := p.Compile(facts, "install", map[string]any{}); err == nil || !strings.Contains(err.Error(), "package name is required") {
		t.Errorf("expected package-name error for install without name, got %v", err)
	}
	if _, err := p.Compile(facts, "remove", nil); err == nil || !strings.Contains(err.Error(), "package name is required") {
		t.Errorf("expected package-name error for remove with nil opts, got %v", err)
	}
	if _, err := p.Compile(facts, "bogus", map[string]any{"name": "vim"}); err == nil || !strings.Contains(err.Error(), "unsupported package action") {
		t.Errorf("expected unsupported-action error, got %v", err)
	}
}

func TestDnfPlugin_CompileRemove(t *testing.T) {
	p := dnf.New()
	facts := plugin.HostFacts{NodeID: "node-1", OSFamily: "linux"}

	spec, err := p.Compile(facts, "remove", map[string]any{"name": "vim"})
	if err != nil {
		t.Fatalf("Compile remove failed: %v", err)
	}
	if len(spec.Steps) != 1 {
		t.Fatalf("expected one step, got %+v", spec.Steps)
	}
	step := spec.Steps[0]
	if step.Module != "ansible.builtin.dnf" || step.Params["name"] != "vim" || step.Params["state"] != "absent" {
		t.Errorf("unexpected remove step: %+v", step)
	}
	if !strings.Contains(step.Name, "remove") || !strings.Contains(spec.Name, "vim") {
		t.Errorf("expected action and package in step/spec names, got %q / %q", step.Name, spec.Name)
	}
}

func TestDnfPlugin_CompileMultipleNames(t *testing.T) {
	p := dnf.New()
	spec, err := p.Compile(plugin.HostFacts{NodeID: "node-1", OSFamily: "linux"}, "install", map[string]any{"names": []string{"cowsay", "sl"}})
	if err != nil {
		t.Fatalf("Compile failed: %v", err)
	}
	names, ok := spec.Steps[0].Params["name"].([]string)
	if !ok || len(names) != 2 || names[0] != "cowsay" || names[1] != "sl" {
		t.Fatalf("name = %#v, want the full list in one transaction", spec.Steps[0].Params["name"])
	}
	if spec.Steps[0].Params["state"] != "present" {
		t.Errorf("state = %v", spec.Steps[0].Params["state"])
	}
}

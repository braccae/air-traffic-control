package tailscale

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

func TestRequirementsDeclareTailscalePackages(t *testing.T) {
	req := New().Requirements()
	for _, mgr := range []string{"dnf", "apt", "apk"} {
		pkgs := req.HostPackages[mgr]
		found := false
		for _, pkg := range pkgs {
			if pkg == "tailscale" {
				found = true
			}
		}
		if !found {
			t.Errorf("HostPackages[%q] = %v, want it to include tailscale", mgr, pkgs)
		}
	}
	if len(req.ControllerCollections) != 1 || req.ControllerCollections[0] != "ansible.builtin" {
		t.Errorf("ControllerCollections = %v", req.ControllerCollections)
	}
}

func TestValidateActionRejectsNonBoolEnabled(t *testing.T) {
	err := New().ValidateAction(plugin.HostFacts{}, "set_accept_dns", map[string]any{"enabled": "yes"})
	if err == nil || !strings.Contains(err.Error(), "must be a boolean") {
		t.Fatalf("expected boolean type error, got %v", err)
	}
}

func TestValidateActionRejectsWhitespaceStringOption(t *testing.T) {
	err := New().ValidateAction(plugin.HostFacts{}, "set_hostname", map[string]any{"hostname": "   "})
	if err == nil || !strings.Contains(err.Error(), "must not be empty") {
		t.Fatalf("expected empty option error, got %v", err)
	}
}

func TestCompileTaskFallsBackToParamsAction(t *testing.T) {
	spec, err := New().CompileTask(context.Background(), plugin.HostFacts{}, newapi.TaskRequest{
		Params: map[string]any{"action": " set_ssh ", "enabled": true},
	})
	if err != nil {
		t.Fatalf("CompileTask returned error: %v", err)
	}
	if len(spec.Steps) != 1 || spec.Steps[0].Params["cmd"] != "tailscale set --ssh=true" {
		t.Fatalf("unexpected CompileTask output: %+v", spec)
	}
}

func TestCompileTaskRequiresAction(t *testing.T) {
	_, err := New().CompileTask(context.Background(), plugin.HostFacts{}, newapi.TaskRequest{})
	if err == nil || !strings.Contains(err.Error(), "action is required") {
		t.Fatalf("expected action is required error, got %v", err)
	}
}

func TestCompileTaskPropagatesCompileError(t *testing.T) {
	_, err := New().CompileTask(context.Background(), plugin.HostFacts{}, newapi.TaskRequest{
		Action: "set_hostname",
		Params: map[string]any{"hostname": "evil; rm -rf /"},
	})
	if err == nil || !strings.Contains(err.Error(), "invalid hostname") {
		t.Fatalf("expected compile validation error, got %v", err)
	}
}

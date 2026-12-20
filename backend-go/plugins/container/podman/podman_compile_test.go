package podman

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

func TestCompileTaskRequiresAction(t *testing.T) {
	_, err := New().CompileTask(context.Background(), plugin.HostFacts{}, newapi.TaskRequest{})
	if err == nil || !strings.Contains(err.Error(), "action is required") {
		t.Fatalf("expected action is required error, got %v", err)
	}
}

func TestCompileTaskReadsActionFromParams(t *testing.T) {
	spec, err := New().CompileTask(context.Background(), plugin.HostFacts{}, newapi.TaskRequest{
		Params: map[string]any{"action": "start", "name": "caddy"},
	})
	if err != nil {
		t.Fatalf("CompileTask failed: %v", err)
	}
	if len(spec.Steps) != 1 || spec.Steps[0].Params["state"] != "started" {
		t.Errorf("unexpected compiled task: %+v", spec)
	}
}

func TestCompileActions(t *testing.T) {
	cases := []struct {
		name       string
		action     string
		opts       map[string]any
		wantModule string
		wantState  string
		wantBecome bool
	}{
		{
			name:       "start",
			action:     "start",
			opts:       map[string]any{"name": "caddy"},
			wantModule: "containers.podman.podman_container",
			wantState:  "started",
		},
		{
			name:       "stop via container alias",
			action:     "stop",
			opts:       map[string]any{"container": "caddy"},
			wantModule: "containers.podman.podman_container",
			wantState:  "stopped",
		},
		{
			name:       "restart as root does not become",
			action:     "restart",
			opts:       map[string]any{"name": "caddy", "user": "root"},
			wantModule: "containers.podman.podman_container",
			wantState:  "restarted",
		},
		{
			name:       "delete becomes user",
			action:     "delete",
			opts:       map[string]any{"name": "caddy", "user": "apps"},
			wantModule: "containers.podman.podman_container",
			wantState:  "absent",
			wantBecome: true,
		},
		{
			name:       "rm alias via pod",
			action:     "rm",
			opts:       map[string]any{"pod": "proxy-pod"},
			wantModule: "containers.podman.podman_container",
			wantState:  "absent",
		},
		{
			name:       "restart_pod becomes user",
			action:     "restart_pod",
			opts:       map[string]any{"name": "proxy-pod", "user": "apps"},
			wantModule: "containers.podman.podman_pod",
			wantState:  "restarted",
			wantBecome: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec, err := New().Compile(plugin.HostFacts{}, tc.action, tc.opts)
			if err != nil {
				t.Fatalf("Compile failed: %v", err)
			}
			if len(spec.Steps) != 1 {
				t.Fatalf("expected 1 step, got %d", len(spec.Steps))
			}
			step := spec.Steps[0]
			if step.Module != tc.wantModule {
				t.Errorf("module = %q, want %q", step.Module, tc.wantModule)
			}
			if step.Params["state"] != tc.wantState {
				t.Errorf("state = %v, want %q", step.Params["state"], tc.wantState)
			}
			if got := step.Become != nil && *step.Become; got != tc.wantBecome {
				t.Errorf("become = %v, want %v", got, tc.wantBecome)
			}
			if _, ok := step.Params["become"]; ok {
				t.Errorf("become must be a task keyword, not a module parameter: %+v", step.Params)
			}
		})
	}
}

func TestCompileRequiresName(t *testing.T) {
	_, err := New().Compile(plugin.HostFacts{}, "start", map[string]any{})
	if err == nil || !strings.Contains(err.Error(), "name is required") {
		t.Fatalf("expected name required error, got %v", err)
	}
}

func TestCompileRejectsUnsupportedAction(t *testing.T) {
	_, err := New().Compile(plugin.HostFacts{}, "explode", map[string]any{"name": "caddy"})
	if err == nil || !strings.Contains(err.Error(), "unsupported podman action") {
		t.Fatalf("expected unsupported action error, got %v", err)
	}
}

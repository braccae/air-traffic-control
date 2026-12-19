package glances_test

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/plugins/telemetry/glances"
)

func TestCompile_StopDaemonWithCustomService(t *testing.T) {
	task, err := glances.New().Compile(plugin.HostFacts{}, "stop_daemon", map[string]any{"service": "glances-web.service"})
	if err != nil {
		t.Fatalf("Compile(stop_daemon) error = %v", err)
	}
	if task.Name != "Stop glances-web.service" {
		t.Errorf("Name = %q, want Stop glances-web.service", task.Name)
	}
	if len(task.Steps) != 1 {
		t.Fatalf("len(Steps) = %d, want 1", len(task.Steps))
	}
	step := task.Steps[0]
	if step.Module != "ansible.builtin.systemd_service" {
		t.Errorf("Module = %q", step.Module)
	}
	if step.Params["name"] != "glances-web.service" || step.Params["state"] != "stopped" {
		t.Errorf("Params = %+v, want name glances-web.service state stopped", step.Params)
	}
	if _, enabled := step.Params["enabled"]; enabled {
		t.Errorf("stop_daemon must not set enabled: %+v", step.Params)
	}
}

func TestCompile_NormalizesActionAndService(t *testing.T) {
	task, err := glances.New().Compile(plugin.HostFacts{}, "  RESTART_DAEMON  ", map[string]any{"service": "  glances-extra.service  "})
	if err != nil {
		t.Fatalf("Compile(RESTART_DAEMON) error = %v", err)
	}
	step := task.Steps[0]
	if step.Params["name"] != "glances-extra.service" || step.Params["state"] != "restarted" {
		t.Errorf("Params = %+v, want trimmed service and restarted state", step.Params)
	}
}

func TestCompile_IgnoresNonStringServiceOption(t *testing.T) {
	task, err := glances.New().Compile(plugin.HostFacts{}, "enable_daemon", map[string]any{"service": 7})
	if err != nil {
		t.Fatalf("Compile(enable_daemon) error = %v", err)
	}
	step := task.Steps[0]
	if step.Params["name"] != "glances.service" || step.Params["state"] != "started" || step.Params["enabled"] != true {
		t.Errorf("Params = %+v, want the default service enabled and started", step.Params)
	}
}

func TestCompile_UnsupportedAction(t *testing.T) {
	_, err := glances.New().Compile(plugin.HostFacts{}, "purge_daemon", nil)
	if err == nil || !strings.Contains(err.Error(), "unsupported glances action: purge_daemon") {
		t.Fatalf("Compile(purge_daemon) error = %v, want unsupported glances action", err)
	}
}

func TestCompile_RejectsServiceNameStartingWithDash(t *testing.T) {
	_, err := glances.New().Compile(plugin.HostFacts{}, "restart_daemon", map[string]any{"service": "-rf.service"})
	if err == nil || !strings.Contains(err.Error(), "must not start with '-'") {
		t.Fatalf("Compile(service -rf.service) error = %v, want dash-prefix rejection", err)
	}
}

func TestCompileTask_MissingAction(t *testing.T) {
	for name, req := range map[string]newapi.TaskRequest{
		"empty request":            {},
		"whitespace action":        {Action: "   "},
		"non-string params action": {Params: map[string]any{"action": 42}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := glances.New().CompileTask(context.Background(), plugin.HostFacts{}, req)
			if err == nil || !strings.Contains(err.Error(), "action is required") {
				t.Fatalf("CompileTask(%+v) error = %v, want action is required", req, err)
			}
		})
	}
}

package zfs_test

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

func compileTask(t *testing.T, req newapi.TaskRequest) (plugin.TaskSpec, error) {
	t.Helper()
	p := newZFSPlugin(t)
	return p.CompileTask(context.Background(), plugin.HostFacts{NodeID: "node1"}, req)
}

func TestZFSPlugin_CompileTaskRequiresAction(t *testing.T) {
	_, err := compileTask(t, newapi.TaskRequest{PluginID: "storage/zfs", Params: map[string]any{}})
	if err == nil || !strings.Contains(err.Error(), "action is required") {
		t.Fatalf("expected action required error, got %v", err)
	}

	// Non-string or blank action/operation params must not satisfy the requirement.
	_, err = compileTask(t, newapi.TaskRequest{Params: map[string]any{
		"action":    "   ",
		"operation": 7,
	}})
	if err == nil || !strings.Contains(err.Error(), "action is required") {
		t.Fatalf("expected action required error for blank/non-string params, got %v", err)
	}
}

func TestZFSPlugin_CompileTaskActionFromParams(t *testing.T) {
	cases := []struct {
		name      string
		params    map[string]any
		wantState string
	}{
		{"action param", map[string]any{"action": "destroy_dataset", "name": "tank/old"}, "absent"},
		{"operation param", map[string]any{"operation": "create_dataset", "name": "tank/new"}, "present"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task, err := compileTask(t, newapi.TaskRequest{Params: tc.params})
			if err != nil {
				t.Fatalf("CompileTask failed: %v", err)
			}
			if task.Steps[0].Params["state"] != tc.wantState {
				t.Errorf("state = %v, want %q", task.Steps[0].Params["state"], tc.wantState)
			}
		})
	}
}

func TestZFSPlugin_CompileTaskActionParamPrecedence(t *testing.T) {
	// "action" wins over "operation" when both are provided.
	task, err := compileTask(t, newapi.TaskRequest{Params: map[string]any{
		"action":    "destroy_dataset",
		"operation": "create_dataset",
		"name":      "tank/x",
	}})
	if err != nil {
		t.Fatalf("CompileTask failed: %v", err)
	}
	if task.Steps[0].Params["state"] != "absent" {
		t.Errorf("expected action param to win, got %+v", task.Steps[0])
	}

	// Non-string "action" falls through to "operation".
	task, err = compileTask(t, newapi.TaskRequest{Params: map[string]any{
		"action":    1,
		"operation": "destroy_dataset",
		"name":      "tank/x",
	}})
	if err != nil {
		t.Fatalf("CompileTask failed: %v", err)
	}
	if task.Steps[0].Params["state"] != "absent" {
		t.Errorf("expected operation fallback, got %+v", task.Steps[0])
	}
}

func TestZFSPlugin_CompileTaskTargetNormalization(t *testing.T) {
	cases := []struct {
		name     string
		action   string
		params   map[string]any
		wantName string
	}{
		{
			name:     "scrub target becomes pool",
			action:   "scrub",
			params:   map[string]any{"target": "tank"},
			wantName: "Scrub ZFS pool tank",
		},
		{
			name:     "snapshot target becomes dataset",
			action:   "snapshot",
			params:   map[string]any{"target": " tank/data ", "snapshot": "s1"},
			wantName: "Snapshot ZFS dataset tank/data@s1",
		},
		{
			name:     "create_dataset target becomes name",
			action:   "create_dataset",
			params:   map[string]any{"target": "tank/new"},
			wantName: "Create ZFS dataset tank/new",
		},
		{
			name:     "destroy_dataset target becomes name",
			action:   "destroy_dataset",
			params:   map[string]any{"target": "tank/old"},
			wantName: "Destroy ZFS dataset tank/old",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task, err := compileTask(t, newapi.TaskRequest{Action: tc.action, Params: tc.params})
			if err != nil {
				t.Fatalf("CompileTask failed: %v", err)
			}
			if task.Name != tc.wantName {
				t.Errorf("task name = %q, want %q", task.Name, tc.wantName)
			}
		})
	}
}

func TestZFSPlugin_CompileTaskTargetDoesNotOverrideExplicitParam(t *testing.T) {
	task, err := compileTask(t, newapi.TaskRequest{Action: "scrub", Params: map[string]any{
		"target": "ignored",
		"pool":   "tank",
	}})
	if err != nil {
		t.Fatalf("CompileTask failed: %v", err)
	}
	if task.Steps[0].Params["name"] != "tank" {
		t.Errorf("expected explicit pool to win, got %+v", task.Steps[0].Params)
	}
}

func TestZFSPlugin_CompileTaskEmptyOrNonStringTargetIgnored(t *testing.T) {
	cases := []map[string]any{
		{"target": "   "},
		{"target": 42},
	}
	for _, params := range cases {
		_, err := compileTask(t, newapi.TaskRequest{Action: "scrub", Params: params})
		if err == nil || !strings.Contains(err.Error(), "pool name is required") {
			t.Errorf("params %v: expected pool required error, got %v", params, err)
		}
	}
}

func TestZFSPlugin_CompileTaskUnknownActionWithTarget(t *testing.T) {
	_, err := compileTask(t, newapi.TaskRequest{Action: "teleport", Params: map[string]any{"target": "tank"}})
	if err == nil || !strings.Contains(err.Error(), "unsupported zfs action: teleport") {
		t.Fatalf("expected unsupported action error, got %v", err)
	}
}

func TestZFSPlugin_CompileTaskTrimsAction(t *testing.T) {
	task, err := compileTask(t, newapi.TaskRequest{Action: "  create_dataset  ", Params: map[string]any{"name": "tank/x"}})
	if err != nil {
		t.Fatalf("CompileTask failed: %v", err)
	}
	if task.Name != "Create ZFS dataset tank/x" {
		t.Errorf("task name = %q", task.Name)
	}
}

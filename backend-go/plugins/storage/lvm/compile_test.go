package lvm

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

func TestCompile_CreateExtendRemoveActions(t *testing.T) {
	cases := []struct {
		action     string
		opts       map[string]any
		wantParams map[string]any
	}{
		{
			action: "create_lv",
			opts:   map[string]any{"vg": "vg_data", "lv": "lv_app", "size": "20G"},
			wantParams: map[string]any{
				"vg": "vg_data", "lv": "lv_app", "size": "20G", "state": "present",
			},
		},
		{
			action: "extend_lv",
			opts:   map[string]any{"vg": "vg_data", "lv": "lv_app", "size": "+5G"},
			wantParams: map[string]any{
				"vg": "vg_data", "lv": "lv_app", "size": "+5G", "resizefs": true,
			},
		},
		{
			action: "remove_lv",
			opts:   map[string]any{"vg": "vg_data", "lv": "lv_app"},
			wantParams: map[string]any{
				"vg": "vg_data", "lv": "lv_app", "state": "absent", "force": true,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.action, func(t *testing.T) {
			task, err := New().Compile(plugin.HostFacts{}, tc.action, tc.opts)
			if err != nil {
				t.Fatalf("compile %s failed: %v", tc.action, err)
			}
			if task.Name == "" || len(task.Steps) != 1 {
				t.Fatalf("unexpected task: %+v", task)
			}
			step := task.Steps[0]
			if step.Module != "community.general.lvol" || step.Name == "" {
				t.Errorf("unexpected step metadata: %+v", step)
			}
			for key, want := range tc.wantParams {
				if got := step.Params[key]; got != want {
					t.Errorf("param %q = %#v, want %#v", key, got, want)
				}
			}
			if step.Become == nil || !*step.Become {
				t.Errorf("expected task-level become, got %+v", step)
			}
		})
	}
}

func TestCompile_ActionIsNormalized(t *testing.T) {
	task, err := New().Compile(plugin.HostFacts{}, "  EXTEND_LV  ", map[string]any{
		"vg": "vg_data", "lv": "lv_app", "size": "+1G",
	})
	if err != nil {
		t.Fatalf("expected whitespace/case-insensitive action to compile, got %v", err)
	}
	if len(task.Steps) != 1 {
		t.Fatalf("unexpected task: %+v", task)
	}
}

func TestCompile_MissingRequiredOptions(t *testing.T) {
	cases := map[string]struct {
		action string
		opts   map[string]any
	}{
		"create without size": {action: "create_lv", opts: map[string]any{"vg": "vg_data", "lv": "lv_app"}},
		"extend without vg":   {action: "extend_lv", opts: map[string]any{"lv": "lv_app", "size": "+1G"}},
		"remove without lv":   {action: "remove_lv", opts: map[string]any{"vg": "vg_data"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := New().Compile(plugin.HostFacts{}, tc.action, tc.opts); err == nil {
				t.Errorf("expected %s with incomplete options to fail", tc.action)
			}
		})
	}
}

func TestCompile_UnsupportedAction(t *testing.T) {
	if _, err := New().Compile(plugin.HostFacts{}, "shrink_lv", nil); err == nil {
		t.Fatal("expected unsupported action to fail")
	}
}

func TestCompileTask_ActionFromParams(t *testing.T) {
	task, err := New().CompileTask(context.Background(), plugin.HostFacts{}, newapi.TaskRequest{
		Params: map[string]any{
			"action": "extend_lv",
			"vg":     "vg_data",
			"lv":     "lv_app",
			"size":   "+10G",
		},
	})
	if err != nil {
		t.Fatalf("expected action from params to compile, got %v", err)
	}
	if len(task.Steps) != 1 || task.Steps[0].Module != "community.general.lvol" {
		t.Errorf("unexpected task: %+v", task)
	}
}

func TestCompileTask_RequiresAction(t *testing.T) {
	cases := map[string]newapi.TaskRequest{
		"no params":          {},
		"params without it":  {Params: map[string]any{"vg": "vg_data"}},
		"blank explicit one": {Action: "   "},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := New().CompileTask(context.Background(), plugin.HostFacts{}, req)
			if err == nil || !strings.Contains(err.Error(), "action is required") {
				t.Fatalf("expected action-required error, got %v", err)
			}
		})
	}
}

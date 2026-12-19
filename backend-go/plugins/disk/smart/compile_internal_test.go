package smart

import (
	"context"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

func TestCompile(t *testing.T) {
	facts := plugin.HostFacts{NodeID: "node1", OSFamily: "linux"}

	t.Run("unsupported action", func(t *testing.T) {
		if _, err := New().Compile(facts, "restart_disk", map[string]any{"disk": "sda"}); err == nil {
			t.Fatal("expected an error for an unsupported action")
		}
	})

	t.Run("missing disk", func(t *testing.T) {
		if _, err := New().Compile(facts, "smart_test", nil); err == nil {
			t.Fatal("expected an error when no disk option is provided")
		}
	})

	cases := []struct {
		name   string
		action string
		opts   map[string]any
		want   string
	}{
		{"disk option", "smart_test", map[string]any{"disk": "sda"}, "SMART self-test on /dev/sda"},
		{"device alias", "short_test", map[string]any{"device": "/dev/nvme0n1"}, "SMART self-test on /dev/nvme0n1"},
		{"name alias", "smart-test", map[string]any{"name": "vda"}, "SMART self-test on /dev/vda"},
		{"uppercase action", " SMART_TEST ", map[string]any{"disk": "/dev/sdb"}, "SMART self-test on /dev/sdb"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec, err := New().Compile(facts, tc.action, tc.opts)
			if err != nil {
				t.Fatalf("Compile failed: %v", err)
			}
			if spec.Name != tc.want {
				t.Errorf("task name = %q, want %q", spec.Name, tc.want)
			}
			if len(spec.Steps) != 1 || spec.Steps[0].Module != "ansible.builtin.command" {
				t.Fatalf("unexpected steps: %+v", spec.Steps)
			}
		})
	}
}

func TestCompileTask(t *testing.T) {
	facts := plugin.HostFacts{NodeID: "node1", OSFamily: "linux"}

	t.Run("action from params", func(t *testing.T) {
		spec, err := New().CompileTask(context.Background(), facts, newapi.TaskRequest{
			PluginID: PluginID,
			Params:   map[string]any{"action": "smart_test", "disk": "sda"},
		})
		if err != nil {
			t.Fatalf("CompileTask failed: %v", err)
		}
		if spec.Name != "SMART self-test on /dev/sda" {
			t.Errorf("task name = %q", spec.Name)
		}
	})

	t.Run("non-string params action", func(t *testing.T) {
		if _, err := New().CompileTask(context.Background(), facts, newapi.TaskRequest{
			PluginID: PluginID,
			Params:   map[string]any{"action": 42},
		}); err == nil {
			t.Fatal("expected an error when action is missing")
		}
	})

	t.Run("no action", func(t *testing.T) {
		if _, err := New().CompileTask(context.Background(), facts, newapi.TaskRequest{PluginID: PluginID}); err == nil {
			t.Fatal("expected an error when action is empty")
		}
	})
}

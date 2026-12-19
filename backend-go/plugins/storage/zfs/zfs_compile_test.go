package zfs_test

import (
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestZFSPlugin_CompileScrubDefaultsState(t *testing.T) {
	p := newZFSPlugin(t)
	facts := plugin.HostFacts{NodeID: "node1"}

	task, err := p.Compile(facts, "scrub", map[string]any{"pool": "tank"})
	if err != nil {
		t.Fatalf("scrub compile failed: %v", err)
	}
	if task.Name != "Scrub ZFS pool tank" {
		t.Errorf("task name = %q", task.Name)
	}
	if len(task.Steps) != 1 {
		t.Fatalf("expected 1 step, got %d", len(task.Steps))
	}
	step := task.Steps[0]
	if step.Module != "community.general.zpool" {
		t.Errorf("module = %q", step.Module)
	}
	if step.Params["state"] != "scrubbing" {
		t.Errorf("state = %v, want default scrubbing", step.Params["state"])
	}
	if step.Params["become"] != true {
		t.Errorf("become = %v, want true", step.Params["become"])
	}
}

func TestZFSPlugin_CompileScrubNormalizesAction(t *testing.T) {
	p := newZFSPlugin(t)

	task, err := p.Compile(plugin.HostFacts{}, "  SCRUB  ", map[string]any{"pool": "tank", "state": "stopped"})
	if err != nil {
		t.Fatalf("compile failed: %v", err)
	}
	if task.Steps[0].Params["state"] != "stopped" {
		t.Errorf("state = %v, want stopped", task.Steps[0].Params["state"])
	}
}

func TestZFSPlugin_CompileScrubRequiresPool(t *testing.T) {
	p := newZFSPlugin(t)

	_, err := p.Compile(plugin.HostFacts{}, "scrub", map[string]any{})
	if err == nil || !strings.Contains(err.Error(), "pool name is required") {
		t.Fatalf("expected pool required error, got %v", err)
	}
}

func TestZFSPlugin_CompileScrubRejectsInvalidState(t *testing.T) {
	p := newZFSPlugin(t)

	_, err := p.Compile(plugin.HostFacts{}, "scrub", map[string]any{"pool": "tank", "state": "paused"})
	if err == nil {
		t.Fatal("expected enum validation error for invalid scrub state")
	}
	if !strings.Contains(err.Error(), "not in allowed enum") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestZFSPlugin_CompileSnapshotRequiresFields(t *testing.T) {
	p := newZFSPlugin(t)

	cases := []struct {
		name string
		opts map[string]any
	}{
		{"missing dataset", map[string]any{"snapshot": "snap1"}},
		{"missing snapshot", map[string]any{"dataset": "tank/data"}},
		{"missing both", map[string]any{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := p.Compile(plugin.HostFacts{}, "snapshot", tc.opts)
			if err == nil || !strings.Contains(err.Error(), "dataset and snapshot name are required") {
				t.Fatalf("expected required fields error, got %v", err)
			}
		})
	}
}

func TestZFSPlugin_CompileCreateDatasetRequiresName(t *testing.T) {
	p := newZFSPlugin(t)

	_, err := p.Compile(plugin.HostFacts{}, "create_dataset", map[string]any{"mountpoint": "/mnt/x"})
	if err == nil || !strings.Contains(err.Error(), "dataset name is required") {
		t.Fatalf("expected dataset name required error, got %v", err)
	}
}

func TestZFSPlugin_CompileCreateDatasetMountpointHandling(t *testing.T) {
	p := newZFSPlugin(t)

	cases := []struct {
		name string
		opts map[string]any
	}{
		{"mountpoint absent", map[string]any{"name": "tank/plain"}},
		{"mountpoint non-string", map[string]any{"name": "tank/plain", "mountpoint": 42}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task, err := p.Compile(plugin.HostFacts{}, "create_dataset", tc.opts)
			if err != nil {
				t.Fatalf("compile failed: %v", err)
			}
			if _, has := task.Steps[0].Params["mountpoint"]; has {
				t.Error("mountpoint must be omitted")
			}
		})
	}
}

func TestZFSPlugin_CompileDestroyDatasetRequiresName(t *testing.T) {
	p := newZFSPlugin(t)

	_, err := p.Compile(plugin.HostFacts{}, "destroy_dataset", map[string]any{})
	if err == nil || !strings.Contains(err.Error(), "dataset name is required") {
		t.Fatalf("expected dataset name required error, got %v", err)
	}
}

func TestZFSPlugin_CompileUnsupportedAction(t *testing.T) {
	p := newZFSPlugin(t)

	_, err := p.Compile(plugin.HostFacts{}, "teleport", map[string]any{})
	if err == nil || !strings.Contains(err.Error(), "unsupported zfs action: teleport") {
		t.Fatalf("expected unsupported action error, got %v", err)
	}
}

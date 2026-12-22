package zfs_test

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/plugins/storage/zfs"
)

func TestTimestampedSnapshotCommand(t *testing.T) {
	cases := []struct {
		name    string
		dataset string
		tag     string
		want    string
	}{
		{
			name:    "explicit tag",
			dataset: "tank/data",
			tag:     "hourly",
			want:    "zfs snapshot 'tank/data@hourly'-$(date -u +%Y%m%d-%H%M%S)",
		},
		{
			name:    "default tag",
			dataset: "rpool/ROOT/pve-1",
			want:    "zfs snapshot 'rpool/ROOT/pve-1@auto'-$(date -u +%Y%m%d-%H%M%S)",
		},
		{
			name:    "colon and dash in dataset",
			dataset: "tank/vm:disks",
			tag:     "auto",
			want:    "zfs snapshot 'tank/vm:disks@auto'-$(date -u +%Y%m%d-%H%M%S)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := zfs.TimestampedSnapshotCommand(tc.dataset, tc.tag)
			if err != nil {
				t.Fatalf("TimestampedSnapshotCommand(%q, %q) error = %v", tc.dataset, tc.tag, err)
			}
			if got != tc.want {
				t.Errorf("command = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTimestampedSnapshotCommandRejectsInvalidInput(t *testing.T) {
	cases := []struct {
		name    string
		dataset string
		tag     string
		field   string
	}{
		{name: "empty dataset", dataset: "", field: "dataset"},
		{name: "whitespace", dataset: "tank/da ta", field: "dataset"},
		{name: "single quote", dataset: "tank/da'ta", field: "dataset"},
		{name: "double quote", dataset: `tank/da"ta`, field: "dataset"},
		{name: "dollar", dataset: "tank/$data", field: "dataset"},
		{name: "backtick", dataset: "tank/`id`", field: "dataset"},
		{name: "semicolon", dataset: "tank/data;rm -rf /", field: "dataset"},
		{name: "newline", dataset: "tank/data\npool", field: "dataset"},
		{name: "leading dash", dataset: "-tank/data", field: "dataset"},
		{name: "leading dash component", dataset: "tank/-data", field: "dataset"},
		{name: "dot component", dataset: "tank/.", field: "dataset"},
		{name: "dotdot component", dataset: "tank/..", field: "dataset"},
		{name: "empty component", dataset: "tank//data", field: "dataset"},
		{name: "trailing slash", dataset: "tank/data/", field: "dataset"},
		{name: "at sign", dataset: "tank/data@snap", field: "dataset"},
		{name: "whitespace tag", dataset: "tank/data", tag: "bad tag", field: "tag"},
		{name: "semicolon tag", dataset: "tank/data", tag: "tag;rm", field: "tag"},
		{name: "leading dash tag", dataset: "tank/data", tag: "-auto", field: "tag"},
		{name: "quote tag", dataset: "tank/data", tag: "a'b", field: "tag"},
		{name: "slash tag", dataset: "tank/data", tag: "a/b", field: "tag"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd, err := zfs.TimestampedSnapshotCommand(tc.dataset, tc.tag)
			if err == nil {
				t.Fatalf("expected error, got command %q", cmd)
			}
			if cmd != "" {
				t.Errorf("expected empty command on error, got %q", cmd)
			}
			if !strings.Contains(err.Error(), tc.field) {
				t.Errorf("error %q does not name field %q", err, tc.field)
			}
			raw := tc.dataset
			if raw == "" {
				raw = tc.tag
			}
			if raw != "" && strings.Contains(err.Error(), raw) {
				t.Errorf("error %q echoes the rejected value %q", err, raw)
			}
		})
	}
}

func TestZFSPlugin_CompileSnapshotAuto(t *testing.T) {
	p := newZFSPlugin(t)

	task, err := p.Compile(plugin.HostFacts{}, "snapshot_auto", map[string]any{
		"dataset": "tank/data",
		"tag":     "hourly",
	})
	if err != nil {
		t.Fatalf("snapshot_auto compile failed: %v", err)
	}
	if task.Name != "Snapshot ZFS dataset tank/data@hourly" {
		t.Errorf("task name = %q", task.Name)
	}
	if len(task.Steps) != 1 {
		t.Fatalf("expected 1 step, got %d", len(task.Steps))
	}
	step := task.Steps[0]
	if step.Module != "ansible.builtin.shell" {
		t.Errorf("module = %q", step.Module)
	}
	wantCmd := "zfs snapshot 'tank/data@hourly'-$(date -u +%Y%m%d-%H%M%S)"
	if step.Params["cmd"] != wantCmd {
		t.Errorf("cmd = %v, want %q", step.Params["cmd"], wantCmd)
	}
	if step.Become == nil || !*step.Become {
		t.Errorf("become = %v, want true", step.Become)
	}
}

func TestZFSPlugin_CompileSnapshotAutoDefaultsTag(t *testing.T) {
	p := newZFSPlugin(t)

	cases := []struct {
		name    string
		opts    map[string]any
		wantCmd string
	}{
		{"tag absent", map[string]any{"dataset": "tank/data"}, "zfs snapshot 'tank/data@auto'-$(date -u +%Y%m%d-%H%M%S)"},
		{"tag non-string", map[string]any{"dataset": "tank/data", "tag": 42}, "zfs snapshot 'tank/data@auto'-$(date -u +%Y%m%d-%H%M%S)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task, err := p.Compile(plugin.HostFacts{}, "snapshot_auto", tc.opts)
			if err != nil {
				t.Fatalf("compile failed: %v", err)
			}
			if task.Name != "Snapshot ZFS dataset tank/data@auto" {
				t.Errorf("task name = %q", task.Name)
			}
			if task.Steps[0].Params["cmd"] != tc.wantCmd {
				t.Errorf("cmd = %v, want %q", task.Steps[0].Params["cmd"], tc.wantCmd)
			}
		})
	}
}

func TestZFSPlugin_CompileSnapshotAutoRejectsInvalidInput(t *testing.T) {
	p := newZFSPlugin(t)

	cases := []struct {
		name string
		opts map[string]any
	}{
		{"missing dataset", map[string]any{}},
		{"non-string dataset", map[string]any{"dataset": 42}},
		{"whitespace dataset", map[string]any{"dataset": "tank/da ta"}},
		{"invalid tag", map[string]any{"dataset": "tank/data", "tag": "bad tag"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task, err := p.Compile(plugin.HostFacts{}, "snapshot_auto", tc.opts)
			if err == nil {
				t.Fatal("expected compile error")
			}
			if len(task.Steps) != 0 {
				t.Errorf("expected no steps on error, got %+v", task.Steps)
			}
		})
	}
}

func TestZFSPlugin_ValidateSnapshotAuto(t *testing.T) {
	p := newZFSPlugin(t)
	facts := plugin.HostFacts{NodeID: "node1"}

	if err := p.ValidateAction(facts, "snapshot_auto", map[string]any{"dataset": "tank/data"}); err != nil {
		t.Errorf("expected valid snapshot_auto action, got: %v", err)
	}
	if err := p.ValidateAction(facts, "snapshot_auto", map[string]any{}); err == nil {
		t.Error("expected error for missing dataset option")
	}
	if err := p.ValidateAction(facts, "snapshot_auto", map[string]any{"dataset": "tank/data", "bogus": "x"}); err == nil {
		t.Error("expected error for unknown option")
	}
	if err := p.ValidateAction(facts, "unknown_action", map[string]any{}); err == nil {
		t.Error("expected error for unknown action")
	}
}

func TestZFSPlugin_CompileTaskSnapshotAuto(t *testing.T) {
	p := newZFSPlugin(t)

	task, err := p.CompileTask(context.Background(), plugin.HostFacts{NodeID: "node1"}, newapi.TaskRequest{
		Action: "snapshot_auto",
		Params: map[string]any{"dataset": "tank/data"},
	})
	if err != nil {
		t.Fatalf("CompileTask failed: %v", err)
	}
	if task.Steps[0].Params["cmd"] != "zfs snapshot 'tank/data@auto'-$(date -u +%Y%m%d-%H%M%S)" {
		t.Errorf("unexpected cmd: %v", task.Steps[0].Params["cmd"])
	}
}

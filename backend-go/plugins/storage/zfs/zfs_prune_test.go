package zfs_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/storage/zfs"
)

func TestSnapshotPruneTargets(t *testing.T) {
	cases := []struct {
		name      string
		dataset   string
		snapshots string
		want      []string
	}{
		{
			name:      "comma list",
			dataset:   "tank/data",
			snapshots: "auto-1,auto-2,auto-3",
			want:      []string{"tank/data@auto-1", "tank/data@auto-2", "tank/data@auto-3"},
		},
		{
			name:      "newline list",
			dataset:   "tank/data",
			snapshots: "auto-1\nauto-2\nauto-3",
			want:      []string{"tank/data@auto-1", "tank/data@auto-2", "tank/data@auto-3"},
		},
		{
			name:      "mixed list with spaces",
			dataset:   "tank/data",
			snapshots: "  auto-1 , auto-2\n auto-3 ,, \n",
			want:      []string{"tank/data@auto-1", "tank/data@auto-2", "tank/data@auto-3"},
		},
		{
			name:      "dedupe keeps first occurrence",
			dataset:   "tank/data",
			snapshots: "b,a,b,c,a",
			want:      []string{"tank/data@b", "tank/data@a", "tank/data@c"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := zfs.SnapshotPruneTargets(tc.dataset, tc.snapshots)
			if err != nil {
				t.Fatalf("SnapshotPruneTargets() error = %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("targets = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSnapshotPruneTargetsCap(t *testing.T) {
	names := make([]string, 200)
	for i := range names {
		names[i] = fmt.Sprintf("auto-%d", i)
	}
	got, err := zfs.SnapshotPruneTargets("tank/data", strings.Join(names, ","))
	if err != nil {
		t.Fatalf("200 names must be accepted: %v", err)
	}
	if len(got) != 200 {
		t.Fatalf("targets = %d, want 200", len(got))
	}

	names = append(names, "auto-200")
	_, err = zfs.SnapshotPruneTargets("tank/data", strings.Join(names, ","))
	if err == nil {
		t.Fatal("expected error for 201 names")
	}
	if !strings.Contains(err.Error(), "at most 200") {
		t.Errorf("error = %v, want the cap message", err)
	}

	// Duplicates are removed before the cap is checked.
	withDuplicate := append(append([]string{}, names[:200]...), names[0])
	if _, err := zfs.SnapshotPruneTargets("tank/data", strings.Join(withDuplicate, ",")); err != nil {
		t.Fatalf("deduplicated list must be accepted: %v", err)
	}
}

func TestSnapshotPruneTargetsRejectsInvalidInput(t *testing.T) {
	cases := []struct {
		name      string
		dataset   string
		snapshots string
		field     string
		raw       string
	}{
		{name: "empty dataset", dataset: "", snapshots: "auto-1", field: "dataset"},
		{name: "empty list", dataset: "tank/data", snapshots: "", field: "snapshots"},
		{name: "only separators", dataset: "tank/data", snapshots: " ,,\n , ", field: "snapshots"},

		{name: "dataset quote", dataset: "tank/da'ta", snapshots: "auto-1", field: "dataset", raw: "tank/da'ta"},
		{name: "dataset dot component", dataset: "tank/.", snapshots: "auto-1", field: "dataset", raw: "tank/."},
		{name: "dataset dotdot component", dataset: "tank/..", snapshots: "auto-1", field: "dataset", raw: "tank/.."},

		{name: "single quote", dataset: "tank/data", snapshots: "auto'1", field: "snapshots", raw: "auto'1"},
		{name: "double quote", dataset: "tank/data", snapshots: `auto"1`, field: "snapshots", raw: `auto"1`},
		{name: "dollar", dataset: "tank/data", snapshots: "auto$1", field: "snapshots", raw: "auto$1"},
		{name: "backtick", dataset: "tank/data", snapshots: "auto`id`", field: "snapshots", raw: "auto`id`"},
		{name: "semicolon", dataset: "tank/data", snapshots: "auto-1;rm", field: "snapshots", raw: "auto-1;rm"},
		{name: "space inside name", dataset: "tank/data", snapshots: "auto 1", field: "snapshots", raw: "auto 1"},
		{name: "tab inside name", dataset: "tank/data", snapshots: "auto\t1", field: "snapshots", raw: "auto\t1"},
		{name: "carriage return inside name", dataset: "tank/data", snapshots: "auto\r1", field: "snapshots", raw: "auto\r1"},
		{name: "leading dash", dataset: "tank/data", snapshots: "-auto-1", field: "snapshots", raw: "-auto-1"},
		{name: "leading dot", dataset: "tank/data", snapshots: ".hidden", field: "snapshots", raw: ".hidden"},
		{name: "at sign", dataset: "tank/data", snapshots: "auto@1", field: "snapshots", raw: "auto@1"},
		{name: "slash", dataset: "tank/data", snapshots: "auto/1", field: "snapshots", raw: "auto/1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := zfs.SnapshotPruneTargets(tc.dataset, tc.snapshots)
			if err == nil {
				t.Fatalf("expected error, got targets %v", got)
			}
			if len(got) != 0 {
				t.Errorf("expected no targets on error, got %v", got)
			}
			if !strings.Contains(err.Error(), tc.field) {
				t.Errorf("error %q does not name field %q", err, tc.field)
			}
			if tc.raw != "" && strings.Contains(err.Error(), tc.raw) {
				t.Errorf("error %q echoes the rejected value %q", err, tc.raw)
			}
		})
	}
}

func TestZFSPlugin_CompileSnapshotPrune(t *testing.T) {
	p := newZFSPlugin(t)

	task, err := p.Compile(plugin.HostFacts{}, "snapshot_prune", map[string]any{
		"dataset":   "tank/data",
		"snapshots": "auto-2,auto-1\nauto-2",
	})
	if err != nil {
		t.Fatalf("snapshot_prune compile failed: %v", err)
	}
	if task.Name != "Destroy 2 ZFS snapshots on tank/data" {
		t.Errorf("task name = %q", task.Name)
	}
	want := []string{"tank/data@auto-2", "tank/data@auto-1"}
	if len(task.Steps) != len(want) {
		t.Fatalf("expected %d steps, got %d", len(want), len(task.Steps))
	}
	for i, step := range task.Steps {
		if step.Name != "Destroy snapshot "+want[i] {
			t.Errorf("step %d name = %q", i, step.Name)
		}
		if step.Module == "community.general.zfs" {
			t.Errorf("step %d must not use community.general.zfs: its destroy path adds -R", i)
		}
		if step.Module != "ansible.builtin.command" {
			t.Errorf("step %d module = %q, want ansible.builtin.command", i, step.Module)
		}
		argv, ok := step.Params["argv"].([]string)
		if !ok {
			t.Fatalf("step %d argv = %T, want []string", i, step.Params["argv"])
		}
		wantArgv := []string{"zfs", "destroy", want[i]}
		if !reflect.DeepEqual(argv, wantArgv) {
			t.Errorf("step %d argv = %v, want %v", i, argv, wantArgv)
		}
		if _, has := step.Params["name"]; has {
			t.Errorf("step %d must not set a name param", i)
		}
		if step.Become == nil || !*step.Become {
			t.Errorf("step %d become = %v, want true", i, step.Become)
		}
	}
}

func TestZFSPlugin_CompileSnapshotPruneRejectsInvalidInput(t *testing.T) {
	p := newZFSPlugin(t)

	cases := []struct {
		name string
		opts map[string]any
	}{
		{"missing dataset", map[string]any{"snapshots": "auto-1"}},
		{"missing snapshots", map[string]any{"dataset": "tank/data"}},
		{"non-string dataset", map[string]any{"dataset": 42, "snapshots": "auto-1"}},
		{"non-string snapshots", map[string]any{"dataset": "tank/data", "snapshots": []string{"auto-1"}}},
		{"invalid snapshot name", map[string]any{"dataset": "tank/data", "snapshots": "auto 1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task, err := p.Compile(plugin.HostFacts{}, "snapshot_prune", tc.opts)
			if err == nil {
				t.Fatal("expected compile error")
			}
			if len(task.Steps) != 0 {
				t.Errorf("expected no steps on error, got %+v", task.Steps)
			}
		})
	}
}

func TestZFSPlugin_ValidateSnapshotPrune(t *testing.T) {
	p := newZFSPlugin(t)
	facts := plugin.HostFacts{NodeID: "node1"}

	valid := map[string]any{"dataset": "tank/data", "snapshots": "auto-1"}
	if err := p.ValidateAction(facts, "snapshot_prune", valid); err != nil {
		t.Errorf("expected valid snapshot_prune action, got: %v", err)
	}
	for _, missing := range []string{"dataset", "snapshots"} {
		opts := map[string]any{"dataset": "tank/data", "snapshots": "auto-1"}
		delete(opts, missing)
		if err := p.ValidateAction(facts, "snapshot_prune", opts); err == nil {
			t.Errorf("expected error for missing %s option", missing)
		}
	}
	if err := p.ValidateAction(facts, "snapshot_prune", map[string]any{
		"dataset": "tank/data", "snapshots": "auto-1", "bogus": "x",
	}); err == nil {
		t.Error("expected error for unknown option")
	}
}

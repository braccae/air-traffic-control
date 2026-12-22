package zfs_test

import (
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/storage/zfs"
)

func TestSnapshotSendCommand(t *testing.T) {
	cases := []struct {
		name     string
		dataset  string
		snapshot string
		target   string
		from     string
		force    bool
		want     string
	}{
		{
			name:     "full send",
			dataset:  "tank/data",
			snapshot: "auto-1",
			target:   "tank/backup",
			want:     "set -o pipefail; zfs send 'tank/data@auto-1' | zfs receive 'tank/backup'",
		},
		{
			name:     "forced full send",
			dataset:  "tank/data",
			snapshot: "auto-1",
			target:   "tank/backup",
			force:    true,
			want:     "set -o pipefail; zfs send 'tank/data@auto-1' | zfs receive -F 'tank/backup'",
		},
		{
			name:     "incremental send",
			dataset:  "tank/data",
			snapshot: "auto-1",
			target:   "tank/backup",
			from:     "base",
			want:     "set -o pipefail; zfs send -i 'tank/data@base' 'tank/data@auto-1' | zfs receive 'tank/backup'",
		},
		{
			name:     "forced incremental send",
			dataset:  "tank/data",
			snapshot: "auto-1",
			target:   "tank/backup",
			from:     "base",
			force:    true,
			want:     "set -o pipefail; zfs send -i 'tank/data@base' 'tank/data@auto-1' | zfs receive -F 'tank/backup'",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := zfs.SnapshotSendCommand(tc.dataset, tc.snapshot, tc.target, tc.from, tc.force)
			if err != nil {
				t.Fatalf("SnapshotSendCommand() error = %v", err)
			}
			if got != tc.want {
				t.Errorf("command = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSnapshotSendCommandRejectsInvalidInput(t *testing.T) {
	cases := []struct {
		name     string
		dataset  string
		snapshot string
		target   string
		from     string
		field    string
		raw      string
	}{
		{name: "empty dataset", dataset: "", snapshot: "snap", target: "tank/backup", field: "dataset"},
		{name: "empty snapshot", dataset: "tank/data", snapshot: "", target: "tank/backup", field: "snapshot"},
		{name: "empty target", dataset: "tank/data", snapshot: "snap", target: "", field: "target"},

		{name: "dataset quote", dataset: "tank/da'ta", snapshot: "snap", target: "tank/backup", field: "dataset", raw: "tank/da'ta"},
		{name: "dataset double quote", dataset: `tank/da"ta`, snapshot: "snap", target: "tank/backup", field: "dataset", raw: `tank/da"ta`},
		{name: "dataset dollar", dataset: "tank/$data", snapshot: "snap", target: "tank/backup", field: "dataset", raw: "tank/$data"},
		{name: "dataset backtick", dataset: "tank/`id`", snapshot: "snap", target: "tank/backup", field: "dataset", raw: "tank/`id`"},
		{name: "dataset semicolon", dataset: "tank/data;rm -rf /", snapshot: "snap", target: "tank/backup", field: "dataset", raw: "tank/data;rm -rf /"},
		{name: "dataset space", dataset: "tank/da ta", snapshot: "snap", target: "tank/backup", field: "dataset", raw: "tank/da ta"},
		{name: "dataset newline", dataset: "tank/data\npool", snapshot: "snap", target: "tank/backup", field: "dataset", raw: "tank/data\npool"},
		{name: "dataset leading dash", dataset: "-tank/data", snapshot: "snap", target: "tank/backup", field: "dataset", raw: "-tank/data"},
		{name: "dataset dot component", dataset: "tank/.", snapshot: "snap", target: "tank/backup", field: "dataset", raw: "tank/."},
		{name: "dataset dotdot component", dataset: "tank/..", snapshot: "snap", target: "tank/backup", field: "dataset", raw: "tank/.."},

		{name: "target quote", dataset: "tank/data", snapshot: "snap", target: "tank/back'up", field: "target", raw: "tank/back'up"},
		{name: "target semicolon", dataset: "tank/data", snapshot: "snap", target: "tank/backup;rm", field: "target", raw: "tank/backup;rm"},
		{name: "target space", dataset: "tank/data", snapshot: "snap", target: "tank/back up", field: "target", raw: "tank/back up"},
		{name: "target leading dash", dataset: "tank/data", snapshot: "snap", target: "-tank/backup", field: "target", raw: "-tank/backup"},

		{name: "snapshot at sign", dataset: "tank/data", snapshot: "snap@x", target: "tank/backup", field: "snapshot", raw: "snap@x"},
		{name: "snapshot slash", dataset: "tank/data", snapshot: "snap/x", target: "tank/backup", field: "snapshot", raw: "snap/x"},
		{name: "snapshot quote", dataset: "tank/data", snapshot: "snap'x", target: "tank/backup", field: "snapshot", raw: "snap'x"},
		{name: "snapshot space", dataset: "tank/data", snapshot: "snap x", target: "tank/backup", field: "snapshot", raw: "snap x"},
		{name: "snapshot leading dash", dataset: "tank/data", snapshot: "-snap", target: "tank/backup", field: "snapshot", raw: "-snap"},

		{name: "from at sign", dataset: "tank/data", snapshot: "snap", target: "tank/backup", from: "base@x", field: "from", raw: "base@x"},
		{name: "from slash", dataset: "tank/data", snapshot: "snap", target: "tank/backup", from: "base/x", field: "from", raw: "base/x"},
		{name: "from equals snapshot", dataset: "tank/data", snapshot: "base-x", target: "tank/backup", from: "base-x", field: "from", raw: "base-x"},

		{name: "target equals source", dataset: "tank/data", snapshot: "snap", target: "tank/data", field: "target", raw: "tank/data"},
		{name: "target nested under source", dataset: "tank/data", snapshot: "snap", target: "tank/data/child", field: "target", raw: "tank/data/child"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd, err := zfs.SnapshotSendCommand(tc.dataset, tc.snapshot, tc.target, tc.from, false)
			if err == nil {
				t.Fatalf("expected error, got command %q", cmd)
			}
			if cmd != "" {
				t.Errorf("expected empty command on error, got %q", cmd)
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

func TestZFSPlugin_CompileSnapshotSend(t *testing.T) {
	p := newZFSPlugin(t)

	task, err := p.Compile(plugin.HostFacts{}, "snapshot_send", map[string]any{
		"dataset":  "tank/data",
		"snapshot": "auto-1",
		"target":   "tank/backup",
		"from":     "base",
		"force":    true,
	})
	if err != nil {
		t.Fatalf("snapshot_send compile failed: %v", err)
	}
	if task.Name != "Replicate ZFS snapshot tank/data@auto-1 to tank/backup" {
		t.Errorf("task name = %q", task.Name)
	}
	if len(task.Steps) != 1 {
		t.Fatalf("expected 1 step, got %d", len(task.Steps))
	}
	step := task.Steps[0]
	if step.Module != "ansible.builtin.shell" {
		t.Errorf("module = %q", step.Module)
	}
	wantCmd := "set -o pipefail; zfs send -i 'tank/data@base' 'tank/data@auto-1' | zfs receive -F 'tank/backup'"
	if step.Params["cmd"] != wantCmd {
		t.Errorf("cmd = %v, want %q", step.Params["cmd"], wantCmd)
	}
	if step.Params["executable"] != "/bin/bash" {
		t.Errorf("executable = %v, want /bin/bash", step.Params["executable"])
	}
	if step.Become == nil || !*step.Become {
		t.Errorf("become = %v, want true", step.Become)
	}
}

func TestZFSPlugin_CompileSnapshotSendForceIsTolerant(t *testing.T) {
	p := newZFSPlugin(t)

	cases := []struct {
		name  string
		force any
		want  string
	}{
		{"bool true", true, "set -o pipefail; zfs send 'tank/data@auto-1' | zfs receive -F 'tank/backup'"},
		{"string true", "true", "set -o pipefail; zfs send 'tank/data@auto-1' | zfs receive -F 'tank/backup'"},
		{"bool false", false, "set -o pipefail; zfs send 'tank/data@auto-1' | zfs receive 'tank/backup'"},
		{"string false", "false", "set -o pipefail; zfs send 'tank/data@auto-1' | zfs receive 'tank/backup'"},
		{"unsupported type", 1, "set -o pipefail; zfs send 'tank/data@auto-1' | zfs receive 'tank/backup'"},
		{"absent", nil, "set -o pipefail; zfs send 'tank/data@auto-1' | zfs receive 'tank/backup'"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := map[string]any{"dataset": "tank/data", "snapshot": "auto-1", "target": "tank/backup"}
			if tc.force != nil {
				opts["force"] = tc.force
			}
			task, err := p.Compile(plugin.HostFacts{}, "snapshot_send", opts)
			if err != nil {
				t.Fatalf("compile failed: %v", err)
			}
			if task.Steps[0].Params["cmd"] != tc.want {
				t.Errorf("cmd = %v, want %q", task.Steps[0].Params["cmd"], tc.want)
			}
		})
	}
}

func TestZFSPlugin_CompileSnapshotSendRejectsInvalidInput(t *testing.T) {
	p := newZFSPlugin(t)

	cases := []struct {
		name string
		opts map[string]any
	}{
		{"missing dataset", map[string]any{"snapshot": "auto-1", "target": "tank/backup"}},
		{"missing snapshot", map[string]any{"dataset": "tank/data", "target": "tank/backup"}},
		{"missing target", map[string]any{"dataset": "tank/data", "snapshot": "auto-1"}},
		{"non-string dataset", map[string]any{"dataset": 42, "snapshot": "auto-1", "target": "tank/backup"}},
		{"target nested under source", map[string]any{"dataset": "tank/data", "snapshot": "auto-1", "target": "tank/data/child"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task, err := p.Compile(plugin.HostFacts{}, "snapshot_send", tc.opts)
			if err == nil {
				t.Fatal("expected compile error")
			}
			if len(task.Steps) != 0 {
				t.Errorf("expected no steps on error, got %+v", task.Steps)
			}
		})
	}
}

func TestZFSPlugin_ValidateSnapshotSend(t *testing.T) {
	p := newZFSPlugin(t)
	facts := plugin.HostFacts{NodeID: "node1"}

	valid := map[string]any{"dataset": "tank/data", "snapshot": "auto-1", "target": "tank/backup"}
	if err := p.ValidateAction(facts, "snapshot_send", valid); err != nil {
		t.Errorf("expected valid snapshot_send action, got: %v", err)
	}
	for _, missing := range []string{"dataset", "snapshot", "target"} {
		opts := map[string]any{"dataset": "tank/data", "snapshot": "auto-1", "target": "tank/backup"}
		delete(opts, missing)
		if err := p.ValidateAction(facts, "snapshot_send", opts); err == nil {
			t.Errorf("expected error for missing %s option", missing)
		}
	}
	if err := p.ValidateAction(facts, "snapshot_send", map[string]any{
		"dataset": "tank/data", "snapshot": "auto-1", "target": "tank/backup", "bogus": "x",
	}); err == nil {
		t.Error("expected error for unknown option")
	}
}

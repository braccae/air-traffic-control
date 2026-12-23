package zfs_test

import (
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/storage/zfs"
)

func TestSnapshotSendRemoteCommand(t *testing.T) {
	const sshOpts = "ssh -o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=15 "
	cases := []struct {
		name       string
		dataset    string
		snapshot   string
		target     string
		from       string
		remoteHost string
		remoteUser string
		remotePort string
		force      bool
		want       string
	}{
		{
			name:       "full send without user or port",
			dataset:    "tank/data",
			snapshot:   "auto-1",
			target:     "tank/backup",
			remoteHost: "backup.example",
			want:       "set -o pipefail; zfs send 'tank/data@auto-1' | " + sshOpts + "'backup.example' zfs receive 'tank/backup'",
		},
		{
			name:       "with remote user and port",
			dataset:    "tank/data",
			snapshot:   "auto-1",
			target:     "tank/backup",
			remoteHost: "10.8.10.9",
			remoteUser: "root",
			remotePort: "2222",
			want:       "set -o pipefail; zfs send 'tank/data@auto-1' | " + sshOpts + "-p '2222' 'root@10.8.10.9' zfs receive 'tank/backup'",
		},
		{
			name:       "incremental send",
			dataset:    "tank/data",
			snapshot:   "auto-1",
			target:     "tank/backup",
			from:       "base",
			remoteHost: "backup.example",
			want:       "set -o pipefail; zfs send -i 'tank/data@base' 'tank/data@auto-1' | " + sshOpts + "'backup.example' zfs receive 'tank/backup'",
		},
		{
			name:       "forced incremental send",
			dataset:    "tank/data",
			snapshot:   "auto-1",
			target:     "tank/backup",
			from:       "base",
			remoteHost: "backup.example",
			force:      true,
			want:       "set -o pipefail; zfs send -i 'tank/data@base' 'tank/data@auto-1' | " + sshOpts + "'backup.example' zfs receive -F 'tank/backup'",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := zfs.SnapshotSendRemoteCommand(tc.dataset, tc.snapshot, tc.target, tc.from, tc.remoteHost, tc.remoteUser, tc.remotePort, tc.force)
			if err != nil {
				t.Fatalf("SnapshotSendRemoteCommand() error = %v", err)
			}
			if got != tc.want {
				t.Errorf("command = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSnapshotSendRemoteCommandRejectsInvalidInput(t *testing.T) {
	longHost := strings.Repeat("a", 256)
	overflowPort := strings.Repeat("9", 21)
	cases := []struct {
		name       string
		dataset    string
		snapshot   string
		target     string
		from       string
		remoteHost string
		remoteUser string
		remotePort string
		field      string
		raw        string
	}{
		{name: "empty dataset", dataset: "", snapshot: "snap", target: "tank/backup", remoteHost: "backup.example", field: "dataset"},
		{name: "empty snapshot", dataset: "tank/data", snapshot: "", target: "tank/backup", remoteHost: "backup.example", field: "snapshot"},
		{name: "empty target", dataset: "tank/data", snapshot: "snap", target: "", remoteHost: "backup.example", field: "target"},
		{name: "empty remote host", dataset: "tank/data", snapshot: "snap", target: "tank/backup", remoteHost: "", field: "remote_host"},

		{name: "dataset quote", dataset: "tank/da'ta", snapshot: "snap", target: "tank/backup", remoteHost: "backup.example", field: "dataset", raw: "tank/da'ta"},
		{name: "dataset space", dataset: "tank/da ta", snapshot: "snap", target: "tank/backup", remoteHost: "backup.example", field: "dataset", raw: "tank/da ta"},
		{name: "target semicolon", dataset: "tank/data", snapshot: "snap", target: "tank/backup;rm", remoteHost: "backup.example", field: "target", raw: "tank/backup;rm"},
		{name: "target leading dash", dataset: "tank/data", snapshot: "snap", target: "-tank/backup", remoteHost: "backup.example", field: "target", raw: "-tank/backup"},

		{name: "snapshot at sign", dataset: "tank/data", snapshot: "snap@x", target: "tank/backup", remoteHost: "backup.example", field: "snapshot", raw: "snap@x"},
		{name: "snapshot space", dataset: "tank/data", snapshot: "snap x", target: "tank/backup", remoteHost: "backup.example", field: "snapshot", raw: "snap x"},
		{name: "snapshot leading dash", dataset: "tank/data", snapshot: "-snap", target: "tank/backup", remoteHost: "backup.example", field: "snapshot", raw: "-snap"},

		{name: "from at sign", dataset: "tank/data", snapshot: "snap", target: "tank/backup", from: "base@x", remoteHost: "backup.example", field: "from", raw: "base@x"},
		{name: "from equals snapshot", dataset: "tank/data", snapshot: "base-x", target: "tank/backup", from: "base-x", remoteHost: "backup.example", field: "from", raw: "base-x"},

		{name: "target equals source", dataset: "tank/data", snapshot: "snap", target: "tank/data", remoteHost: "backup.example", field: "target", raw: "tank/data"},
		{name: "target nested under source", dataset: "tank/data", snapshot: "snap", target: "tank/data/child", remoteHost: "backup.example", field: "target", raw: "tank/data/child"},

		{name: "host space", dataset: "tank/data", snapshot: "snap", target: "tank/backup", remoteHost: "bad host", field: "remote_host", raw: "bad host"},
		{name: "host option injection", dataset: "tank/data", snapshot: "snap", target: "tank/backup", remoteHost: "-oProxyCommand=x", field: "remote_host", raw: "-oProxyCommand=x"},
		{name: "host semicolon", dataset: "tank/data", snapshot: "snap", target: "tank/backup", remoteHost: "host;id", field: "remote_host", raw: "host;id"},
		{name: "host substitution", dataset: "tank/data", snapshot: "snap", target: "tank/backup", remoteHost: "host$(id)", field: "remote_host", raw: "host$(id)"},
		{name: "host ipv6", dataset: "tank/data", snapshot: "snap", target: "tank/backup", remoteHost: "::1", field: "remote_host", raw: "::1"},
		{name: "host with user", dataset: "tank/data", snapshot: "snap", target: "tank/backup", remoteHost: "user@host", field: "remote_host", raw: "user@host"},
		{name: "host trailing dot", dataset: "tank/data", snapshot: "snap", target: "tank/backup", remoteHost: "host.", field: "remote_host", raw: "host."},
		{name: "host too long", dataset: "tank/data", snapshot: "snap", target: "tank/backup", remoteHost: longHost, field: "remote_host", raw: longHost},

		{name: "user at sign", dataset: "tank/data", snapshot: "snap", target: "tank/backup", remoteHost: "backup.example", remoteUser: "root@other", field: "remote_user", raw: "root@other"},
		{name: "user semicolon", dataset: "tank/data", snapshot: "snap", target: "tank/backup", remoteHost: "backup.example", remoteUser: "root;id", field: "remote_user", raw: "root;id"},
		{name: "user leading dash", dataset: "tank/data", snapshot: "snap", target: "tank/backup", remoteHost: "backup.example", remoteUser: "-root", field: "remote_user", raw: "-root"},

		{name: "port zero", dataset: "tank/data", snapshot: "snap", target: "tank/backup", remoteHost: "backup.example", remotePort: "0", field: "remote_port", raw: "0"},
		{name: "port too high", dataset: "tank/data", snapshot: "snap", target: "tank/backup", remoteHost: "backup.example", remotePort: "65536", field: "remote_port", raw: "65536"},
		{name: "port negative", dataset: "tank/data", snapshot: "snap", target: "tank/backup", remoteHost: "backup.example", remotePort: "-1", field: "remote_port", raw: "-1"},
		{name: "port injection", dataset: "tank/data", snapshot: "snap", target: "tank/backup", remoteHost: "backup.example", remotePort: "22;id", field: "remote_port", raw: "22;id"},
		{name: "port space", dataset: "tank/data", snapshot: "snap", target: "tank/backup", remoteHost: "backup.example", remotePort: " 22", field: "remote_port", raw: " 22"},
		{name: "port plus", dataset: "tank/data", snapshot: "snap", target: "tank/backup", remoteHost: "backup.example", remotePort: "+22", field: "remote_port", raw: "+22"},
		{name: "port overflow", dataset: "tank/data", snapshot: "snap", target: "tank/backup", remoteHost: "backup.example", remotePort: overflowPort, field: "remote_port", raw: overflowPort},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd, err := zfs.SnapshotSendRemoteCommand(tc.dataset, tc.snapshot, tc.target, tc.from, tc.remoteHost, tc.remoteUser, tc.remotePort, false)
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

func TestSnapshotSendRemoteCommandAllowsEmptyUserAndPort(t *testing.T) {
	// Empty remote_user and remote_port are the valid "use the ssh config"
	// case, not a rejection.
	if _, err := zfs.SnapshotSendRemoteCommand("tank/data", "snap", "tank/backup", "", "backup.example", "", "", false); err != nil {
		t.Fatalf("expected empty user and port to be accepted, got: %v", err)
	}
}

func TestZFSPlugin_CompileSnapshotSendRemote(t *testing.T) {
	p := newZFSPlugin(t)

	task, err := p.Compile(plugin.HostFacts{}, "snapshot_send_remote", map[string]any{
		"dataset":     "tank/data",
		"snapshot":    "auto-1",
		"target":      "tank/backup",
		"from":        "base",
		"remote_host": "backup.example",
		"remote_user": "root",
		"remote_port": "2222",
		"force":       true,
	})
	if err != nil {
		t.Fatalf("snapshot_send_remote compile failed: %v", err)
	}
	if task.Name != "Replicate ZFS snapshot tank/data@auto-1 to backup.example:tank/backup" {
		t.Errorf("task name = %q", task.Name)
	}
	if len(task.Steps) != 1 {
		t.Fatalf("expected 1 step, got %d", len(task.Steps))
	}
	step := task.Steps[0]
	if step.Name != "Send snapshot to backup.example:tank/backup" {
		t.Errorf("step name = %q", step.Name)
	}
	if step.Module != "ansible.builtin.shell" {
		t.Errorf("module = %q", step.Module)
	}
	wantCmd := "set -o pipefail; zfs send -i 'tank/data@base' 'tank/data@auto-1' | ssh -o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=15 -p '2222' 'root@backup.example' zfs receive -F 'tank/backup'"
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

func TestZFSPlugin_CompileSnapshotSendRemoteForceIsTolerant(t *testing.T) {
	p := newZFSPlugin(t)

	cases := []struct {
		name  string
		force any
		want  string
	}{
		{"bool true", true, "set -o pipefail; zfs send 'tank/data@auto-1' | ssh -o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=15 'backup.example' zfs receive -F 'tank/backup'"},
		{"string true", "true", "set -o pipefail; zfs send 'tank/data@auto-1' | ssh -o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=15 'backup.example' zfs receive -F 'tank/backup'"},
		{"bool false", false, "set -o pipefail; zfs send 'tank/data@auto-1' | ssh -o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=15 'backup.example' zfs receive 'tank/backup'"},
		{"string false", "false", "set -o pipefail; zfs send 'tank/data@auto-1' | ssh -o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=15 'backup.example' zfs receive 'tank/backup'"},
		{"unsupported type", 1, "set -o pipefail; zfs send 'tank/data@auto-1' | ssh -o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=15 'backup.example' zfs receive 'tank/backup'"},
		{"absent", nil, "set -o pipefail; zfs send 'tank/data@auto-1' | ssh -o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=15 'backup.example' zfs receive 'tank/backup'"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := map[string]any{"dataset": "tank/data", "snapshot": "auto-1", "target": "tank/backup", "remote_host": "backup.example"}
			if tc.force != nil {
				opts["force"] = tc.force
			}
			task, err := p.Compile(plugin.HostFacts{}, "snapshot_send_remote", opts)
			if err != nil {
				t.Fatalf("compile failed: %v", err)
			}
			if task.Steps[0].Params["cmd"] != tc.want {
				t.Errorf("cmd = %v, want %q", task.Steps[0].Params["cmd"], tc.want)
			}
		})
	}
}

func TestZFSPlugin_CompileSnapshotSendRemoteRejectsInvalidInput(t *testing.T) {
	p := newZFSPlugin(t)

	cases := []struct {
		name string
		opts map[string]any
	}{
		{"missing remote host", map[string]any{"dataset": "tank/data", "snapshot": "auto-1", "target": "tank/backup"}},
		{"missing dataset", map[string]any{"snapshot": "auto-1", "target": "tank/backup", "remote_host": "backup.example"}},
		{"missing snapshot", map[string]any{"dataset": "tank/data", "target": "tank/backup", "remote_host": "backup.example"}},
		{"missing target", map[string]any{"dataset": "tank/data", "snapshot": "auto-1", "remote_host": "backup.example"}},
		{"non-string remote host", map[string]any{"dataset": "tank/data", "snapshot": "auto-1", "target": "tank/backup", "remote_host": 42}},
		{"non-string dataset", map[string]any{"dataset": 42, "snapshot": "auto-1", "target": "tank/backup", "remote_host": "backup.example"}},
		{"target nested under source", map[string]any{"dataset": "tank/data", "snapshot": "auto-1", "target": "tank/data/child", "remote_host": "backup.example"}},
		{"invalid port", map[string]any{"dataset": "tank/data", "snapshot": "auto-1", "target": "tank/backup", "remote_host": "backup.example", "remote_port": "22;id"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task, err := p.Compile(plugin.HostFacts{}, "snapshot_send_remote", tc.opts)
			if err == nil {
				t.Fatal("expected compile error")
			}
			if len(task.Steps) != 0 {
				t.Errorf("expected no steps on error, got %+v", task.Steps)
			}
		})
	}
}

func TestZFSPlugin_ValidateSnapshotSendRemote(t *testing.T) {
	p := newZFSPlugin(t)
	facts := plugin.HostFacts{NodeID: "node1"}

	valid := map[string]any{"dataset": "tank/data", "snapshot": "auto-1", "target": "tank/backup", "remote_host": "backup.example"}
	if err := p.ValidateAction(facts, "snapshot_send_remote", valid); err != nil {
		t.Errorf("expected valid snapshot_send_remote action, got: %v", err)
	}
	missing := map[string]any{"dataset": "tank/data", "snapshot": "auto-1", "target": "tank/backup"}
	if err := p.ValidateAction(facts, "snapshot_send_remote", missing); err == nil {
		t.Error("expected error for missing remote_host option")
	}
	if err := p.ValidateAction(facts, "snapshot_send_remote", map[string]any{
		"dataset": "tank/data", "snapshot": "auto-1", "target": "tank/backup", "remote_host": "backup.example", "bogus": "x",
	}); err == nil {
		t.Error("expected error for unknown option")
	}
}

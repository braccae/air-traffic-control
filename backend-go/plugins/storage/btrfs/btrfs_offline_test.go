package btrfs_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/plugins/storage/btrfs"
)

// scriptedRunner is a plugin.Runner fake that lets each test decide how a
// command is answered, including returning errors.
type scriptedRunner struct {
	fn func(cmd string) (string, error)
}

func (s scriptedRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	if s.fn == nil {
		return "", nil
	}
	return s.fn(cmd)
}

func TestRequirementsAndSettings(t *testing.T) {
	p := btrfs.New()

	req := p.Requirements()
	if len(req.HostPackages) != 3 {
		t.Fatalf("expected package requirements for dnf, apt and apk, got %+v", req.HostPackages)
	}
	for _, mgr := range []string{"dnf", "apt", "apk"} {
		if !contains(req.HostPackages[mgr], "btrfs-progs") {
			t.Errorf("expected %s to require btrfs-progs, got %v", mgr, req.HostPackages[mgr])
		}
	}
	if !contains(req.ControllerCollections, "community.general") {
		t.Errorf("expected community.general controller collection, got %v", req.ControllerCollections)
	}

	page := p.SettingsPage()
	if page.ID != btrfs.SettingsPageID {
		t.Errorf("expected settings page ID %q, got %q", btrfs.SettingsPageID, page.ID)
	}
	if len(page.Fields) == 0 {
		t.Error("expected settings page fields to be populated")
	}
	if !reflect.DeepEqual(page, p.CategorizedSettingsPage().SettingsPage) {
		t.Error("expected SettingsPage to match the categorized page's SettingsPage")
	}

	if meta := p.Meta(); meta.ID != btrfs.SettingsPageID || meta.Kind != plugin.KindStorage {
		t.Errorf("unexpected meta: %+v", meta)
	}
	if p.Compatible(plugin.HostFacts{OSFamily: "windows"}) {
		t.Error("expected windows hosts to be incompatible")
	}
	if p.Compatible(plugin.HostFacts{OSFamily: "router_switch"}) {
		t.Error("expected router_switch hosts to be incompatible")
	}
	if !p.Compatible(plugin.HostFacts{OSFamily: "linux"}) {
		t.Error("expected linux hosts to be compatible")
	}
}

func TestActionsMirrorManagementActions(t *testing.T) {
	p := btrfs.New()

	mgmt := p.ManagementActions()
	actions := p.Actions()
	if len(actions) != len(mgmt) {
		t.Fatalf("expected %d actions, got %d", len(mgmt), len(actions))
	}
	for i := range mgmt {
		if !reflect.DeepEqual(actions[i], mgmt[i].ActionSpec) {
			t.Errorf("action %d does not match management spec: %+v vs %+v", i, actions[i], mgmt[i].ActionSpec)
		}
	}
}

func TestProbeBranches(t *testing.T) {
	ctx := context.Background()
	host := plugin.HostFacts{OSFamily: "linux"}

	tests := []struct {
		name    string
		runner  plugin.Runner
		fn      func(cmd string) (string, error)
		want    plugin.Detection
		wantErr bool
	}{
		{
			name:   "nil runner is offline",
			runner: nil,
			want:   plugin.Detection{Detected: false, Status: "OFFLINE", Error: "runner is nil"},
		},
		{
			name: "missing binary command error",
			fn: func(cmd string) (string, error) {
				return "", errors.New("exec: btrfs: not found")
			},
			want: plugin.Detection{Detected: false, Status: "UNAVAILABLE", Error: "btrfs command not found"},
		},
		{
			name: "missing binary empty output",
			fn: func(cmd string) (string, error) {
				return "  \n", nil
			},
			want: plugin.Detection{Detected: false, Status: "UNAVAILABLE", Error: "btrfs command not found"},
		},
		{
			name: "filesystem show fails",
			fn: func(cmd string) (string, error) {
				if strings.Contains(cmd, "command -v btrfs") {
					return "/usr/bin/btrfs", nil
				}
				return "", errors.New("permission denied")
			},
			want: plugin.Detection{Detected: false, Status: "NO_FILESYSTEMS", Details: "btrfs installed, but no active filesystems found"},
		},
		{
			name: "filesystem show reports no filesystems",
			fn: func(cmd string) (string, error) {
				if strings.Contains(cmd, "command -v btrfs") {
					return "/usr/bin/btrfs", nil
				}
				return "no filesystems found\n", nil
			},
			want: plugin.Detection{Detected: false, Status: "NO_FILESYSTEMS", Details: "btrfs installed, but no active filesystems found"},
		},
		{
			name: "filesystem with label is online",
			fn: func(cmd string) (string, error) {
				if strings.Contains(cmd, "command -v btrfs") {
					return "/usr/bin/btrfs", nil
				}
				return "Label: 'pool'  uuid: 1234\n", nil
			},
			want: plugin.Detection{Detected: true, Status: "ONLINE", Details: "Active Btrfs filesystems found"},
		},
		{
			name: "filesystem with uuid is online",
			fn: func(cmd string) (string, error) {
				if strings.Contains(cmd, "command -v btrfs") {
					return "/usr/bin/btrfs", nil
				}
				return "uuid: abcd-ef01\n", nil
			},
			want: plugin.Detection{Detected: true, Status: "ONLINE", Details: "Active Btrfs filesystems found"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := tt.runner
			if runner == nil && tt.fn != nil {
				runner = scriptedRunner{fn: tt.fn}
			}
			got, err := btrfs.New().Probe(ctx, runner, host)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Probe() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Probe() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestReadBranches(t *testing.T) {
	ctx := context.Background()
	host := plugin.HostFacts{OSFamily: "linux"}

	isMountScan := func(cmd string) bool { return strings.Contains(cmd, "findmnt -rn -t btrfs") }
	isSubvolList := func(cmd string) bool { return strings.Contains(cmd, "btrfs subvolume list") }

	t.Run("nil runner errors", func(t *testing.T) {
		got, err := btrfs.New().Read(ctx, nil, host)
		if err == nil {
			t.Fatal("expected an error for a nil runner")
		}
		if got != nil {
			t.Errorf("expected nil payload on error, got %+v", got)
		}
	})

	t.Run("mount scan error propagates", func(t *testing.T) {
		runner := scriptedRunner{fn: func(cmd string) (string, error) {
			if isMountScan(cmd) {
				return "", errors.New("ssh: connection refused")
			}
			return "", nil
		}}
		got, err := btrfs.New().Read(ctx, runner, host)
		if err == nil {
			t.Fatal("expected the mount scan error to propagate")
		}
		if got != nil {
			t.Errorf("expected nil payload on error, got %+v", got)
		}
	})

	// The reported real-host defect: Debian with an ext4 root and no btrfs.
	t.Run("host without btrfs returns an honest empty result", func(t *testing.T) {
		runner := scriptedRunner{fn: func(cmd string) (string, error) {
			switch {
			case strings.Contains(cmd, "filesystem show"):
				return "ERROR: no btrfs filesystem found\n", errors.New("exit status 1")
			case isMountScan(cmd):
				return "", nil
			default:
				t.Fatalf("unexpected command on a host without btrfs: %s", cmd)
				return "", nil
			}
		}}
		got, err := btrfs.New().Read(ctx, runner, host)
		if err != nil {
			t.Fatalf("Read() must not fail when no btrfs is mounted, got: %v", err)
		}
		m := got.(map[string]any)
		if m["subvolumes"] != "" {
			t.Errorf("subvolumes = %q, want empty", m["subvolumes"])
		}
		if mounts := m["mounts"].([]map[string]any); len(mounts) != 0 {
			t.Errorf("mounts = %+v, want none", mounts)
		}
	})

	t.Run("one mounted btrfs filesystem lists its subvolumes", func(t *testing.T) {
		var subvolCommands []string
		runner := scriptedRunner{fn: func(cmd string) (string, error) {
			switch {
			case strings.Contains(cmd, "filesystem show"):
				return "Label: 'pool'  uuid: 1234\n\tTotal devices 1 FS bytes used 1.00GiB\n", nil
			case isMountScan(cmd):
				return "/mnt/atc-btrfs\n", nil
			case isSubvolList(cmd):
				subvolCommands = append(subvolCommands, cmd)
				return "ID 256 gen 10 top level 5 path atc-subvol\n", nil
			default:
				return "", nil
			}
		}}
		got, err := btrfs.New().Read(ctx, runner, host)
		if err != nil {
			t.Fatalf("Read() failed: %v", err)
		}
		m := got.(map[string]any)
		if fs := m["btrfs"].(string); !strings.Contains(fs, "Label: 'pool'") {
			t.Errorf("btrfs = %q, want the filesystem scan text", fs)
		}
		wantSub := "===SUBVOLUMES: /mnt/atc-btrfs===\nID 256 gen 10 top level 5 path atc-subvol"
		if m["subvolumes"] != wantSub {
			t.Errorf("subvolumes = %q, want %q", m["subvolumes"], wantSub)
		}
		if len(subvolCommands) != 1 || !strings.Contains(subvolCommands[0], "'/mnt/atc-btrfs'") {
			t.Errorf("subvolume commands = %+v, want a single quoted /mnt/atc-btrfs listing", subvolCommands)
		}
		mounts := m["mounts"].([]map[string]any)
		if len(mounts) != 1 || mounts[0]["mountpoint"] != "/mnt/atc-btrfs" {
			t.Fatalf("mounts = %+v, want one /mnt/atc-btrfs entry", mounts)
		}
		if mounts[0]["subvolumes"] != "ID 256 gen 10 top level 5 path atc-subvol" {
			t.Errorf("mount subvolumes = %q", mounts[0]["subvolumes"])
		}
	})

	t.Run("per-mount error is recorded without failing the read", func(t *testing.T) {
		runner := scriptedRunner{fn: func(cmd string) (string, error) {
			switch {
			case strings.Contains(cmd, "filesystem show"):
				return "", nil
			case isMountScan(cmd):
				return "/bad\n/good\n", nil
			case strings.Contains(cmd, "subvolume list '/bad'"):
				return "ERROR: permission denied\n", errors.New("exit status 1")
			case strings.Contains(cmd, "subvolume list '/good'"):
				return "ID 257 gen 7 top level 5 path good\n", nil
			default:
				return "", nil
			}
		}}
		got, err := btrfs.New().Read(ctx, runner, host)
		if err != nil {
			t.Fatalf("one unreadable mount must not fail the whole read: %v", err)
		}
		mounts := got.(map[string]any)["mounts"].([]map[string]any)
		if len(mounts) != 2 {
			t.Fatalf("mounts = %+v, want two entries", mounts)
		}
		if mounts[0]["error"] != "ERROR: permission denied" {
			t.Errorf("bad mount error = %v", mounts[0]["error"])
		}
		if mounts[1]["subvolumes"] != "ID 257 gen 7 top level 5 path good" {
			t.Errorf("good mount subvolumes = %v", mounts[1]["subvolumes"])
		}
	})

	t.Run("duplicate mountpoints are listed once", func(t *testing.T) {
		var listings int
		runner := scriptedRunner{fn: func(cmd string) (string, error) {
			switch {
			case isMountScan(cmd):
				return "/mnt/a\n/mnt/a\n", nil
			case isSubvolList(cmd):
				listings++
				return "ID 256 gen 1 top level 5 path a\n", nil
			default:
				return "", nil
			}
		}}
		if _, err := btrfs.New().Read(ctx, runner, host); err != nil {
			t.Fatalf("Read() failed: %v", err)
		}
		if listings != 1 {
			t.Errorf("subvolume listings = %d, want 1", listings)
		}
	})
}

func TestCompileBranches(t *testing.T) {
	host := plugin.HostFacts{NodeID: "node1", OSFamily: "linux"}

	tests := []struct {
		name      string
		action    string
		opts      map[string]any
		wantState string
		wantPath  string
		wantErr   bool
	}{
		{
			name:      "create trims path",
			action:    "create_subvolume",
			opts:      map[string]any{"path": "  /data/subvol  "},
			wantState: "present",
			wantPath:  "/data/subvol",
		},
		{
			name:    "create requires path",
			action:  "create_subvolume",
			opts:    map[string]any{},
			wantErr: true,
		},
		{
			name:    "create rejects non-string path",
			action:  "create_subvolume",
			opts:    map[string]any{"path": 42},
			wantErr: true,
		},
		{
			name:      "delete is case insensitive",
			action:    "  DELETE_SUBVOLUME ",
			opts:      map[string]any{"path": "/data/old"},
			wantState: "absent",
			wantPath:  "/data/old",
		},
		{
			name:    "delete requires path",
			action:  "delete_subvolume",
			opts:    map[string]any{"path": "   "},
			wantErr: true,
		},
		{
			name:    "unsupported action",
			action:  "scrub",
			opts:    map[string]any{"path": "/data"},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			task, err := btrfs.New().Compile(host, tt.action, tt.opts)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Compile() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				if len(task.Steps) != 0 {
					t.Errorf("expected no steps on error, got %+v", task.Steps)
				}
				return
			}
			if len(task.Steps) != 1 {
				t.Fatalf("expected 1 step, got %+v", task.Steps)
			}
			step := task.Steps[0]
			if step.Module != "community.general.btrfs_subvolume" {
				t.Errorf("unexpected module %q", step.Module)
			}
			if step.Params["state"] != tt.wantState {
				t.Errorf("state = %v, want %v", step.Params["state"], tt.wantState)
			}
			if step.Params["name"] != tt.wantPath {
				t.Errorf("name = %v, want %v", step.Params["name"], tt.wantPath)
			}
			if step.Become == nil || !*step.Become {
				t.Errorf("expected become=true, got %v", step.Become)
			}
		})
	}
}

func TestCompileTaskResolution(t *testing.T) {
	ctx := context.Background()
	host := plugin.HostFacts{NodeID: "node1", OSFamily: "linux"}
	p := btrfs.New()

	tests := []struct {
		name      string
		req       newapi.TaskRequest
		wantState string
		wantErr   bool
	}{
		{
			name: "explicit action wins",
			req: newapi.TaskRequest{
				Type:   newapi.TaskTypeStorageOp,
				Action: "delete_subvolume",
				Params: map[string]any{"action": "create_subvolume", "path": "/data/a"},
			},
			wantState: "absent",
		},
		{
			name: "action from params when field empty",
			req: newapi.TaskRequest{
				Type:   newapi.TaskTypeStorageOp,
				Params: map[string]any{"action": "  delete_subvolume  ", "path": "/data/b"},
			},
			wantState: "absent",
		},
		{
			name: "default action for storage op type",
			req: newapi.TaskRequest{
				Type:   newapi.TaskTypeStorageOp,
				Params: map[string]any{"path": "/data/c"},
			},
			wantState: "present",
		},
		{
			name: "non-storage type without action errors",
			req: newapi.TaskRequest{
				Type:   newapi.TaskType("other"),
				Params: map[string]any{"path": "/data/d"},
			},
			wantErr: true,
		},
		{
			name: "nil params without action errors",
			req: newapi.TaskRequest{
				Type: newapi.TaskTypeStorageOp,
			},
			// storage_op defaults to create_subvolume, but no path is supplied.
			wantErr: true,
		},
		{
			name: "unknown action errors",
			req: newapi.TaskRequest{
				Action: "snapshot",
				Params: map[string]any{"path": "/data/e"},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			task, err := p.CompileTask(ctx, host, tt.req)
			if (err != nil) != tt.wantErr {
				t.Fatalf("CompileTask() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if len(task.Steps) != 1 || task.Steps[0].Params["state"] != tt.wantState {
				t.Errorf("unexpected compiled task: %+v", task.Steps)
			}
		})
	}
}

func contains(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

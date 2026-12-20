package restic_test

import (
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/backup/restic"
)

func TestCompile_BackupDefaultsRepositoryAndOmitsEmptyTags(t *testing.T) {
	actor := resticPlugin(t)
	task, err := actor.Compile(plugin.HostFacts{NodeID: "node1"}, "backup", map[string]any{"path": "/etc"})
	if err != nil {
		t.Fatalf("Compile(backup) error = %v", err)
	}
	if task.Name != "Run restic backup of /etc" {
		t.Errorf("Name = %q, want Run restic backup of /etc", task.Name)
	}
	if len(task.Steps) != 1 {
		t.Fatalf("len(Steps) = %d, want 1", len(task.Steps))
	}
	cmd, _ := task.Steps[0].Params["cmd"].(string)
	if !strings.Contains(cmd, "restic -r "+restic.DefaultRepoPath+" backup") {
		t.Errorf("cmd = %q, want default repository", cmd)
	}
	if !strings.Contains(cmd, "/etc") {
		t.Errorf("cmd = %q, want the backup path", cmd)
	}
	if strings.Contains(cmd, "--tag") {
		t.Errorf("cmd = %q, want no --tag for empty tags", cmd)
	}
	if task.Steps[0].Module != "ansible.builtin.command" || task.Steps[0].Become == nil || !*task.Steps[0].Become {
		t.Errorf("unexpected step: %+v", task.Steps[0])
	}
}

func TestCompile_BackupRequiresPath(t *testing.T) {
	actor := resticPlugin(t)
	for name, opts := range map[string]map[string]any{
		"nil":     nil,
		"empty":   {},
		"missing": {"tags": "daily"},
		"wrong":   {"path": 42},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := actor.Compile(plugin.HostFacts{}, "backup", opts); err == nil || !strings.Contains(err.Error(), "backup path is required") {
				t.Fatalf("Compile(backup) error = %v, want backup path is required", err)
			}
		})
	}
}

func TestCompile_CheckDefaultsRepository(t *testing.T) {
	task, err := resticPlugin(t).Compile(plugin.HostFacts{}, "check", nil)
	if err != nil {
		t.Fatalf("Compile(check) error = %v", err)
	}
	cmd, _ := task.Steps[0].Params["cmd"].(string)
	if cmd != "restic -r "+restic.DefaultRepoPath+" check" {
		t.Errorf("cmd = %q, want restic -r %s check", cmd, restic.DefaultRepoPath)
	}
	if task.Name != "Check restic repo "+restic.DefaultRepoPath {
		t.Errorf("Name = %q", task.Name)
	}
}

func TestCompile_NormalizesAction(t *testing.T) {
	task, err := resticPlugin(t).Compile(plugin.HostFacts{}, "  CHECK  ", map[string]any{"repo": "/mnt/backups"})
	if err != nil {
		t.Fatalf("Compile(check) error = %v", err)
	}
	cmd, _ := task.Steps[0].Params["cmd"].(string)
	if cmd != "restic -r /mnt/backups check" {
		t.Errorf("cmd = %q, want restic -r /mnt/backups check", cmd)
	}
}

func TestCompile_UnsupportedAction(t *testing.T) {
	if _, err := resticPlugin(t).Compile(plugin.HostFacts{}, "prune", nil); err == nil || !strings.Contains(err.Error(), "unsupported restic action: prune") {
		t.Fatalf("Compile(prune) error = %v, want unsupported restic action", err)
	}
}

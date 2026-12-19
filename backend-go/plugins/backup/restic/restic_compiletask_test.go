package restic_test

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/plugins/backup/restic"
)

func compileTask(t *testing.T, req newapi.TaskRequest) plugin.TaskSpec {
	t.Helper()
	task, err := resticPlugin(t).CompileTask(context.Background(), plugin.HostFacts{NodeID: "node1"}, req)
	if err != nil {
		t.Fatalf("CompileTask(%+v) error = %v", req, err)
	}
	return task
}

func taskCommand(t *testing.T, task plugin.TaskSpec) string {
	t.Helper()
	if len(task.Steps) != 1 {
		t.Fatalf("len(Steps) = %d, want 1", len(task.Steps))
	}
	cmd, ok := task.Steps[0].Params["cmd"].(string)
	if !ok {
		t.Fatalf("step cmd has type %T", task.Steps[0].Params["cmd"])
	}
	return cmd
}

func TestCompileTask_ActionFromParams(t *testing.T) {
	// The "action" parameter takes precedence over "operation".
	task := compileTask(t, newapi.TaskRequest{
		Type: newapi.TaskTypeBackupSnapshot,
		Params: map[string]any{
			"action":    "check",
			"operation": "backup",
			"path":      "/etc",
			"repo":      "/srv/repo",
		},
	})
	if task.Name != "Check restic repo /srv/repo" {
		t.Errorf("Name = %q, want check task", task.Name)
	}
	if cmd := taskCommand(t, task); cmd != "restic -r /srv/repo check" {
		t.Errorf("cmd = %q", cmd)
	}
}

func TestCompileTask_ActionFromOperation(t *testing.T) {
	task := compileTask(t, newapi.TaskRequest{
		Type:   newapi.TaskTypeBackupSnapshot,
		Params: map[string]any{"operation": "backup", "path": "/var/data"},
	})
	if task.Name != "Run restic backup of /var/data" {
		t.Errorf("Name = %q, want backup task", task.Name)
	}
	if cmd := taskCommand(t, task); !strings.Contains(cmd, "restic -r "+restic.DefaultRepoPath+" backup") {
		t.Errorf("cmd = %q, want default repository backup", cmd)
	}
}

func TestCompileTask_WhitespaceParamsFallThrough(t *testing.T) {
	// Blank/non-string action parameters are ignored in favour of operation.
	task := compileTask(t, newapi.TaskRequest{
		Type:   newapi.TaskTypeBackupSnapshot,
		Params: map[string]any{"action": "   ", "operation": " check ", "repo": "/srv/repo"},
	})
	if task.Name != "Check restic repo /srv/repo" {
		t.Errorf("Name = %q, want check task", task.Name)
	}

	task = compileTask(t, newapi.TaskRequest{
		Type:   newapi.TaskTypeBackupSnapshot,
		Params: map[string]any{"action": 42, "operation": "check", "repo": "/srv/repo"},
	})
	if task.Name != "Check restic repo /srv/repo" {
		t.Errorf("Name = %q, want check task for non-string action", task.Name)
	}
}

func TestCompileTask_SnapshotAlias(t *testing.T) {
	task := compileTask(t, newapi.TaskRequest{
		Action: " Snapshot ",
		Params: map[string]any{"path": "/data"},
	})
	if task.Name != "Run restic backup of /data" {
		t.Errorf("Name = %q, want backup task for snapshot alias", task.Name)
	}
}

func TestCompileTask_InfersBackupFromPath(t *testing.T) {
	task := compileTask(t, newapi.TaskRequest{
		Type:   newapi.TaskTypeBackupSnapshot,
		Params: map[string]any{"path": "/data"},
	})
	if task.Name != "Run restic backup of /data" {
		t.Errorf("Name = %q, want backup task", task.Name)
	}
}

func TestCompileTask_InfersCheckWithoutPath(t *testing.T) {
	task := compileTask(t, newapi.TaskRequest{
		Type:   newapi.TaskTypeBackupSnapshot,
		Params: map[string]any{"repo": "/srv/repo"},
	})
	if task.Name != "Check restic repo /srv/repo" {
		t.Errorf("Name = %q, want check task", task.Name)
	}
}

func TestCompileTask_RequiresAction(t *testing.T) {
	_, err := resticPlugin(t).CompileTask(context.Background(), plugin.HostFacts{}, newapi.TaskRequest{
		Type:   plugin.TaskTypeCustom,
		Params: map[string]any{"path": "/data"},
	})
	if err == nil || !strings.Contains(err.Error(), "action is required for plugin "+restic.PluginID) {
		t.Fatalf("CompileTask() error = %v, want action is required", err)
	}
}

func TestCompileTask_RepositoryAlias(t *testing.T) {
	// "repository" is normalized into "repo" with surrounding space trimmed,
	// on a copy: the caller's params map is left untouched.
	params := map[string]any{"operation": "check", "repository": " /srv/alias "}
	task := compileTask(t, newapi.TaskRequest{Type: newapi.TaskTypeBackupSnapshot, Params: params})
	if cmd := taskCommand(t, task); cmd != "restic -r /srv/alias check" {
		t.Errorf("cmd = %q, want repository alias to be used", cmd)
	}
	if _, added := params["repo"]; added {
		t.Errorf("CompileTask mutated the caller's params: %+v", params)
	}
}

func TestCompileTask_RepositoryAliasDoesNotOverrideExplicitRepo(t *testing.T) {
	task := compileTask(t, newapi.TaskRequest{
		Type:   newapi.TaskTypeBackupSnapshot,
		Params: map[string]any{"operation": "check", "repo": "/srv/explicit", "repository": "/srv/alias"},
	})
	if cmd := taskCommand(t, task); cmd != "restic -r /srv/explicit check" {
		t.Errorf("cmd = %q, want explicit repo to win", cmd)
	}
}

package rclone_test

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

func rcloneActor(t *testing.T) plugin.Actor {
	t.Helper()
	actor, ok := registeredRclone(t).(plugin.Actor)
	if !ok {
		t.Fatal("mount/rclone does not implement plugin.Actor")
	}
	return actor
}

func validInstallOpts() map[string]any {
	return map[string]any{
		"name":          "hetzner",
		"configContent": "[hetzner]\ntype = sftp\n",
		"mountTarget":   "/mnt/rclone/hetzner",
	}
}

func TestRcloneCompile_ActionDispatch(t *testing.T) {
	actor := rcloneActor(t)
	facts := plugin.HostFacts{OSFamily: "linux"}

	if _, err := actor.Compile(facts, "bogus_action", validInstallOpts()); err == nil {
		t.Error("expected error for unsupported action")
	}

	// Action names are matched case-insensitively.
	spec, err := actor.Compile(facts, "INSTALL_REMOTE", validInstallOpts())
	if err != nil {
		t.Fatalf("compile uppercase install_remote: %v", err)
	}
	if len(spec.Steps) == 0 {
		t.Error("expected steps for install_remote")
	}
}

func TestRcloneCompileTask_ActionResolution(t *testing.T) {
	tcp, ok := registeredRclone(t).(newapi.TaskCompileProvider)
	if !ok {
		t.Fatal("mount/rclone does not implement newapi.TaskCompileProvider")
	}
	facts := plugin.HostFacts{NodeID: "node1", OSFamily: "linux"}

	// The action is taken from Params when the top-level action is empty.
	spec, err := tcp.CompileTask(context.Background(), facts, newapi.TaskRequest{
		Params: map[string]any{"action": " remove_remote ", "name": "hetzner"},
	})
	if err != nil {
		t.Fatalf("CompileTask with params action failed: %v", err)
	}
	if spec.Name != "Remove rclone remote hetzner" {
		t.Errorf("unexpected compiled task name: %q", spec.Name)
	}

	// A non-string params action is ignored and reported as missing.
	if _, err := tcp.CompileTask(context.Background(), facts, newapi.TaskRequest{
		Params: map[string]any{"action": 42},
	}); err == nil || !strings.Contains(err.Error(), "action is required") {
		t.Errorf("expected action-required error, got %v", err)
	}

	// No action anywhere is rejected.
	if _, err := tcp.CompileTask(context.Background(), facts, newapi.TaskRequest{}); err == nil {
		t.Error("expected error when action is missing")
	}
}

func TestRcloneCompileInstall_ValidationErrors(t *testing.T) {
	actor := rcloneActor(t)
	facts := plugin.HostFacts{OSFamily: "linux"}

	tests := []struct {
		name string
		opts map[string]any
	}{
		{name: "missing name", opts: map[string]any{"configContent": "x", "mountTarget": "/mnt/x"}},
		{name: "unsafe name", opts: map[string]any{"name": "../etc", "configContent": "x", "mountTarget": "/mnt/x"}},
		{name: "missing config content", opts: map[string]any{"name": "hetzner", "mountTarget": "/mnt/x"}},
		{name: "relative mount target", opts: map[string]any{"name": "hetzner", "configContent": "x", "mountTarget": "mnt/x"}},
		{name: "invalid policy", opts: map[string]any{"name": "hetzner", "configContent": "x", "mountTarget": "/mnt/x", "policy": "nfs"}},
		{name: "invalid scope", opts: map[string]any{"name": "hetzner", "configContent": "x", "mountTarget": "/mnt/x", "scope": "session"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := actor.Compile(facts, "install_remote", tt.opts); err == nil {
				t.Errorf("expected error for %+v", tt.opts)
			}
		})
	}
}

func TestRcloneCompileInstall_RejectsUnsafeMountTargetCharacters(t *testing.T) {
	actor := rcloneActor(t)
	facts := plugin.HostFacts{OSFamily: "linux"}
	for _, bad := range []string{
		"/mnt/x\ny", "/mnt/x\ry", "/mnt/x\x00", "/mnt/x;rm -rf /", "/mnt/x`id`",
		"/mnt/x$HOME", "/mnt/x&", "/mnt/x|", "/mnt/x<", "/mnt/x>", `/mnt/x"`,
	} {
		opts := map[string]any{"name": "hetzner", "configContent": "x", "mountTarget": bad}
		if _, err := actor.Compile(facts, "install_remote", opts); err == nil {
			t.Errorf("expected error for mount target %q", bad)
		}
	}
}

func TestRcloneCompileInstall_RemoteNameBoundaries(t *testing.T) {
	actor := rcloneActor(t)
	facts := plugin.HostFacts{OSFamily: "linux"}
	optsFor := func(name string) map[string]any {
		return map[string]any{"name": name, "configContent": "x", "mountTarget": "/mnt/x", "policy": "fstab"}
	}

	// 65 characters exceeds the 64-character unit-name budget.
	if _, err := actor.Compile(facts, "install_remote", optsFor(strings.Repeat("a", 65))); err == nil {
		t.Error("expected error for 65-character remote name")
	}
	// 64 characters covering every allowed character class is accepted.
	okName := strings.Repeat("a", 59) + "A0-._"
	if _, err := actor.Compile(facts, "install_remote", optsFor(okName)); err != nil {
		t.Errorf("expected 64-character remote name to be accepted, got %v", err)
	}
	for _, bad := range []string{"has space", "colon:name", "slash/name", "at@name"} {
		if _, err := actor.Compile(facts, "install_remote", optsFor(bad)); err == nil {
			t.Errorf("expected error for remote name %q", bad)
		}
	}
}

func TestRcloneCompileRemove_ValidationErrors(t *testing.T) {
	actor := rcloneActor(t)
	facts := plugin.HostFacts{OSFamily: "linux"}
	tests := []struct {
		name string
		opts map[string]any
	}{
		{name: "missing name", opts: map[string]any{}},
		{name: "unsafe name", opts: map[string]any{"name": "bad name!"}},
		{name: "invalid scope", opts: map[string]any{"name": "hetzner", "scope": "session"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := actor.Compile(facts, "remove_remote", tt.opts); err == nil {
				t.Errorf("expected error for %+v", tt.opts)
			}
		})
	}
}

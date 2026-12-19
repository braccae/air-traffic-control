package rclone_test

import (
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func hasStepModule(spec plugin.TaskSpec, module string) bool {
	for _, s := range spec.Steps {
		if s.Module == module {
			return true
		}
	}
	return false
}

func TestRcloneCompileInstall_UserScope(t *testing.T) {
	actor := rcloneActor(t)
	opts := validInstallOpts()
	opts["policy"] = "systemd-mount"
	opts["scope"] = "user"

	spec, err := actor.Compile(plugin.HostFacts{OSFamily: "linux"}, "install_remote", opts)
	if err != nil {
		t.Fatalf("compile user scope: %v", err)
	}
	systemdSteps := 0
	for _, s := range spec.Steps {
		if s.Module != "ansible.builtin.systemd_service" {
			continue
		}
		systemdSteps++
		if s.Params["scope"] != "user" {
			t.Errorf("expected scope=user, got %+v", s.Params)
		}
		if _, ok := s.Params["become"]; ok {
			t.Errorf("user scope must not set become: %+v", s.Params)
		}
	}
	if systemdSteps == 0 {
		t.Fatal("expected systemd_service steps")
	}
}

func TestRcloneCompileInstall_NonSystemdFallback(t *testing.T) {
	actor := rcloneActor(t)
	opts := validInstallOpts()
	opts["policy"] = "systemd-mount"

	for _, overrides := range []map[string]string{
		{"initSystem": "openrc"},
		{"osDescription": "Alpine Linux"},
		// An Alpine description wins even when the init override claims systemd.
		{"initSystem": "systemd", "osDescription": "Alpine Linux"},
	} {
		spec, err := actor.Compile(plugin.HostFacts{OSFamily: "linux", Overrides: overrides}, "install_remote", opts)
		if err != nil {
			t.Fatalf("compile with overrides %v: %v", overrides, err)
		}
		if !hasStepModule(spec, "ansible.posix.mount") {
			t.Errorf("expected fstab fallback for overrides %v", overrides)
		}
		if hasStepModule(spec, "ansible.builtin.systemd_service") {
			t.Errorf("expected no systemd steps for overrides %v", overrides)
		}
	}

	// A systemd host keeps the systemd unit policy.
	spec, err := actor.Compile(plugin.HostFacts{
		OSFamily:  "linux",
		Overrides: map[string]string{"initSystem": "systemd", "osDescription": "Debian GNU/Linux"},
	}, "install_remote", opts)
	if err != nil {
		t.Fatalf("compile systemd host: %v", err)
	}
	if !hasStepModule(spec, "ansible.builtin.systemd_service") || hasStepModule(spec, "ansible.posix.mount") {
		t.Errorf("expected systemd policy on systemd host, steps: %+v", spec.Steps)
	}
}

func TestRcloneCompileInstall_AutomountTargetWithParentSegment(t *testing.T) {
	actor := rcloneActor(t)
	opts := validInstallOpts()
	opts["mountTarget"] = "/mnt/.."
	opts["policy"] = "systemd-automount"
	// The escaped target yields a unit name containing "..", which systemd rejects.
	if _, err := actor.Compile(plugin.HostFacts{OSFamily: "linux"}, "install_remote", opts); err == nil {
		t.Error("expected error for target that escapes to an invalid unit name")
	}
}

func TestRcloneCompileRemove_UnitSelectionAndSteps(t *testing.T) {
	actor := rcloneActor(t)
	facts := plugin.HostFacts{OSFamily: "linux"}

	// automount policy stops the automount unit derived from the mount target.
	spec, err := actor.Compile(facts, "remove_remote", map[string]any{
		"name": "hetzner", "mountTarget": "/mnt/rclone/hetzner", "policy": "systemd-automount",
	})
	if err != nil {
		t.Fatalf("compile remove automount: %v", err)
	}
	if first := spec.Steps[0]; first.Params["name"] != "mnt-rclone-hetzner.automount" {
		t.Errorf("expected automount unit to be stopped first, got %+v", first.Params)
	}
	if !hasStepModule(spec, "ansible.posix.mount") {
		t.Error("expected an unmount step when a mount target is supplied")
	}

	// Without a target the service unit is stopped and nothing is unmounted.
	noTarget, err := actor.Compile(facts, "remove_remote", map[string]any{"name": "hetzner"})
	if err != nil {
		t.Fatalf("compile remove without target: %v", err)
	}
	if first := noTarget.Steps[0]; first.Params["name"] != "rclone-hetzner.service" {
		t.Errorf("expected service unit to be stopped first, got %+v", first.Params)
	}
	if hasStepModule(noTarget, "ansible.posix.mount") {
		t.Error("expected no unmount step without a mount target")
	}

	// User scope propagates to every systemd_service step.
	userSpec, err := actor.Compile(facts, "remove_remote", map[string]any{"name": "hetzner", "scope": "user"})
	if err != nil {
		t.Fatalf("compile remove user scope: %v", err)
	}
	for _, s := range userSpec.Steps {
		if s.Module != "ansible.builtin.systemd_service" {
			continue
		}
		if s.Params["scope"] != "user" {
			t.Errorf("expected scope=user, got %+v", s.Params)
		}
		if _, ok := s.Params["become"]; ok {
			t.Errorf("user scope must not set become: %+v", s.Params)
		}
	}
}

func TestRcloneCompileRemove_UnnormalizableAutomountTarget(t *testing.T) {
	actor := rcloneActor(t)
	if _, err := actor.Compile(plugin.HostFacts{OSFamily: "linux"}, "remove_remote", map[string]any{
		"name": "hetzner", "mountTarget": "..", "policy": "systemd-automount",
	}); err == nil {
		t.Error("expected error for unnormalizable automount target")
	}
}

package taskapi

import (
	"context"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// TestDefaultExecutorParameterHandling exercises the built-in executors
// directly so their defensive error branches are covered even though the
// Registry validates parameters before reaching them.
func TestDefaultExecutorParameterHandling(t *testing.T) {
	ctx := context.Background()
	facts := plugin.HostFacts{NodeID: "node-1"}

	playbook := newDefaultAnsiblePlaybookExecutor()
	if _, err := playbook.Compile(ctx, facts, TaskParams{}); err == nil {
		t.Error("expected missing playbook to fail")
	}
	spec, err := playbook.Compile(ctx, facts, TaskParams{Options: map[string]any{"playbook": "site.yml", "tags": "web"}})
	if err != nil {
		t.Fatalf("compile playbook: %v", err)
	}
	if spec.Steps[0].Params["tags"] != "web" {
		t.Errorf("expected tags to be forwarded, got %+v", spec.Steps[0].Params)
	}

	service := newDefaultServiceControlExecutor()
	for _, params := range []TaskParams{
		{},
		{Options: map[string]any{"service": "sshd"}},
	} {
		if _, err := service.Compile(ctx, facts, params); err == nil {
			t.Errorf("expected service control to reject %+v", params.Options)
		}
	}
	spec, err = service.Compile(ctx, facts, TaskParams{Options: map[string]any{"service": "sshd", "state": "enabled"}})
	if err != nil || spec.Steps[0].Params["enabled"] != true {
		t.Errorf("expected enabled state, got %+v err=%v", spec.Steps, err)
	}
	if _, hasState := spec.Steps[0].Params["state"]; hasState {
		t.Error("enabled state should not set a systemd state")
	}
	spec, err = service.Compile(ctx, facts, TaskParams{Options: map[string]any{"service": "sshd", "state": "disabled"}})
	if err != nil || spec.Steps[0].Params["enabled"] != false {
		t.Errorf("expected disabled state, got %+v err=%v", spec.Steps, err)
	}
	spec, err = service.Compile(ctx, facts, TaskParams{Options: map[string]any{"service": "sshd", "state": "reloaded"}})
	if err != nil || spec.Steps[0].Params["state"] != "reloaded" {
		t.Errorf("expected default state branch, got %+v err=%v", spec.Steps, err)
	}

	probe := newDefaultHostProbeExecutor()
	spec, err = probe.Compile(ctx, facts, TaskParams{})
	if err != nil {
		t.Fatalf("compile host probe: %v", err)
	}
	if spec.Name != "Probe host node-1" || spec.Steps[0].Module != "ansible.builtin.setup" {
		t.Errorf("unexpected host probe spec: %+v", spec)
	}

	backup := newDefaultBackupSnapshotExecutor(nil)
	if _, err := backup.Compile(ctx, facts, TaskParams{}); err == nil {
		t.Error("expected missing repository to fail")
	}
	spec, err = backup.Compile(ctx, facts, TaskParams{Options: map[string]any{"repository": "/srv/backups"}})
	if err != nil || spec.Name != "Backup snapshot on /srv/backups" {
		t.Errorf("expected default snapshot operation, got %q err=%v", spec.Name, err)
	}
	spec, err = backup.Compile(ctx, facts, TaskParams{Options: map[string]any{"repository": "/srv/backups", "operation": "check"}})
	if err != nil || spec.Name != "Backup check on /srv/backups" {
		t.Errorf("expected explicit check operation, got %q err=%v", spec.Name, err)
	}
	if _, err := backup.Compile(ctx, facts, TaskParams{PluginID: "storage/does-not-exist"}); err == nil {
		t.Error("expected plugin-backed backup compilation to fail for an unknown plugin")
	}

	storage := newDefaultStorageOpExecutor(nil)
	for _, params := range []TaskParams{
		{},
		{Options: map[string]any{"target": "tank"}},
	} {
		if _, err := storage.Compile(ctx, facts, params); err == nil {
			t.Errorf("expected storage op to reject %+v", params.Options)
		}
	}
	spec, err = storage.Compile(ctx, facts, TaskParams{Options: map[string]any{"target": "tank", "operation": "scrub"}})
	if err != nil || spec.Name != "Storage scrub on tank" {
		t.Errorf("expected storage op spec, got %q err=%v", spec.Name, err)
	}
	if _, err := storage.Compile(ctx, facts, TaskParams{PluginID: "storage/does-not-exist"}); err == nil {
		t.Error("expected plugin-backed storage compilation to fail for an unknown plugin")
	}
}

package nfs_test

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

func TestCompile_NilOptionsUseDefaultsAndCanonicalLayout(t *testing.T) {
	task, err := registeredPlugin(t).Compile(plugin.HostFacts{NodeID: "node1"}, " NFS ", nil)
	if err != nil {
		t.Fatalf("Compile() error = %v", err)
	}
	if len(task.Steps) != 2 {
		t.Fatalf("Compile() steps = %d, want 2", len(task.Steps))
	}

	line := task.Steps[0]
	if line.Name != "Configure NFS export for /export" {
		t.Errorf("step name = %q, want path-aware name", line.Name)
	}
	if line.Module != "ansible.builtin.lineinfile" {
		t.Errorf("step module = %q, want ansible.builtin.lineinfile", line.Module)
	}
	wantParams := map[string]any{
		"path":   "/etc/exports",
		"line":   "/export *(rw,sync,no_subtree_check)",
		"state":  "present",
		"create": true,
		"mode":   "0644",
	}
	for key, want := range wantParams {
		if got := line.Params[key]; got != want {
			t.Errorf("step param %q = %v, want %v", key, got, want)
		}
	}
	if line.Become == nil || !*line.Become {
		t.Errorf("expected task-level become, got %+v", line)
	}

	reload := task.Steps[1]
	if reload.Module != "ansible.builtin.command" || reload.Params["cmd"] != "exportfs -ra" {
		t.Errorf("reload step = %+v, want command exportfs -ra", reload)
	}
}

func TestCompile_IgnoresNonStringOptionValues(t *testing.T) {
	task, err := registeredPlugin(t).Compile(plugin.HostFacts{NodeID: "node1"}, "export", map[string]any{
		"path":    42,
		"client":  []string{"10.0.0.0/8"},
		"options": true,
		"state":   7,
	})
	if err != nil {
		t.Fatalf("Compile() error = %v", err)
	}
	if got, want := task.Steps[0].Params["line"], "/export *(rw,sync,no_subtree_check)"; got != want {
		t.Errorf("export line = %v, want %q when option values are not strings", got, want)
	}
	if got := task.Steps[0].Params["state"]; got != "present" {
		t.Errorf("state = %v, want present when the option value is not a string", got)
	}
}

func TestCompile_HonorsAbsentState(t *testing.T) {
	task, err := registeredPlugin(t).Compile(plugin.HostFacts{NodeID: "node1"}, "export", map[string]any{
		"path":  "/srv/old",
		"state": "absent",
	})
	if err != nil {
		t.Fatalf("Compile() error = %v", err)
	}
	if got := task.Steps[0].Params["state"]; got != "absent" {
		t.Errorf("state = %v, want absent", got)
	}
}

func TestCompileTask_TrimsActionAndRejectsNonStringActionParam(t *testing.T) {
	p := registeredPlugin(t)
	facts := plugin.HostFacts{NodeID: "node1", OSFamily: "linux"}

	task, err := p.CompileTask(context.Background(), facts, newapi.TaskRequest{
		Action: "  NFS  ",
		Params: map[string]any{"path": "/srv/media"},
	})
	if err != nil {
		t.Fatalf("CompileTask() error = %v", err)
	}
	if got, want := task.Steps[0].Params["line"], "/srv/media *(rw,sync,no_subtree_check)"; got != want {
		t.Errorf("export line = %v, want %q", got, want)
	}

	if _, err := p.CompileTask(context.Background(), facts, newapi.TaskRequest{
		Params: map[string]any{"action": 7},
	}); err == nil || !strings.Contains(err.Error(), "action is required") {
		t.Errorf("CompileTask() error = %v, want action required for a non-string action param", err)
	}
}

func TestValidateAction_NormalizesAliasAndRejectsBlankAction(t *testing.T) {
	p := registeredPlugin(t)
	facts := plugin.HostFacts{NodeID: "node1", OSFamily: "linux"}

	if err := p.ValidateAction(facts, "  NFS  ", map[string]any{"path": "/export/data"}); err != nil {
		t.Errorf("ValidateAction() error = %v, want the NFS alias to validate as export", err)
	}
	if err := p.ValidateAction(facts, "   ", nil); err == nil {
		t.Error("ValidateAction() error = nil, want unsupported action for a blank name")
	}
}

func TestManagementActions_ExportOptionSchema(t *testing.T) {
	actions := registeredPlugin(t).ManagementActions()
	if len(actions) != 1 {
		t.Fatalf("ManagementActions() = %d actions, want 1", len(actions))
	}
	opts := actions[0].Options
	if len(opts) != 4 {
		t.Fatalf("export options = %d, want 4 (%+v)", len(opts), opts)
	}

	byName := make(map[string]plugin.OptionSchema, len(opts))
	for _, o := range opts {
		byName[o.Name] = o
	}
	if !byName["path"].Required {
		t.Error("path option is not required")
	}
	if byName["client"].Default != "*" {
		t.Errorf("client default = %v, want *", byName["client"].Default)
	}
	if byName["options"].Default != "rw,sync,no_subtree_check" {
		t.Errorf("options default = %v, want rw,sync,no_subtree_check", byName["options"].Default)
	}
	state := byName["state"]
	if state.Type != "select" || state.Default != "present" || len(state.Enum) != 2 {
		t.Errorf("state option = %+v, want select present/absent defaulting to present", state)
	}
}

package bmc

import (
	"slices"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

var acceptedPowerStates = []string{"on", "off", "soft", "reset", "cycle"}

func TestManagementActions(t *testing.T) {
	actions := New().ManagementActions()
	if len(actions) != 1 {
		t.Fatalf("ManagementActions() = %d entries, want exactly power", len(actions))
	}
	spec := actions[0]
	if spec.Name != "power" {
		t.Errorf("action name = %q, want power", spec.Name)
	}
	if spec.Label != "Power Control" {
		t.Errorf("label = %q, want Power Control", spec.Label)
	}
	if spec.Description != "Change the server's power state through the BMC" {
		t.Errorf("description = %q", spec.Description)
	}
	if spec.Category != newapi.ActionCategoryLifecycle {
		t.Errorf("category = %q, want %q", spec.Category, newapi.ActionCategoryLifecycle)
	}
	if spec.Idempotent {
		t.Error("power must not be idempotent")
	}
	if !spec.Dangerous {
		t.Error("power must be marked dangerous")
	}
	if spec.ConfirmPrompt == "" {
		t.Error("confirm prompt must not be empty")
	}
	if !slices.Contains(spec.InvalidatesKinds, plugin.KindSystem) {
		t.Errorf("invalidates = %v, want KindSystem", spec.InvalidatesKinds)
	}
	if len(spec.Options) != 1 {
		t.Fatalf("options = %+v, want exactly state", spec.Options)
	}
	opt := spec.Options[0]
	if opt.Name != "state" || opt.Type != "select" || !opt.Required {
		t.Errorf("state option = %+v, want required select", opt)
	}
	if !slices.Equal(opt.Enum, acceptedPowerStates) {
		t.Errorf("state enum = %v, want %v", opt.Enum, acceptedPowerStates)
	}
	if !strings.Contains(opt.Description, "ipmitool power") {
		t.Errorf("state description = %q, want it to name the ipmitool power subcommand", opt.Description)
	}
}

func TestActionsProjectsManagementActions(t *testing.T) {
	p := New()
	legacy := p.Actions()
	mgmt := p.ManagementActions()
	if len(legacy) != 1 || len(legacy) != len(mgmt) {
		t.Fatalf("Actions() = %d, ManagementActions() = %d, want 1 each", len(legacy), len(mgmt))
	}
	if legacy[0].Name != "power" {
		t.Errorf("Actions()[0].Name = %q, want power", legacy[0].Name)
	}
	if legacy[0].Label != mgmt[0].Label || legacy[0].Description != mgmt[0].Description {
		t.Errorf("Actions()[0] = %+v, want projection of %+v", legacy[0], mgmt[0])
	}
}

func TestValidateActionAcceptsPowerStates(t *testing.T) {
	for _, state := range acceptedPowerStates {
		if err := New().ValidateAction(linuxFacts(), "power", map[string]any{"state": state}); err != nil {
			t.Errorf("ValidateAction(power, state=%q) = %v, want accepted", state, err)
		}
	}
}

func TestValidateActionRejectsInvalidInput(t *testing.T) {
	cases := []struct {
		name   string
		action string
		opts   map[string]any
	}{
		{"unknown action", "reboot", map[string]any{"state": "off"}},
		{"missing state", "power", map[string]any{}},
		{"nil options", "power", nil},
		{"nil state", "power", map[string]any{"state": nil}},
		{"empty state", "power", map[string]any{"state": ""}},
		{"int state", "power", map[string]any{"state": 1}},
		{"bool state", "power", map[string]any{"state": true}},
		{"uppercase", "power", map[string]any{"state": "ON"}},
		{"trailing space", "power", map[string]any{"state": "off "}},
		{"leading space", "power", map[string]any{"state": " off"}},
		{"two words", "power", map[string]any{"state": "power off"}},
		{"semicolon injection", "power", map[string]any{"state": "off; rm -rf /"}},
		{"command substitution", "power", map[string]any{"state": "$(id)"}},
		{"backticks", "power", map[string]any{"state": "`id`"}},
		{"all flag", "power", map[string]any{"state": "--all"}},
		{"newline", "power", map[string]any{"state": "off\nnow"}},
		{"unknown extra option", "power", map[string]any{"state": "off", "extra": "x"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := New().ValidateAction(linuxFacts(), tc.action, tc.opts); err == nil {
				t.Errorf("ValidateAction(%q, %v) = nil, want an error", tc.action, tc.opts)
			}
		})
	}
}

func TestValidateActionErrorsNameTheProblemWithoutEchoingValues(t *testing.T) {
	p := New()

	err := p.ValidateAction(linuxFacts(), "reboot", map[string]any{"state": "off"})
	if err == nil || !strings.Contains(err.Error(), "unsupported bmc action: reboot") {
		t.Errorf("unknown action error = %v, want it to name the unsupported action", err)
	}

	err = p.ValidateAction(linuxFacts(), "power", map[string]any{"state": "off", "extra": "x"})
	if err == nil || !strings.Contains(err.Error(), "extra") || !strings.Contains(err.Error(), "unknown option") {
		t.Errorf("unknown option error = %v, want it to name the extra option", err)
	}

	err = p.ValidateAction(linuxFacts(), "power", map[string]any{"state": 1})
	if err == nil || !strings.Contains(err.Error(), "state") || !strings.Contains(err.Error(), "int") {
		t.Errorf("type error = %v, want it to name the option and the Go type", err)
	}

	for _, bad := range []string{"ON", "off ", "off; rm -rf /", "$(id)", "`id`", "--all", "off\nnow"} {
		err = p.ValidateAction(linuxFacts(), "power", map[string]any{"state": bad})
		if err == nil {
			t.Fatalf("state %q: expected an error", bad)
		}
		if !strings.Contains(err.Error(), "state") {
			t.Errorf("state %q: error %v does not name the option", bad, err)
		}
		for _, allowed := range acceptedPowerStates {
			if !strings.Contains(err.Error(), allowed) {
				t.Errorf("state %q: error %v does not name allowed value %q", bad, err, allowed)
			}
		}
		if strings.Contains(err.Error(), bad) {
			t.Errorf("state %q: error %v echoes the rejected value", bad, err)
		}
	}
}

func TestCompilePower(t *testing.T) {
	for _, state := range acceptedPowerStates {
		t.Run(state, func(t *testing.T) {
			task, err := New().Compile(linuxFacts(), "power", map[string]any{"state": state})
			if err != nil {
				t.Fatalf("Compile(power, %q) error = %v", state, err)
			}
			if want := "BMC power " + state; task.Name != want {
				t.Errorf("task name = %q, want %q", task.Name, want)
			}
			if len(task.Steps) != 1 {
				t.Fatalf("steps = %+v, want exactly one", task.Steps)
			}
			step := task.Steps[0]
			if want := "ipmitool power " + state; step.Name != want {
				t.Errorf("step name = %q, want %q", step.Name, want)
			}
			if step.Module != "ansible.builtin.command" {
				t.Errorf("module = %q, want ansible.builtin.command", step.Module)
			}
			if step.Module == "ansible.builtin.shell" {
				t.Error("compiled step must never use ansible.builtin.shell")
			}
			if step.Become != nil && *step.Become {
				t.Errorf("become = %v, want false/unset", *step.Become)
			}
			if len(step.Params) != 1 {
				t.Errorf("params = %v, want only argv", step.Params)
			}
			argv, ok := step.Params["argv"].([]string)
			if !ok {
				t.Fatalf("argv = %T, want []string", step.Params["argv"])
			}
			wantArgv := []string{"ipmitool", "power", state}
			if !slices.Equal(argv, wantArgv) {
				t.Errorf("argv = %v, want %v", argv, wantArgv)
			}
		})
	}
}

func TestCompileInvalidInputReturnsZeroTaskSpec(t *testing.T) {
	cases := []struct {
		name   string
		action string
		opts   map[string]any
	}{
		{"bad state", "power", map[string]any{"state": "bogus"}},
		{"injection state", "power", map[string]any{"state": "off; rm -rf /"}},
		{"non-string state", "power", map[string]any{"state": 1}},
		{"nil state", "power", map[string]any{"state": nil}},
		{"missing state", "power", map[string]any{}},
		{"unknown extra option", "power", map[string]any{"state": "off", "extra": "x"}},
		{"unknown action", "reboot", map[string]any{"state": "off"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task, err := New().Compile(linuxFacts(), tc.action, tc.opts)
			if err == nil {
				t.Errorf("Compile(%q, %v) = %+v, want an error", tc.action, tc.opts, task)
			}
			if task.Name != "" || len(task.Steps) != 0 || len(task.SecretsMasked) != 0 {
				t.Errorf("Compile(%q, %v) = %+v, want the zero TaskSpec", tc.action, tc.opts, task)
			}
		})
	}
}

func TestCompileNeverUsesShell(t *testing.T) {
	for _, state := range acceptedPowerStates {
		task, err := New().Compile(linuxFacts(), "power", map[string]any{"state": state})
		if err != nil {
			t.Fatalf("Compile(%q) error = %v", state, err)
		}
		for _, step := range task.Steps {
			if step.Module == "ansible.builtin.shell" {
				t.Errorf("state %q compiled ansible.builtin.shell", state)
			}
		}
	}
}

func TestPluginImplementsManagementPlugin(t *testing.T) {
	var _ newapi.ManagementPlugin = New()
}

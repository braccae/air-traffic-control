package kubernetes

import (
	"slices"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// longName renders a node name of exactly n lowercase characters.
func longName(n int) string { return strings.Repeat("a", n) }

func TestManagementActions(t *testing.T) {
	actions := New().ManagementActions()
	if len(actions) != 2 {
		t.Fatalf("ManagementActions() = %d entries, want exactly cordon and uncordon", len(actions))
	}

	want := map[string]struct {
		label  string
		prompt string
	}{
		"cordon":   {label: "Cordon Node", prompt: "Cordon this node? New pods will no longer be scheduled on it."},
		"uncordon": {label: "Uncordon Node", prompt: "Uncordon this node? New pods may be scheduled on it again."},
	}
	for _, spec := range actions {
		expected, ok := want[spec.Name]
		if !ok {
			t.Errorf("unexpected action %q", spec.Name)
			continue
		}
		delete(want, spec.Name)
		if spec.Label != expected.label {
			t.Errorf("%s label = %q, want %q", spec.Name, spec.Label, expected.label)
		}
		if spec.ConfirmPrompt != expected.prompt {
			t.Errorf("%s confirm prompt = %q, want %q", spec.Name, spec.ConfirmPrompt, expected.prompt)
		}
		if spec.Category != newapi.ActionCategoryMaintenance {
			t.Errorf("%s category = %q, want maintenance", spec.Name, spec.Category)
		}
		if !spec.Idempotent {
			t.Errorf("%s must be idempotent", spec.Name)
		}
		if !spec.Dangerous {
			t.Errorf("%s must be marked dangerous (the UI confirmation is the gate)", spec.Name)
		}
		if !slices.Equal(spec.InvalidatesKinds, []plugin.Kind{plugin.KindSystem}) {
			t.Errorf("%s invalidates = %v, want [system]", spec.Name, spec.InvalidatesKinds)
		}
		if len(spec.Options) != 1 {
			t.Fatalf("%s options = %+v, want exactly node", spec.Name, spec.Options)
		}
		opt := spec.Options[0]
		if opt.Name != "node" || opt.Type != "string" || !opt.Required {
			t.Errorf("%s node option = %+v, want a required string", spec.Name, opt)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing actions: %v", want)
	}
}

func TestActionsProjectsManagementActions(t *testing.T) {
	p := New()
	legacy := p.Actions()
	mgmt := p.ManagementActions()
	if len(legacy) != len(mgmt) {
		t.Fatalf("Actions() = %d, ManagementActions() = %d", len(legacy), len(mgmt))
	}
	for i := range mgmt {
		if legacy[i].Name != mgmt[i].Name || legacy[i].Label != mgmt[i].Label {
			t.Errorf("Actions()[%d] = %+v, want the projection of %+v", i, legacy[i], mgmt[i])
		}
	}
}

func TestValidateActionAcceptsNodeNames(t *testing.T) {
	names := []string{
		"worker-1",
		"node1.k3s.local",
		longName(253),
	}
	for _, action := range []string{"cordon", "uncordon"} {
		for _, name := range names {
			if err := New().ValidateAction(linuxFacts(), action, map[string]any{"node": name}); err != nil {
				t.Errorf("%s(%d-char %q) = %v, want accepted", action, len(name), name, err)
			}
		}
	}
}

func TestValidateActionRejectsBadNodeNames(t *testing.T) {
	cases := []struct {
		name string
		opts map[string]any
	}{
		{"empty string", map[string]any{"node": ""}},
		{"missing option", map[string]any{}},
		{"nil options", nil},
		{"nil value", map[string]any{"node": nil}},
		{"int value", map[string]any{"node": 42}},
		{"uppercase", map[string]any{"node": "Uppercase"}},
		{"space", map[string]any{"node": "node 1"}},
		{"semicolon", map[string]any{"node": "node;rm -rf /"}},
		{"command substitution", map[string]any{"node": "$(id)"}},
		{"backticks", map[string]any{"node": "`id`"}},
		{"all flag", map[string]any{"node": "--all"}},
		{"leading dash", map[string]any{"node": "-node"}},
		{"trailing dash", map[string]any{"node": "node-"}},
		{"slash", map[string]any{"node": "a/b"}},
		{"dot only", map[string]any{"node": ".."}},
		{"too long", map[string]any{"node": longName(254)}},
		{"newline", map[string]any{"node": "node\n1"}},
	}
	for _, action := range []string{"cordon", "uncordon"} {
		for _, tc := range cases {
			if err := New().ValidateAction(linuxFacts(), action, tc.opts); err == nil {
				t.Errorf("%s with %s: expected an error", action, tc.name)
			}
		}
	}
}

func TestValidateActionNamesTheNodeNameRule(t *testing.T) {
	err := New().ValidateAction(linuxFacts(), "cordon", map[string]any{"node": "--all"})
	if err == nil || !strings.Contains(err.Error(), "DNS-1123") {
		t.Errorf("err = %v, want the DNS-1123 rule named", err)
	}
}

func TestValidateActionUnknownAction(t *testing.T) {
	err := New().ValidateAction(linuxFacts(), "drain", map[string]any{"node": "worker-1"})
	if err == nil || !strings.Contains(err.Error(), "drain") {
		t.Errorf("err = %v, want the unknown action named", err)
	}
}

func TestCompileCordonAndUncordon(t *testing.T) {
	cases := []struct {
		action string
		name   string
		task   string
	}{
		{action: "cordon", name: "worker-1", task: "Cordon Kubernetes node worker-1"},
		{action: "uncordon", name: "worker-1", task: "Uncordon Kubernetes node worker-1"},
	}
	for _, tc := range cases {
		task, err := New().Compile(linuxFacts(), tc.action, map[string]any{"node": tc.name})
		if err != nil {
			t.Fatalf("%s: %v", tc.action, err)
		}
		if task.Name != tc.task {
			t.Errorf("%s task name = %q, want %q", tc.action, task.Name, tc.task)
		}
		if len(task.Steps) != 1 {
			t.Fatalf("%s steps = %+v, want exactly one", tc.action, task.Steps)
		}
		step := task.Steps[0]
		if step.Module != "ansible.builtin.command" {
			t.Errorf("%s module = %q, want ansible.builtin.command", tc.action, step.Module)
		}
		if step.Become != nil {
			t.Errorf("%s become = %v, want unset", tc.action, *step.Become)
		}
		if len(step.Params) != 1 {
			t.Errorf("%s params = %v, want only argv", tc.action, step.Params)
		}
		argv, ok := step.Params["argv"].([]string)
		if !ok {
			t.Fatalf("%s argv = %T, want []string", tc.action, step.Params["argv"])
		}
		if want := []string{"kubectl", tc.action, tc.name}; !slices.Equal(argv, want) {
			t.Errorf("%s argv = %v, want %v", tc.action, argv, want)
		}
	}
}

func TestCompileInvalidNodeReturnsZeroTaskSpec(t *testing.T) {
	for _, opts := range []map[string]any{
		{"node": "--all"},
		{"node": 42},
		{},
	} {
		task, err := New().Compile(linuxFacts(), "cordon", opts)
		if err == nil {
			t.Errorf("Compile(%v) = %+v, want an error", opts, task)
			continue
		}
		if task.Name != "" || len(task.Steps) != 0 || len(task.SecretsMasked) != 0 {
			t.Errorf("Compile(%v) = %+v, want the zero TaskSpec", opts, task)
		}
	}
}

func TestCompileExtraOptionsNeverReachArgv(t *testing.T) {
	task, err := New().Compile(linuxFacts(), "uncordon", map[string]any{"node": "worker-1", "extra": "x"})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	argv := task.Steps[0].Params["argv"].([]string)
	if slices.Contains(argv, "x") || slices.Contains(argv, "extra") {
		t.Errorf("argv = %v, want no extra option", argv)
	}
	if want := []string{"kubectl", "uncordon", "worker-1"}; !slices.Equal(argv, want) {
		t.Errorf("argv = %v, want %v", argv, want)
	}
}

func TestCompiledStepsNeverUseShell(t *testing.T) {
	for _, action := range []string{"cordon", "uncordon"} {
		task, err := New().Compile(linuxFacts(), action, map[string]any{"node": "worker-1"})
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		for _, step := range task.Steps {
			if step.Module == "ansible.builtin.shell" {
				t.Errorf("%s compiled a shell step: %+v", action, step)
			}
		}
	}
}

func TestValidNodeNameEdgeCases(t *testing.T) {
	valid := []string{"a", "0", "a.b", "a-b.c-d", "k3s-node.local"}
	for _, name := range valid {
		if !validNodeName(name) {
			t.Errorf("validNodeName(%q) = false, want true", name)
		}
	}
	invalid := []string{"", ".", "a..b", ".a", "a.", "-a", "a-", "A", "a_b", "a b", "a\nb", longName(254)}
	for _, name := range invalid {
		if validNodeName(name) {
			t.Errorf("validNodeName(%q) = true, want false", name)
		}
	}
}

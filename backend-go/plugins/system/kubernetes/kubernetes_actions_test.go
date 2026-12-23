package kubernetes

import (
	"slices"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// longName renders a DNS name of exactly n lowercase characters.
func longName(n int) string { return strings.Repeat("a", n) }

func TestManagementActions(t *testing.T) {
	actions := New().ManagementActions()
	if len(actions) != 4 {
		t.Fatalf("ManagementActions() = %d entries, want exactly cordon, uncordon, drain and scale", len(actions))
	}

	want := map[string]struct {
		label      string
		prompt     string
		category   newapi.ManagementActionCategory
		idempotent bool
	}{
		"cordon":   {label: "Cordon Node", prompt: "Cordon this node? New pods will no longer be scheduled on it.", category: newapi.ActionCategoryMaintenance, idempotent: true},
		"uncordon": {label: "Uncordon Node", prompt: "Uncordon this node? New pods may be scheduled on it again.", category: newapi.ActionCategoryMaintenance, idempotent: true},
		"drain":    {label: "Drain Node", prompt: "Drain this node? Its pods will be evicted and rescheduled elsewhere; the node stays unschedulable until uncordoned.", category: newapi.ActionCategoryMaintenance, idempotent: false},
		"scale":    {label: "Scale Workload", prompt: "Scale this workload? Every pod above the new replica count is stopped immediately; scaling to zero stops all of them.", category: newapi.ActionCategoryConfiguration, idempotent: true},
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
		if spec.Category != expected.category {
			t.Errorf("%s category = %q, want %q", spec.Name, spec.Category, expected.category)
		}
		if spec.Idempotent != expected.idempotent {
			t.Errorf("%s idempotent = %v, want %v", spec.Name, spec.Idempotent, expected.idempotent)
		}
		if !spec.Dangerous {
			t.Errorf("%s must be marked dangerous (the UI confirmation is the gate)", spec.Name)
		}
		if !slices.Equal(spec.InvalidatesKinds, []plugin.Kind{plugin.KindSystem}) {
			t.Errorf("%s invalidates = %v, want [system]", spec.Name, spec.InvalidatesKinds)
		}
		switch spec.Name {
		case "drain":
			assertDrainOptions(t, spec.Options)
		case "scale":
			assertScaleOptions(t, spec.Options)
		default:
			if len(spec.Options) != 1 {
				t.Fatalf("%s options = %+v, want exactly node", spec.Name, spec.Options)
			}
			opt := spec.Options[0]
			if opt.Name != "node" || opt.Type != "string" || !opt.Required {
				t.Errorf("%s node option = %+v, want a required string", spec.Name, opt)
			}
		}
	}
	if len(want) != 0 {
		t.Errorf("missing actions: %v", want)
	}
}

// assertDrainOptions checks drain's option schemas: the four declared options,
// in order, with their types, required flags and defaults.
func assertDrainOptions(t *testing.T, options []plugin.OptionSchema) {
	t.Helper()
	want := []struct {
		name     string
		typ      string
		required bool
		def      any
	}{
		{name: "node", typ: "string", required: true},
		{name: "deleteEmptyDirData", typ: "bool", def: false},
		{name: "force", typ: "bool", def: false},
		{name: "timeoutSeconds", typ: "int", def: 300},
	}
	if len(options) != len(want) {
		t.Fatalf("drain options = %+v, want exactly %d", options, len(want))
	}
	for i, w := range want {
		got := options[i]
		if got.Name != w.name || got.Type != w.typ || got.Required != w.required || got.Default != w.def {
			t.Errorf("drain option[%d] = %+v, want name=%q type=%q required=%v default=%v", i, got, w.name, w.typ, w.required, w.def)
		}
	}
}

// assertScaleOptions checks scale's option schemas: the four declared options,
// in order, with their types, required flags, defaults and enum.
func assertScaleOptions(t *testing.T, options []plugin.OptionSchema) {
	t.Helper()
	want := []struct {
		name     string
		typ      string
		required bool
		def      any
		enum     []string
	}{
		{name: "kind", typ: "select", def: "deployment", enum: []string{"deployment", "statefulset"}},
		{name: "namespace", typ: "string", required: true},
		{name: "name", typ: "string", required: true},
		{name: "replicas", typ: "int", required: true},
	}
	if len(options) != len(want) {
		t.Fatalf("scale options = %+v, want exactly %d", options, len(want))
	}
	for i, w := range want {
		got := options[i]
		if got.Name != w.name || got.Type != w.typ || got.Required != w.required || got.Default != w.def || !slices.Equal(got.Enum, w.enum) {
			t.Errorf("scale option[%d] = %+v, want name=%q type=%q required=%v default=%v enum=%v", i, got, w.name, w.typ, w.required, w.def, w.enum)
		}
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
	for _, action := range []string{"cordon", "uncordon", "drain"} {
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
	for _, action := range []string{"cordon", "uncordon", "drain"} {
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
	err := New().ValidateAction(linuxFacts(), "delete", map[string]any{"node": "worker-1"})
	if err == nil || !strings.Contains(err.Error(), "delete") {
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

func TestValidateActionDrainOptions(t *testing.T) {
	accepted := []map[string]any{
		{"node": "worker-1"},
		{"node": "worker-1", "deleteEmptyDirData": true, "force": true, "timeoutSeconds": 30},
		{"node": "worker-1", "timeoutSeconds": 1800.0},
		{"node": "worker-1", "timeoutSeconds": int64(60)},
		{"node": "worker-1", "deleteEmptyDirData": false, "force": false},
	}
	for _, opts := range accepted {
		if err := New().ValidateAction(linuxFacts(), "drain", opts); err != nil {
			t.Errorf("drain(%v) = %v, want accepted", opts, err)
		}
	}
	rejected := []struct {
		name string
		opts map[string]any
	}{
		{"deleteEmptyDirData string", map[string]any{"node": "worker-1", "deleteEmptyDirData": "true"}},
		{"deleteEmptyDirData int", map[string]any{"node": "worker-1", "deleteEmptyDirData": 1}},
		{"deleteEmptyDirData nil", map[string]any{"node": "worker-1", "deleteEmptyDirData": nil}},
		{"force string", map[string]any{"node": "worker-1", "force": "false"}},
		{"force int", map[string]any{"node": "worker-1", "force": 0}},
		{"timeout string", map[string]any{"node": "worker-1", "timeoutSeconds": "300"}},
		{"timeout bool", map[string]any{"node": "worker-1", "timeoutSeconds": true}},
		{"timeout nil", map[string]any{"node": "worker-1", "timeoutSeconds": nil}},
		{"timeout below range", map[string]any{"node": "worker-1", "timeoutSeconds": 29}},
		{"timeout above range", map[string]any{"node": "worker-1", "timeoutSeconds": 1801}},
		{"timeout fractional", map[string]any{"node": "worker-1", "timeoutSeconds": 30.5}},
		{"timeout negative", map[string]any{"node": "worker-1", "timeoutSeconds": -1}},
		{"timeout int64 below range", map[string]any{"node": "worker-1", "timeoutSeconds": int64(29)}},
		{"timeout float above range", map[string]any{"node": "worker-1", "timeoutSeconds": 1801.0}},
	}
	for _, tc := range rejected {
		if err := New().ValidateAction(linuxFacts(), "drain", tc.opts); err == nil {
			t.Errorf("drain with %s: expected an error", tc.name)
		}
	}
}

func TestValidateActionDrainErrorsNameOptionAndRange(t *testing.T) {
	err := New().ValidateAction(linuxFacts(), "drain", map[string]any{"node": "worker-1", "timeoutSeconds": 29})
	if err == nil || !strings.Contains(err.Error(), "timeoutSeconds") ||
		!strings.Contains(err.Error(), "30") || !strings.Contains(err.Error(), "1800") {
		t.Errorf("err = %v, want the option and its allowed range named", err)
	}
	err = New().ValidateAction(linuxFacts(), "drain", map[string]any{"node": "worker-1", "force": "false"})
	if err == nil || !strings.Contains(err.Error(), "force") {
		t.Errorf("err = %v, want the bool option named", err)
	}
}

func TestValidateActionScaleAccepts(t *testing.T) {
	cases := []map[string]any{
		{"namespace": "default", "name": "web", "replicas": 3},
		{"namespace": "default", "name": "web", "replicas": 3, "kind": "statefulset"},
		{"namespace": "kube-system", "name": "db", "replicas": 0},
		{"namespace": "default", "name": "web", "replicas": 1000.0},
		{"namespace": "default", "name": "web", "replicas": int64(7)},
		{"namespace": "a-b", "name": "a.b-c", "replicas": 1, "kind": "deployment"},
	}
	for _, opts := range cases {
		if err := New().ValidateAction(linuxFacts(), "scale", opts); err != nil {
			t.Errorf("scale(%v) = %v, want accepted", opts, err)
		}
	}
}

func TestValidateActionScaleRejects(t *testing.T) {
	base := func(overrides map[string]any) map[string]any {
		opts := map[string]any{"namespace": "default", "name": "web", "replicas": 1}
		for k, v := range overrides {
			opts[k] = v
		}
		return opts
	}
	cases := []struct {
		name string
		opts map[string]any
	}{
		{"missing options", map[string]any{}},
		{"nil options", nil},
		{"namespace empty", base(map[string]any{"namespace": ""})},
		{"namespace uppercase", base(map[string]any{"namespace": "Default"})},
		{"namespace dot", base(map[string]any{"namespace": "a.b"})},
		{"namespace leading dash", base(map[string]any{"namespace": "-x"})},
		{"namespace trailing dash", base(map[string]any{"namespace": "x-"})},
		{"namespace too long", base(map[string]any{"namespace": longName(64)})},
		{"namespace non-string", base(map[string]any{"namespace": 1})},
		{"namespace nil", base(map[string]any{"namespace": nil})},
		{"name empty", base(map[string]any{"name": ""})},
		{"name uppercase", base(map[string]any{"name": "Web"})},
		{"name empty label", base(map[string]any{"name": "a..b"})},
		{"name leading dash", base(map[string]any{"name": "-x"})},
		{"name non-string", base(map[string]any{"name": 1})},
		{"name nil", base(map[string]any{"name": nil})},
		{"kind unknown enum", base(map[string]any{"kind": "daemonset"})},
		{"kind int", base(map[string]any{"kind": 1})},
		{"kind bool", base(map[string]any{"kind": true})},
		{"kind nil", base(map[string]any{"kind": nil})},
		{"replicas string", base(map[string]any{"replicas": "3"})},
		{"replicas bool", base(map[string]any{"replicas": true})},
		{"replicas nil", base(map[string]any{"replicas": nil})},
		{"replicas negative", base(map[string]any{"replicas": -1})},
		{"replicas above max", base(map[string]any{"replicas": 1001})},
		{"replicas fractional", base(map[string]any{"replicas": 2.5})},
	}
	for _, tc := range cases {
		if err := New().ValidateAction(linuxFacts(), "scale", tc.opts); err == nil {
			t.Errorf("scale with %s: expected an error", tc.name)
		}
	}
}

func TestValidateActionScaleErrorsNameOptionAndRange(t *testing.T) {
	err := New().ValidateAction(linuxFacts(), "scale", map[string]any{"namespace": "default", "name": "web", "replicas": 1001})
	if err == nil || !strings.Contains(err.Error(), "replicas") ||
		!strings.Contains(err.Error(), "0") || !strings.Contains(err.Error(), "1000") {
		t.Errorf("err = %v, want the replicas option and its allowed range named", err)
	}
	err = New().ValidateAction(linuxFacts(), "scale", map[string]any{"namespace": "default", "name": "web", "replicas": 1, "kind": 1})
	if err == nil || !strings.Contains(err.Error(), "kind") || !strings.Contains(err.Error(), "int") {
		t.Errorf("err = %v, want the kind option and its got type named", err)
	}
	err = New().ValidateAction(linuxFacts(), "scale", map[string]any{"namespace": "a.b", "name": "web", "replicas": 1})
	if err == nil || !strings.Contains(err.Error(), "DNS-1123") {
		t.Errorf("err = %v, want the namespace DNS-1123 rule named", err)
	}
	err = New().ValidateAction(linuxFacts(), "scale", map[string]any{"namespace": "default", "name": "a..b", "replicas": 1})
	if err == nil || !strings.Contains(err.Error(), "workload name") || !strings.Contains(err.Error(), "DNS-1123") {
		t.Errorf("err = %v, want the workload name and DNS-1123 rule named", err)
	}
}

func TestCompileDrain(t *testing.T) {
	cases := []struct {
		name string
		opts map[string]any
		argv []string
	}{
		{
			name: "defaults",
			opts: map[string]any{"node": "worker-1"},
			argv: []string{"kubectl", "drain", "worker-1", "--ignore-daemonsets", "--timeout=300s"},
		},
		{
			name: "all options",
			opts: map[string]any{"node": "worker-1", "deleteEmptyDirData": true, "force": true, "timeoutSeconds": 45},
			argv: []string{"kubectl", "drain", "worker-1", "--ignore-daemonsets", "--timeout=45s", "--delete-emptydir-data", "--force"},
		},
		{
			name: "explicit false flags and float timeout",
			opts: map[string]any{"node": "worker-1", "deleteEmptyDirData": false, "force": false, "timeoutSeconds": 1800.0},
			argv: []string{"kubectl", "drain", "worker-1", "--ignore-daemonsets", "--timeout=1800s"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task, err := New().Compile(linuxFacts(), "drain", tc.opts)
			if err != nil {
				t.Fatalf("Compile: %v", err)
			}
			if task.Name != "Drain Kubernetes node worker-1" {
				t.Errorf("task name = %q, want %q", task.Name, "Drain Kubernetes node worker-1")
			}
			if len(task.Steps) != 1 {
				t.Fatalf("steps = %+v, want exactly one", task.Steps)
			}
			step := task.Steps[0]
			if step.Name != "kubectl drain worker-1" {
				t.Errorf("step name = %q, want %q", step.Name, "kubectl drain worker-1")
			}
			if step.Module != "ansible.builtin.command" {
				t.Errorf("module = %q, want ansible.builtin.command", step.Module)
			}
			if step.Become != nil {
				t.Errorf("become = %v, want unset", *step.Become)
			}
			argv, ok := step.Params["argv"].([]string)
			if !ok {
				t.Fatalf("argv = %T, want []string", step.Params["argv"])
			}
			if !slices.Equal(argv, tc.argv) {
				t.Errorf("argv = %v, want %v", argv, tc.argv)
			}
		})
	}
}

func TestCompileDrainDeterministic(t *testing.T) {
	opts := map[string]any{"node": "worker-1", "deleteEmptyDirData": true, "force": true, "timeoutSeconds": 45}
	first, err := New().Compile(linuxFacts(), "drain", opts)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	second, err := New().Compile(linuxFacts(), "drain", opts)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	firstArgv := first.Steps[0].Params["argv"].([]string)
	secondArgv := second.Steps[0].Params["argv"].([]string)
	if !slices.Equal(firstArgv, secondArgv) {
		t.Errorf("argv changed between compilations: %v != %v", firstArgv, secondArgv)
	}
}

func TestCompileDrainInvalidOptionsReturnsZeroTaskSpec(t *testing.T) {
	for _, opts := range []map[string]any{
		{"node": "--all"},
		{"node": 42},
		{"node": "worker-1", "deleteEmptyDirData": "true"},
		{"node": "worker-1", "force": 0},
		{"node": "worker-1", "timeoutSeconds": "300"},
		{"node": "worker-1", "timeoutSeconds": 29},
		{"node": "worker-1", "timeoutSeconds": 30.5},
	} {
		task, err := New().Compile(linuxFacts(), "drain", opts)
		if err == nil {
			t.Errorf("Compile(%v) = %+v, want an error", opts, task)
			continue
		}
		if task.Name != "" || len(task.Steps) != 0 || len(task.SecretsMasked) != 0 {
			t.Errorf("Compile(%v) = %+v, want the zero TaskSpec", opts, task)
		}
	}
}

func TestCompileScale(t *testing.T) {
	cases := []struct {
		name     string
		opts     map[string]any
		taskName string
		stepName string
		argv     []string
	}{
		{
			name:     "default kind",
			opts:     map[string]any{"namespace": "default", "name": "web", "replicas": 3},
			taskName: "Scale Kubernetes deployment default/web",
			stepName: "kubectl scale deployment web",
			argv:     []string{"kubectl", "scale", "deployment", "web", "--replicas=3", "--namespace=default"},
		},
		{
			name:     "statefulset to zero",
			opts:     map[string]any{"kind": "statefulset", "namespace": "kube-system", "name": "db", "replicas": 0},
			taskName: "Scale Kubernetes statefulset kube-system/db",
			stepName: "kubectl scale statefulset db",
			argv:     []string{"kubectl", "scale", "statefulset", "db", "--replicas=0", "--namespace=kube-system"},
		},
		{
			name:     "integral float at the maximum",
			opts:     map[string]any{"namespace": "default", "name": "web", "replicas": 1000.0},
			taskName: "Scale Kubernetes deployment default/web",
			stepName: "kubectl scale deployment web",
			argv:     []string{"kubectl", "scale", "deployment", "web", "--replicas=1000", "--namespace=default"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task, err := New().Compile(linuxFacts(), "scale", tc.opts)
			if err != nil {
				t.Fatalf("Compile: %v", err)
			}
			if task.Name != tc.taskName {
				t.Errorf("task name = %q, want %q", task.Name, tc.taskName)
			}
			if len(task.Steps) != 1 {
				t.Fatalf("steps = %+v, want exactly one", task.Steps)
			}
			step := task.Steps[0]
			if step.Name != tc.stepName {
				t.Errorf("step name = %q, want %q", step.Name, tc.stepName)
			}
			if step.Module != "ansible.builtin.command" {
				t.Errorf("module = %q, want ansible.builtin.command", step.Module)
			}
			if step.Become != nil {
				t.Errorf("become = %v, want unset", *step.Become)
			}
			if len(step.Params) != 1 {
				t.Errorf("params = %v, want only argv", step.Params)
			}
			argv, ok := step.Params["argv"].([]string)
			if !ok {
				t.Fatalf("argv = %T, want []string", step.Params["argv"])
			}
			if !slices.Equal(argv, tc.argv) {
				t.Errorf("argv = %v, want %v", argv, tc.argv)
			}
		})
	}
}

func TestCompileScaleDeterministic(t *testing.T) {
	opts := map[string]any{"kind": "statefulset", "namespace": "kube-system", "name": "db", "replicas": 0}
	first, err := New().Compile(linuxFacts(), "scale", opts)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	second, err := New().Compile(linuxFacts(), "scale", opts)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	firstArgv := first.Steps[0].Params["argv"].([]string)
	secondArgv := second.Steps[0].Params["argv"].([]string)
	if !slices.Equal(firstArgv, secondArgv) {
		t.Errorf("argv changed between compilations: %v != %v", firstArgv, secondArgv)
	}
}

func TestCompileScaleInvalidOptionsReturnsZeroTaskSpec(t *testing.T) {
	for _, opts := range []map[string]any{
		{"namespace": "a.b", "name": "web", "replicas": 1},
		{"namespace": "default", "name": "Web", "replicas": 1},
		{"namespace": "default", "name": "web", "replicas": 1, "kind": "daemonset"},
		{"namespace": "default", "name": "web", "replicas": 1, "kind": 1},
		{"namespace": "default", "name": "web", "replicas": "3"},
		{"namespace": "default", "name": "web", "replicas": 1001},
		{"namespace": "default", "name": "web", "replicas": 2.5},
		{},
	} {
		task, err := New().Compile(linuxFacts(), "scale", opts)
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
	cases := []struct {
		action string
		opts   map[string]any
		want   []string
	}{
		{"uncordon", map[string]any{"node": "worker-1", "extra": "x"}, []string{"kubectl", "uncordon", "worker-1"}},
		{"drain", map[string]any{"node": "worker-1", "extra": "x"}, nil},
		{"scale", map[string]any{"namespace": "default", "name": "web", "replicas": 1, "extra": "x"}, []string{"kubectl", "scale", "deployment", "web", "--replicas=1", "--namespace=default"}},
	}
	for _, tc := range cases {
		task, err := New().Compile(linuxFacts(), tc.action, tc.opts)
		if err != nil {
			t.Fatalf("%s Compile: %v", tc.action, err)
		}
		argv := task.Steps[0].Params["argv"].([]string)
		if slices.Contains(argv, "x") || slices.Contains(argv, "extra") {
			t.Errorf("%s argv = %v, want no extra option", tc.action, argv)
		}
		if tc.want != nil && !slices.Equal(argv, tc.want) {
			t.Errorf("%s argv = %v, want %v", tc.action, argv, tc.want)
		}
	}
}

func TestCompiledStepsNeverUseShell(t *testing.T) {
	cases := []struct {
		action string
		opts   map[string]any
	}{
		{"cordon", map[string]any{"node": "worker-1"}},
		{"uncordon", map[string]any{"node": "worker-1"}},
		{"drain", map[string]any{"node": "worker-1"}},
		{"scale", map[string]any{"namespace": "default", "name": "web", "replicas": 1}},
	}
	for _, tc := range cases {
		task, err := New().Compile(linuxFacts(), tc.action, tc.opts)
		if err != nil {
			t.Fatalf("%s: %v", tc.action, err)
		}
		for _, step := range task.Steps {
			if step.Module == "ansible.builtin.shell" {
				t.Errorf("%s compiled a shell step: %+v", tc.action, step)
			}
		}
	}
}

func TestValidDNS1123Subdomain(t *testing.T) {
	valid := []string{"a", "0", "a.b", "a-b.c-d", "k3s-node.local", longName(253)}
	for _, name := range valid {
		if !validDNS1123Subdomain(name) {
			t.Errorf("validDNS1123Subdomain(%q) = false, want true", name)
		}
	}
	invalid := []string{"", ".", "a..b", ".a", "a.", "-a", "a-", "A", "a_b", "a b", "a\nb", longName(254)}
	for _, name := range invalid {
		if validDNS1123Subdomain(name) {
			t.Errorf("validDNS1123Subdomain(%q) = true, want false", name)
		}
	}
}

func TestValidNamespaceName(t *testing.T) {
	valid := []string{"a", "0", "default", "kube-system", "a-b-c", longName(63)}
	for _, name := range valid {
		if !validNamespaceName(name) {
			t.Errorf("validNamespaceName(%q) = false, want true", name)
		}
	}
	invalid := []string{"", "-a", "a-", "A", "a.b", "a_b", "a b", "a\nb", longName(64)}
	for _, name := range invalid {
		if validNamespaceName(name) {
			t.Errorf("validNamespaceName(%q) = true, want false", name)
		}
	}
}

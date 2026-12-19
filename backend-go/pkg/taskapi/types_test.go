package taskapi_test

import (
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/taskapi"
)

func TestTaskParamsOptionAccessorsEdgeCases(t *testing.T) {
	var empty taskapi.TaskParams

	if _, ok := empty.StringOption("missing"); ok {
		t.Error("StringOption on nil options should report false")
	}
	if _, ok := empty.IntOption("missing"); ok {
		t.Error("IntOption on nil options should report false")
	}
	if _, ok := empty.BoolOption("missing"); ok {
		t.Error("BoolOption on nil options should report false")
	}

	params := taskapi.TaskParams{Options: map[string]any{
		"nil":     nil,
		"blank":   "   ",
		"padded":  "  hello  ",
		"number":  42,
		"int":     7,
		"int64":   int64(8),
		"float":   9.9,
		"numstr":  " 10 ",
		"badint":  "not-a-number",
		"badtype": true,
		"bool":    true,
		"boolstr": " true ",
		"badbool": "maybe",
	}}

	if _, ok := params.StringOption("nil"); ok {
		t.Error("StringOption should reject a nil value")
	}
	if _, ok := params.StringOption("blank"); ok {
		t.Error("StringOption should reject a blank value")
	}
	if got, ok := params.StringOption("padded"); !ok || got != "hello" {
		t.Errorf("StringOption(padded) = %q, %v; want \"hello\", true", got, ok)
	}
	if got, ok := params.StringOption("number"); !ok || got != "42" {
		t.Errorf("StringOption(number) = %q, %v; want \"42\", true", got, ok)
	}

	if got, ok := params.IntOption("int"); !ok || got != 7 {
		t.Errorf("IntOption(int) = %d, %v; want 7, true", got, ok)
	}
	if got, ok := params.IntOption("int64"); !ok || got != 8 {
		t.Errorf("IntOption(int64) = %d, %v; want 8, true", got, ok)
	}
	if got, ok := params.IntOption("float"); !ok || got != 9 {
		t.Errorf("IntOption(float) = %d, %v; want 9, true", got, ok)
	}
	if got, ok := params.IntOption("numstr"); !ok || got != 10 {
		t.Errorf("IntOption(numstr) = %d, %v; want 10, true", got, ok)
	}
	if _, ok := params.IntOption("badint"); ok {
		t.Error("IntOption should reject a non-numeric string")
	}
	if _, ok := params.IntOption("badtype"); ok {
		t.Error("IntOption should reject an unsupported type")
	}
	if _, ok := params.IntOption("nil"); ok {
		t.Error("IntOption should reject a nil value")
	}

	if got, ok := params.BoolOption("bool"); !ok || !got {
		t.Errorf("BoolOption(bool) = %v, %v; want true, true", got, ok)
	}
	if got, ok := params.BoolOption("boolstr"); !ok || !got {
		t.Errorf("BoolOption(boolstr) = %v, %v; want true, true", got, ok)
	}
	if _, ok := params.BoolOption("badbool"); ok {
		t.Error("BoolOption should reject a non-boolean string")
	}
	if _, ok := params.BoolOption("nil"); ok {
		t.Error("BoolOption should reject a nil value")
	}
	if _, ok := params.BoolOption("int"); ok {
		t.Error("BoolOption should reject an unsupported type")
	}
}

func TestTaskParamsCloneCopiesEveryReference(t *testing.T) {
	become := true
	orig := taskapi.TaskParams{
		Options:       map[string]any{"pool": "tank"},
		SecretsMasked: map[string]string{"token": "mask"},
		Become:        &become,
	}

	clone := orig.Clone()
	clone.Options["pool"] = "mutated"
	clone.SecretsMasked["token"] = "mutated"
	*clone.Become = false

	if got := orig.Options["pool"]; got != "tank" {
		t.Errorf("Clone shared the Options map: original is now %v", got)
	}
	if got := orig.SecretsMasked["token"]; got != "mask" {
		t.Errorf("Clone shared the SecretsMasked map: original is now %v", got)
	}
	if !*orig.Become {
		t.Error("Clone shared the Become pointer: original was mutated")
	}

	emptyClone := (taskapi.TaskParams{}).Clone()
	if emptyClone.Options != nil || emptyClone.SecretsMasked != nil || emptyClone.Become != nil {
		t.Errorf("Clone of empty params should keep nil references, got %+v", emptyClone)
	}
}

func TestApplyDefaultsEdgeCases(t *testing.T) {
	var nilParams *taskapi.TaskParams
	nilParams.ApplyDefaults(taskapi.TaskTypeSpec{Parameters: []plugin.OptionSchema{{Name: "x"}}})

	noParams := taskapi.TaskParams{}
	noParams.ApplyDefaults(taskapi.TaskTypeSpec{})
	if noParams.Options != nil {
		t.Error("ApplyDefaults should not allocate Options for a spec without parameters")
	}

	spec := taskapi.TaskTypeSpec{Parameters: []plugin.OptionSchema{
		{Name: "operation", Default: "scrub"},
		{Name: "token", Secret: true},
		{Name: "password", Secret: true, Default: "default-secret"},
	}}

	var fresh taskapi.TaskParams
	fresh.ApplyDefaults(spec)
	if fresh.Options == nil {
		t.Error("ApplyDefaults should allocate Options when the spec declares parameters")
	}
	if got, _ := fresh.StringOption("operation"); got != "scrub" {
		t.Errorf("expected allocated default operation, got %q", got)
	}

	params := taskapi.TaskParams{Options: map[string]any{
		"operation": "",
		"token":     "",
	}}
	params.SecretsMasked = map[string]string{"password": "pre-masked"}
	params.ApplyDefaults(spec)

	if got, _ := params.StringOption("operation"); got != "scrub" {
		t.Errorf("expected empty option to receive the default, got %q", got)
	}
	if _, masked := params.SecretsMasked["token"]; masked {
		t.Error("empty secret values must not be masked")
	}
	if got := params.SecretsMasked["password"]; got != "pre-masked" {
		t.Errorf("existing secret mask should be preserved, got %q", got)
	}

	explicit := taskapi.TaskParams{Options: map[string]any{"operation": "trim", "password": "real"}}
	explicit.ApplyDefaults(spec)
	if got, _ := explicit.StringOption("operation"); got != "trim" {
		t.Errorf("explicit value should not be overwritten, got %q", got)
	}
	if got := explicit.SecretsMasked["password"]; got == "" || got == "real" {
		t.Errorf("expected explicit secret to be masked, got %q", got)
	}
}

func TestTaskParamsRequestRoundTrip(t *testing.T) {
	become := false
	req := newapi.TaskRequest{
		ID:       "task-42",
		Type:     taskapi.TaskTypeCustom,
		NodeID:   "node-42",
		PluginID: "system/demo",
		Action:   "restart",
		Params:   map[string]any{"service": "sshd"},
		DryRun:   true,
	}

	params := taskapi.FromRequest(req)
	if params.ID != req.ID || params.Type != req.Type || params.NodeID != req.NodeID ||
		params.PluginID != req.PluginID || params.Action != req.Action || params.DryRun != req.DryRun {
		t.Errorf("FromRequest lost fields: got %+v from %+v", params, req)
	}
	if got := params.Options["service"]; got != "sshd" {
		t.Errorf("FromRequest lost options: %v", params.Options)
	}

	params.Become = &become
	roundTripped := params.ToRequest()
	if roundTripped.ID != req.ID || roundTripped.Type != req.Type || roundTripped.NodeID != req.NodeID ||
		roundTripped.PluginID != req.PluginID || roundTripped.Action != req.Action || roundTripped.DryRun != req.DryRun {
		t.Errorf("ToRequest lost fields: got %+v from %+v", roundTripped, params)
	}
	if got := roundTripped.Params["service"]; got != "sshd" {
		t.Errorf("ToRequest lost params: %v", roundTripped.Params)
	}
}

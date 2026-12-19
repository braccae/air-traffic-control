package journald_test

import (
	"context"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

func TestJournaldValidateAction_Aliases(t *testing.T) {
	facts := plugin.HostFacts{OSFamily: "linux"}
	mgmt := journaldPlugin(t).(newapi.ManagementPlugin)

	for _, action := range []string{
		"rotate", "ROTATE", "journal-rotate", " Journal-Rotate ",
		"flush", "journal-flush",
		"vacuum_size", "vacuum-size", "VACUUM-SIZE",
		"vacuum_time", "vacuum-time",
	} {
		if err := mgmt.ValidateAction(facts, action, nil); err != nil {
			t.Errorf("ValidateAction(%q) = %v, want nil", action, err)
		}
	}
}

func TestJournaldValidateAction_OptionFormats(t *testing.T) {
	facts := plugin.HostFacts{OSFamily: "linux"}
	mgmt := journaldPlugin(t).(newapi.ManagementPlugin)

	valid := []map[string]any{
		{"size": "1K"},
		{"size": "1024M"},
		{"size": " 2G "},
		{"time": "7d"},
		{"time": "2weeks"},
		{"time": "1month"},
		{"time": " 30d "},
		{"size": ""},
		{"time": ""},
	}
	for _, opts := range valid {
		action := "vacuum_size"
		if _, ok := opts["time"]; ok {
			action = "vacuum_time"
		}
		if err := mgmt.ValidateAction(facts, action, opts); err != nil {
			t.Errorf("ValidateAction(%s, %v) = %v, want nil", action, opts, err)
		}
	}

	invalid := []struct {
		action string
		opts   map[string]any
	}{
		{"vacuum_size", map[string]any{"size": "0M"}},
		{"vacuum_size", map[string]any{"size": "M"}},
		{"vacuum_size", map[string]any{"size": "10MB"}},
		{"vacuum_time", map[string]any{"time": "0d"}},
		{"vacuum_time", map[string]any{"time": "d"}},
		{"vacuum_time", map[string]any{"time": "10 fortnights"}},
	}
	for _, tc := range invalid {
		if err := mgmt.ValidateAction(facts, tc.action, tc.opts); err == nil {
			t.Errorf("ValidateAction(%s, %v) = nil, want error", tc.action, tc.opts)
		}
	}
}

func TestJournaldCompileTask_ActionSelection(t *testing.T) {
	facts := plugin.HostFacts{NodeID: "node1", OSFamily: "linux"}
	tcp := journaldPlugin(t).(newapi.TaskCompileProvider)

	// An explicit Action wins over a conflicting Params action.
	task, err := tcp.CompileTask(context.Background(), facts, newapi.TaskRequest{
		Type:     newapi.TaskTypePluginAction,
		PluginID: "logs/journald",
		NodeID:   "node1",
		Action:   "flush",
		Params:   map[string]any{"action": "rotate"},
	})
	if err != nil {
		t.Fatalf("CompileTask: %v", err)
	}
	if got := task.Steps[0].Params["cmd"]; got != "journalctl --flush" {
		t.Errorf("cmd = %v, want journalctl --flush", got)
	}

	// A blank Action falls back to the Params action, trimmed.
	task, err = tcp.CompileTask(context.Background(), facts, newapi.TaskRequest{
		Type:     newapi.TaskTypePluginAction,
		PluginID: "logs/journald",
		NodeID:   "node1",
		Action:   "   ",
		Params:   map[string]any{"action": "  rotate  "},
	})
	if err != nil {
		t.Fatalf("CompileTask: %v", err)
	}
	if got := task.Steps[0].Params["cmd"]; got != "journalctl --rotate" {
		t.Errorf("cmd = %v, want journalctl --rotate", got)
	}

	// A non-string Params action cannot be used and must not be ignored silently.
	if _, err := tcp.CompileTask(context.Background(), facts, newapi.TaskRequest{
		Type:     newapi.TaskTypePluginAction,
		PluginID: "logs/journald",
		NodeID:   "node1",
		Params:   map[string]any{"action": 42},
	}); err == nil {
		t.Error("expected a non-string params action to fail CompileTask")
	}
}

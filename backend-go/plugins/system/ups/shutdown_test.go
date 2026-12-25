package ups

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

func linuxFacts() plugin.HostFacts {
	return plugin.HostFacts{NodeID: "node-ups-1", OSFamily: "linux"}
}

func validConfigureOpts() map[string]any {
	return map[string]any{
		"upsName":          "apc_rack-01.main",
		"minChargePct":     20,
		"minRuntimeSec":    300,
		"shutdownDelaySec": 30,
		"mode":             "poweroff",
	}
}

func TestPluginImplementsActorAndManagementPlugin(t *testing.T) {
	p := New()
	var _ plugin.Actor = p
	var _ newapi.ManagementPlugin = p
}

func TestManagementActionsMetadata(t *testing.T) {
	p := New()
	actions := p.ManagementActions()
	if len(actions) != 2 {
		t.Fatalf("ManagementActions() = %d entries, want 2", len(actions))
	}

	cfg := actions[0]
	if cfg.Name != "configure_shutdown" || cfg.Category != newapi.ActionCategoryConfiguration {
		t.Fatalf("configure_shutdown spec = %+v", cfg)
	}
	if !cfg.Idempotent || cfg.Dangerous {
		t.Errorf("configure_shutdown flags = idempotent:%v dangerous:%v, want true/false", cfg.Idempotent, cfg.Dangerous)
	}
	if !slices.Contains(cfg.InvalidatesKinds, plugin.KindSystem) {
		t.Errorf("configure_shutdown invalidates = %v, want KindSystem", cfg.InvalidatesKinds)
	}
	if len(cfg.Options) != 5 {
		t.Fatalf("configure_shutdown options = %+v, want 5", cfg.Options)
	}
	wantCfgOptNames := []string{"upsName", "minChargePct", "minRuntimeSec", "shutdownDelaySec", "mode"}
	for i, name := range wantCfgOptNames {
		if cfg.Options[i].Name != name || !cfg.Options[i].Required {
			t.Errorf("configure_shutdown option[%d] = %+v, want required %q", i, cfg.Options[i], name)
		}
	}
	if !slices.Equal(cfg.Options[4].Enum, []string{"poweroff", "halt"}) {
		t.Errorf("mode enum = %v, want [poweroff halt]", cfg.Options[4].Enum)
	}

	gs := actions[1]
	if gs.Name != "graceful_shutdown" || gs.Category != newapi.ActionCategoryLifecycle {
		t.Fatalf("graceful_shutdown spec = %+v", gs)
	}
	if gs.Idempotent || !gs.Dangerous || gs.ConfirmPrompt == "" {
		t.Errorf("graceful_shutdown flags = idempotent:%v dangerous:%v prompt:%q", gs.Idempotent, gs.Dangerous, gs.ConfirmPrompt)
	}
	if !slices.Contains(gs.InvalidatesKinds, plugin.KindSystem) {
		t.Errorf("graceful_shutdown invalidates = %v, want KindSystem", gs.InvalidatesKinds)
	}
	if len(gs.Options) != 2 {
		t.Fatalf("graceful_shutdown options = %+v, want 2", gs.Options)
	}
	if gs.Options[0].Name != "delay" || !gs.Options[0].Required || !slices.Equal(gs.Options[0].Enum, []string{"now", "1m", "5m"}) {
		t.Errorf("delay option = %+v", gs.Options[0])
	}
	if gs.Options[1].Name != "upsName" || gs.Options[1].Required {
		t.Errorf("upsName option = %+v, want optional upsName", gs.Options[1])
	}

	legacy := p.Actions()
	if len(legacy) != len(actions) {
		t.Fatalf("Actions() len = %d, ManagementActions() len = %d", len(legacy), len(actions))
	}
	for i := range actions {
		if legacy[i].Name != actions[i].Name || legacy[i].Label != actions[i].Label {
			t.Errorf("Actions()[%d] = %+v, want projection of %+v", i, legacy[i], actions[i])
		}
	}
}

func TestConfigureShutdownHappyPaths(t *testing.T) {
	p := New()
	facts := linuxFacts()

	cases := []struct {
		name        string
		opts        map[string]any
		wantContent string
	}{
		{
			name: "poweroff with int options",
			opts: map[string]any{
				"upsName":          "ups",
				"minChargePct":     5,
				"minRuntimeSec":    60,
				"shutdownDelaySec": 0,
				"mode":             "poweroff",
			},
			wantContent: "MIN_CHARGE_PCT=5\nMIN_RUNTIME_SEC=60\nSHUTDOWN_DELAY_SEC=0\nSHUTDOWN_MODE=poweroff\nUPS_NAME=ups\n",
		},
		{
			name: "halt with int64 upper bounds",
			opts: map[string]any{
				"upsName":          strings.Repeat("a", 64),
				"minChargePct":     int64(95),
				"minRuntimeSec":    int64(7200),
				"shutdownDelaySec": int64(300),
				"mode":             "halt",
			},
			wantContent: "MIN_CHARGE_PCT=95\nMIN_RUNTIME_SEC=7200\nSHUTDOWN_DELAY_SEC=300\nSHUTDOWN_MODE=halt\nUPS_NAME=" + strings.Repeat("a", 64) + "\n",
		},
		{
			name: "integral float64 from JSON",
			opts: map[string]any{
				"upsName":          "rack_1.ups-a",
				"minChargePct":     float64(25),
				"minRuntimeSec":    float64(600),
				"shutdownDelaySec": float64(45),
				"mode":             "poweroff",
			},
			wantContent: "MIN_CHARGE_PCT=25\nMIN_RUNTIME_SEC=600\nSHUTDOWN_DELAY_SEC=45\nSHUTDOWN_MODE=poweroff\nUPS_NAME=rack_1.ups-a\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := p.ValidateAction(facts, "configure_shutdown", tc.opts); err != nil {
				t.Fatalf("ValidateAction error = %v", err)
			}
			task, err := p.Compile(facts, "configure_shutdown", tc.opts)
			if err != nil {
				t.Fatalf("Compile error = %v", err)
			}
			if len(task.Steps) != 2 {
				t.Fatalf("steps = %d, want 2", len(task.Steps))
			}

			copyStep := task.Steps[0]
			if copyStep.Module != "ansible.builtin.copy" {
				t.Errorf("step[0].Module = %q, want ansible.builtin.copy", copyStep.Module)
			}
			if copyStep.Params["dest"] != "/etc/nut/atc-shutdown.conf" {
				t.Errorf("dest = %v", copyStep.Params["dest"])
			}
			if copyStep.Params["mode"] != "0640" || copyStep.Params["owner"] != "root" || copyStep.Params["group"] != "nut" {
				t.Errorf("permissions = mode:%v owner:%v group:%v", copyStep.Params["mode"], copyStep.Params["owner"], copyStep.Params["group"])
			}
			if copyStep.Params["content"] != tc.wantContent {
				t.Errorf("content =\n%q\nwant:\n%q", copyStep.Params["content"], tc.wantContent)
			}

			svcStep := task.Steps[1]
			if svcStep.Module != "ansible.builtin.systemd" {
				t.Errorf("step[1].Module = %q, want ansible.builtin.systemd", svcStep.Module)
			}
			if svcStep.Params["name"] != "nut-monitor" || svcStep.Params["state"] != "reloaded" {
				t.Errorf("step[1].Params = %+v", svcStep.Params)
			}
			if svcStep.IgnoreErrors {
				t.Error("step[1].IgnoreErrors = true, want false")
			}

			// Deterministic across repeated compilations.
			again, err := p.Compile(facts, "configure_shutdown", tc.opts)
			if err != nil {
				t.Fatalf("second Compile error = %v", err)
			}
			if again.Steps[0].Params["content"] != copyStep.Params["content"] {
				t.Error("compiled config content is not deterministic")
			}
		})
	}
}

func TestConfigureShutdownFromJSONDecode(t *testing.T) {
	raw := `{"upsName":"ups-main","minChargePct":30,"minRuntimeSec":900,"shutdownDelaySec":15,"mode":"halt"}`
	var opts map[string]any
	if err := json.Unmarshal([]byte(raw), &opts); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	p := New()
	if err := p.ValidateAction(linuxFacts(), "configure_shutdown", opts); err != nil {
		t.Fatalf("ValidateAction on JSON-decoded opts: %v", err)
	}
	task, err := p.Compile(linuxFacts(), "configure_shutdown", opts)
	if err != nil {
		t.Fatalf("Compile on JSON-decoded opts: %v", err)
	}
	want := "MIN_CHARGE_PCT=30\nMIN_RUNTIME_SEC=900\nSHUTDOWN_DELAY_SEC=15\nSHUTDOWN_MODE=halt\nUPS_NAME=ups-main\n"
	if task.Steps[0].Params["content"] != want {
		t.Errorf("content = %q, want %q", task.Steps[0].Params["content"], want)
	}
}

func TestGracefulShutdownHappyPaths(t *testing.T) {
	p := New()
	facts := linuxFacts()

	cases := []struct {
		name     string
		opts     map[string]any
		wantArgv []string
		wantName string
	}{
		{
			name:     "now without upsName",
			opts:     map[string]any{"delay": "now"},
			wantArgv: []string{"systemctl", "poweroff"},
			wantName: "UPS graceful shutdown (now)",
		},
		{
			name:     "1m without upsName",
			opts:     map[string]any{"delay": "1m"},
			wantArgv: []string{"shutdown", "-h", "+1", "ATC UPS graceful shutdown"},
			wantName: "UPS graceful shutdown (1m)",
		},
		{
			name:     "5m with upsName",
			opts:     map[string]any{"delay": "5m", "upsName": "apc_01.main-a"},
			wantArgv: []string{"shutdown", "-h", "+5", "ATC UPS graceful shutdown"},
			wantName: "UPS graceful shutdown (apc_01.main-a, 5m)",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := p.ValidateAction(facts, "graceful_shutdown", tc.opts); err != nil {
				t.Fatalf("ValidateAction error = %v", err)
			}
			task, err := p.Compile(facts, "graceful_shutdown", tc.opts)
			if err != nil {
				t.Fatalf("Compile error = %v", err)
			}
			if task.Name != tc.wantName {
				t.Errorf("task.Name = %q, want %q", task.Name, tc.wantName)
			}
			if len(task.Steps) != 1 {
				t.Fatalf("steps = %d, want 1", len(task.Steps))
			}
			step := task.Steps[0]
			if step.Module != "ansible.builtin.command" {
				t.Errorf("module = %q, want ansible.builtin.command", step.Module)
			}
			if len(step.Params) != 1 {
				t.Errorf("params = %+v, want only argv", step.Params)
			}
			argv, ok := step.Params["argv"].([]string)
			if !ok {
				t.Fatalf("argv type = %T, want []string", step.Params["argv"])
			}
			if !slices.Equal(argv, tc.wantArgv) {
				t.Errorf("argv = %v, want %v", argv, tc.wantArgv)
			}
			// Mutating the returned argv must not affect subsequent compiles.
			argv[0] = "tampered"
			second, err := p.Compile(facts, "graceful_shutdown", tc.opts)
			if err != nil {
				t.Fatalf("second Compile error = %v", err)
			}
			if !slices.Equal(second.Steps[0].Params["argv"].([]string), tc.wantArgv) {
				t.Errorf("package argv mutated across compiles: %v", second.Steps[0].Params["argv"])
			}
		})
	}
}

func TestRejectionsAndNonEchoingErrors(t *testing.T) {
	p := New()
	facts := linuxFacts()

	withOverride := func(key string, val any) map[string]any {
		m := validConfigureOpts()
		m[key] = val
		return m
	}
	withoutKey := func(key string) map[string]any {
		m := validConfigureOpts()
		delete(m, key)
		return m
	}

	const (
		sentinelStr = "SECRET_PAYLOAD_9x7z;rm -rf /"
		sentinelKey = "EVIL_KEY_9x7z"
	)

	cases := []struct {
		name      string
		action    string
		opts      map[string]any
		forbidden string
	}{
		{"unknown action", "reboot_now_" + sentinelStr, validConfigureOpts(), sentinelStr},
		{"configure nil opts", "configure_shutdown", nil, ""},
		{"configure unknown option", "configure_shutdown", withOverride(sentinelKey, "x"), sentinelKey},
		{"configure missing upsName", "configure_shutdown", withoutKey("upsName"), ""},
		{"configure nil upsName", "configure_shutdown", withOverride("upsName", nil), ""},
		{"configure int upsName", "configure_shutdown", withOverride("upsName", 42), ""},
		{"configure empty upsName", "configure_shutdown", withOverride("upsName", ""), ""},
		{"configure too long upsName", "configure_shutdown", withOverride("upsName", strings.Repeat("Z", 65)), strings.Repeat("Z", 65)},
		{"configure shell injection upsName", "configure_shutdown", withOverride("upsName", sentinelStr), sentinelStr},
		{"configure missing minChargePct", "configure_shutdown", withoutKey("minChargePct"), ""},
		{"configure nil minChargePct", "configure_shutdown", withOverride("minChargePct", nil), ""},
		{"configure minChargePct below range int", "configure_shutdown", withOverride("minChargePct", 4), ""},
		{"configure minChargePct above range int", "configure_shutdown", withOverride("minChargePct", 96), ""},
		{"configure minChargePct below range int64", "configure_shutdown", withOverride("minChargePct", int64(4)), ""},
		{"configure minChargePct above range int64", "configure_shutdown", withOverride("minChargePct", int64(96)), ""},
		{"configure minChargePct below range float64", "configure_shutdown", withOverride("minChargePct", float64(4)), ""},
		{"configure minChargePct above range float64", "configure_shutdown", withOverride("minChargePct", float64(1e30)), ""},
		{"configure minChargePct fractional float", "configure_shutdown", withOverride("minChargePct", 20.5), "20.5"},
		{"configure minChargePct NaN", "configure_shutdown", withOverride("minChargePct", math.NaN()), ""},
		{"configure minChargePct +Inf", "configure_shutdown", withOverride("minChargePct", math.Inf(1)), ""},
		{"configure minChargePct -Inf", "configure_shutdown", withOverride("minChargePct", math.Inf(-1)), ""},
		{"configure minChargePct bool", "configure_shutdown", withOverride("minChargePct", true), ""},
		{"configure minChargePct string-as-int", "configure_shutdown", withOverride("minChargePct", "20"), "20"},
		{"configure minRuntimeSec below range", "configure_shutdown", withOverride("minRuntimeSec", 59), ""},
		{"configure minRuntimeSec above range", "configure_shutdown", withOverride("minRuntimeSec", 7201), ""},
		{"configure shutdownDelaySec below range", "configure_shutdown", withOverride("shutdownDelaySec", -1), ""},
		{"configure shutdownDelaySec above range", "configure_shutdown", withOverride("shutdownDelaySec", 301), ""},
		{"configure missing mode", "configure_shutdown", withoutKey("mode"), ""},
		{"configure nil mode", "configure_shutdown", withOverride("mode", nil), ""},
		{"configure non-string mode", "configure_shutdown", withOverride("mode", 1), ""},
		{"configure invalid mode", "configure_shutdown", withOverride("mode", sentinelStr), sentinelStr},
		{"graceful nil opts", "graceful_shutdown", nil, ""},
		{"graceful unknown option", "graceful_shutdown", map[string]any{"delay": "now", sentinelKey: "v"}, sentinelKey},
		{"graceful missing delay", "graceful_shutdown", map[string]any{}, ""},
		{"graceful nil delay", "graceful_shutdown", map[string]any{"delay": nil}, ""},
		{"graceful non-string delay", "graceful_shutdown", map[string]any{"delay": 1}, ""},
		{"graceful invalid delay", "graceful_shutdown", map[string]any{"delay": sentinelStr}, sentinelStr},
		{"graceful empty upsName", "graceful_shutdown", map[string]any{"delay": "now", "upsName": ""}, ""},
		{"graceful nil upsName", "graceful_shutdown", map[string]any{"delay": "now", "upsName": nil}, ""},
		{"graceful non-string upsName", "graceful_shutdown", map[string]any{"delay": "now", "upsName": true}, ""},
		{"graceful invalid upsName", "graceful_shutdown", map[string]any{"delay": "now", "upsName": sentinelStr}, sentinelStr},
		{"graceful too long upsName", "graceful_shutdown", map[string]any{"delay": "now", "upsName": strings.Repeat("Q", 65)}, strings.Repeat("Q", 65)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vErr := p.ValidateAction(facts, tc.action, tc.opts)
			if vErr == nil {
				t.Fatalf("ValidateAction(%q, %v) = nil, want error", tc.action, tc.opts)
			}
			task, cErr := p.Compile(facts, tc.action, tc.opts)
			if cErr == nil {
				t.Fatalf("Compile(%q, %v) = %+v, want error", tc.action, tc.opts, task)
			}
			if task.Name != "" || len(task.Steps) != 0 || len(task.SecretsMasked) != 0 {
				t.Errorf("Compile returned non-zero TaskSpec on error: %+v", task)
			}
			if tc.forbidden != "" {
				if strings.Contains(vErr.Error(), tc.forbidden) {
					t.Errorf("ValidateAction error echoed untrusted input %q: %v", tc.forbidden, vErr)
				}
				if strings.Contains(cErr.Error(), tc.forbidden) {
					t.Errorf("Compile error echoed untrusted input %q: %v", tc.forbidden, cErr)
				}
			}
		})
	}
}

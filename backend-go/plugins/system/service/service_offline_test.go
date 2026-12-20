package service_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/plugins/system/service"
)

// runnerRule scripts one command substring. Rules are evaluated in order, so a
// specific command can be scripted before a broader fallback pattern.
type runnerRule struct {
	match string
	out   string
	err   error
}

// scriptedRunner answers commands from an ordered rule list and records every
// command it was asked to run.
type scriptedRunner struct {
	rules []runnerRule
	calls []string
}

func (r *scriptedRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	r.calls = append(r.calls, cmd)
	for _, rule := range r.rules {
		if strings.Contains(cmd, rule.match) {
			return rule.out, rule.err
		}
	}
	return "", fmt.Errorf("unexpected command: %s", cmd)
}

// funcRunner adapts a function to plugin.Runner for context-aware fakes.
type funcRunner func(ctx context.Context, cmd string) (string, error)

func (f funcRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	return f(ctx, cmd)
}

func TestServicePlugin_RequirementsAndSettingsPage(t *testing.T) {
	p := service.New()

	req := p.Requirements()
	found := false
	for _, collection := range req.ControllerCollections {
		if collection == "ansible.builtin" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected ansible.builtin controller collection, got %v", req.ControllerCollections)
	}

	page := p.SettingsPage()
	if page.ID != service.SettingsPageID {
		t.Errorf("expected settings page ID %q, got %q", service.SettingsPageID, page.ID)
	}
	if len(page.Fields) != 5 {
		t.Errorf("expected 5 settings fields, got %d (%+v)", len(page.Fields), page.Fields)
	}
	if resolved := plugin.ResolveCategorizedSettingsPage(p); resolved.Scope != plugin.SettingsScopeDatacenter {
		t.Errorf("expected datacenter settings scope, got %q", resolved.Scope)
	}
}

func TestServicePlugin_ReadFallbackBranches(t *testing.T) {
	ctx := context.Background()
	p := service.New()
	facts := plugin.HostFacts{OSFamily: "linux"}

	t.Run("nil runner is rejected", func(t *testing.T) {
		if _, err := p.Read(ctx, nil, facts); err == nil {
			t.Fatal("expected an error for a nil runner")
		}
	})

	t.Run("json listing fails and text table is parsed", func(t *testing.T) {
		runner := &scriptedRunner{rules: []runnerRule{
			{match: "--output=json", err: errors.New("invalid option --output")},
			{match: "--no-legend", out: "  accounts-daemon.service loaded active running Accounts Service\n" +
				"● apparmor.service        not-found inactive dead apparmor.service\n"},
		}}

		res, err := p.Read(ctx, runner, facts)
		if err != nil {
			t.Fatalf("Read error: %v", err)
		}
		payload := res.(service.ServiceReadPayload)
		if payload.Manager != "systemd" {
			t.Errorf("expected systemd manager, got %q", payload.Manager)
		}
		if len(payload.Services) != 2 {
			t.Fatalf("expected 2 parsed units, got %d (%+v)", len(payload.Services), payload.Services)
		}
		for _, unit := range payload.Services {
			if unit.Scope != "system" {
				t.Errorf("expected system scope on text fallback unit %q, got %q", unit.Unit, unit.Scope)
			}
		}
		if payload.Services[0].Description != "Accounts Service" {
			t.Errorf("expected joined description, got %q", payload.Services[0].Description)
		}
	})

	t.Run("empty json listing falls through to text table", func(t *testing.T) {
		runner := &scriptedRunner{rules: []runnerRule{
			{match: "--user", err: errors.New("Failed to connect to bus")},
			{match: "--output=json", out: "[]"},
			{match: "--no-legend", out: "dbus.service loaded active running D-Bus System Message Bus\n"},
		}}

		res, err := p.Read(ctx, runner, facts)
		if err != nil {
			t.Fatalf("Read error: %v", err)
		}
		payload := res.(service.ServiceReadPayload)
		if payload.Manager != "systemd" || len(payload.Services) != 1 {
			t.Fatalf("expected one systemd unit from text fallback, got %+v", payload)
		}
	})

	t.Run("systemd unavailable falls back to sysv", func(t *testing.T) {
		runner := &scriptedRunner{rules: []runnerRule{
			{match: "--output=json", err: errors.New("systemctl not found")},
			{match: "--no-legend", err: errors.New("systemctl not found")},
			{match: "service --status-all", out: " [ + ]  ssh\n [ - ]  cron\n [ ? ]  cryptdisks\n"},
		}}

		res, err := p.Read(ctx, runner, facts)
		if err != nil {
			t.Fatalf("Read error: %v", err)
		}
		payload := res.(service.ServiceReadPayload)
		if payload.Manager != "sysv" {
			t.Errorf("expected sysv manager, got %q", payload.Manager)
		}
		if len(payload.Services) != 3 {
			t.Fatalf("expected 3 sysv units, got %d (%+v)", len(payload.Services), payload.Services)
		}
		if payload.Services[0].Active != "active" || payload.Services[1].Active != "inactive" {
			t.Errorf("unexpected sysv unit states: %+v", payload.Services)
		}
	})

	t.Run("everything unavailable yields unknown manager", func(t *testing.T) {
		runner := &scriptedRunner{rules: []runnerRule{
			{match: "--output=json", err: errors.New("systemctl not found")},
			{match: "--no-legend", err: errors.New("systemctl not found")},
			{match: "service --status-all", err: errors.New("service not found")},
		}}

		res, err := p.Read(ctx, runner, facts)
		if err != nil {
			t.Fatalf("Read error: %v", err)
		}
		payload := res.(service.ServiceReadPayload)
		if payload.Manager != "unknown" {
			t.Errorf("expected unknown manager, got %q", payload.Manager)
		}
		if payload.Services == nil || len(payload.Services) != 0 {
			t.Errorf("expected an empty non-nil unit list, got %+v", payload.Services)
		}
	})

	t.Run("initSystem override skips systemd", func(t *testing.T) {
		runner := &scriptedRunner{rules: []runnerRule{
			{match: "service --status-all", out: " [ + ]  ssh\n"},
		}}

		res, err := p.Read(ctx, runner, plugin.HostFacts{
			OSFamily:  "linux",
			Overrides: map[string]string{"initSystem": "openrc"},
		})
		if err != nil {
			t.Fatalf("Read error: %v", err)
		}
		if payload := res.(service.ServiceReadPayload); payload.Manager != "sysv" {
			t.Errorf("expected sysv manager, got %q", payload.Manager)
		}
		for _, cmd := range runner.calls {
			if strings.Contains(cmd, "systemctl") {
				t.Errorf("systemd must be skipped when initSystem is overridden, ran %q", cmd)
			}
		}
	})

	t.Run("cancelled context degrades gracefully", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		runner := funcRunner(func(ctx context.Context, _ string) (string, error) {
			return "", ctx.Err()
		})

		res, err := p.Read(ctx, runner, facts)
		if err != nil {
			t.Fatalf("Read must not fail on a cancelled context, got %v", err)
		}
		if payload := res.(service.ServiceReadPayload); payload.Manager != "unknown" {
			t.Errorf("expected unknown manager for cancelled context, got %q", payload.Manager)
		}

		det, probeErr := p.Probe(ctx, runner, facts)
		if probeErr != nil {
			t.Fatalf("Probe must not fail on a cancelled context, got %v", probeErr)
		}
		if det.Detected || det.Status != "UNAVAILABLE" {
			t.Errorf("expected UNAVAILABLE for cancelled context, got %+v", det)
		}
	})
}

func TestServicePlugin_CompileEdgeBranches(t *testing.T) {
	p := service.New()
	facts := plugin.HostFacts{OSFamily: "linux", NodeID: "node1"}

	t.Run("daemon-reload user scope", func(t *testing.T) {
		spec, err := p.Compile(facts, "daemon-reload", map[string]any{"scope": "user"})
		if err != nil {
			t.Fatalf("Compile error: %v", err)
		}
		params := spec.Steps[0].Params
		if params["scope"] != "user" {
			t.Errorf("expected scope=user, got %v", params["scope"])
		}
		if spec.Steps[0].Become != nil {
			t.Errorf("user daemon-reload must not escalate, got become=%v", *spec.Steps[0].Become)
		}
		if !strings.Contains(spec.Name, "user daemon") {
			t.Errorf("expected user daemon name, got %q", spec.Name)
		}
	})

	t.Run("daemon-reload rejects invalid scope", func(t *testing.T) {
		if _, err := p.Compile(facts, "daemon-reload", map[string]any{"scope": "session"}); err == nil {
			t.Fatal("expected an error for an invalid scope")
		}
	})

	t.Run("daemon_reload alias is normalized", func(t *testing.T) {
		spec, err := p.Compile(facts, " Daemon_Reload ", nil)
		if err != nil {
			t.Fatalf("Compile error: %v", err)
		}
		if spec.Steps[0].Params["daemon_reload"] != true {
			t.Errorf("expected daemon_reload=true, got %v", spec.Steps[0].Params["daemon_reload"])
		}
	})

	t.Run("reboot defaults message and timeout", func(t *testing.T) {
		spec, err := p.Compile(facts, "reboot", nil)
		if err != nil {
			t.Fatalf("Compile error: %v", err)
		}
		params := spec.Steps[0].Params
		if params["msg"] != service.DefaultRebootMsg {
			t.Errorf("expected default reboot message %q, got %v", service.DefaultRebootMsg, params["msg"])
		}
		if params["reboot_timeout"] != service.DefaultRebootTimeout {
			t.Errorf("expected default reboot timeout %d, got %v", service.DefaultRebootTimeout, params["reboot_timeout"])
		}
	})

	t.Run("reboot accepts float timeout and ignores non-positive ints", func(t *testing.T) {
		spec, err := p.Compile(facts, "reboot", map[string]any{"timeout": float64(42.9)})
		if err != nil {
			t.Fatalf("Compile error: %v", err)
		}
		if got := spec.Steps[0].Params["reboot_timeout"]; got != 42 {
			t.Errorf("expected float timeout to truncate to 42, got %v", got)
		}

		spec, err = p.Compile(facts, "reboot", map[string]any{"timeout": 0})
		if err != nil {
			t.Fatalf("Compile error: %v", err)
		}
		if got := spec.Steps[0].Params["reboot_timeout"]; got != service.DefaultRebootTimeout {
			t.Errorf("expected non-positive timeout to fall back to default, got %v", got)
		}
	})

	t.Run("write-dropin uses default drop-in name", func(t *testing.T) {
		spec, err := p.Compile(facts, "write-dropin", map[string]any{
			"name":    "sshd",
			"content": "[Service]\nTasksMax=4096\n",
		})
		if err != nil {
			t.Fatalf("Compile error: %v", err)
		}
		want := "/etc/systemd/system/sshd.service.d/" + service.DefaultDropInFile
		if got := spec.Steps[0].Params["dest"]; got != want {
			t.Errorf("expected default drop-in destination %q, got %v", want, got)
		}
	})

	t.Run("write-dropin rejects unsafe drop-in names", func(t *testing.T) {
		for _, dropin := range []string{"sub/dir.conf", "with space.conf", "traversal..conf", "missing-suffix"} {
			if _, err := p.Compile(facts, "write-dropin", map[string]any{
				"name":    "sshd.service",
				"dropin":  dropin,
				"content": "[Service]\nTasksMax=1\n",
			}); err == nil {
				t.Errorf("expected drop-in name %q to be rejected", dropin)
			}
		}
	})

	t.Run("write-dropin rejects invalid unit name", func(t *testing.T) {
		if _, err := p.Compile(facts, "write-dropin", map[string]any{
			"name":    "bad/unit",
			"content": "[Service]\nTasksMax=1\n",
		}); err == nil {
			t.Fatal("expected an error for an invalid unit name")
		}
	})

	t.Run("lifecycle action requires a unit name", func(t *testing.T) {
		if _, err := p.Compile(facts, "start", nil); err == nil {
			t.Fatal("expected an error when no unit name is provided")
		}
	})

	t.Run("service alias is accepted for the unit name", func(t *testing.T) {
		spec, err := p.Compile(facts, "start", map[string]any{"service": "caddy"})
		if err != nil {
			t.Fatalf("Compile error: %v", err)
		}
		if got := spec.Steps[0].Params["name"]; got != "caddy.service" {
			t.Errorf("expected normalized name caddy.service, got %v", got)
		}
	})

	t.Run("alpine osDescription selects the service module", func(t *testing.T) {
		spec, err := p.Compile(plugin.HostFacts{
			OSFamily:  "linux",
			NodeID:    "node1",
			Overrides: map[string]string{"osDescription": "Alpine Linux v3.20"},
		}, "restart", map[string]any{"name": "caddy"})
		if err != nil {
			t.Fatalf("Compile error: %v", err)
		}
		if spec.Steps[0].Module != "ansible.builtin.service" {
			t.Errorf("expected ansible.builtin.service on Alpine, got %s", spec.Steps[0].Module)
		}
		if got := spec.Steps[0].Params["name"]; got != "caddy" {
			t.Errorf("non-systemd units must not be normalized, got %v", got)
		}
	})

	t.Run("non-systemd user scope still escalates", func(t *testing.T) {
		spec, err := p.Compile(plugin.HostFacts{
			OSFamily:  "linux",
			NodeID:    "node1",
			Overrides: map[string]string{"initSystem": "openrc"},
		}, "restart", map[string]any{"name": "caddy", "scope": "user"})
		if err != nil {
			t.Fatalf("Compile error: %v", err)
		}
		params := spec.Steps[0].Params
		if spec.Steps[0].Become == nil || !*spec.Steps[0].Become {
			t.Errorf("expected become=true for sysv units, got %v", spec.Steps[0].Become)
		}
		if _, ok := params["scope"]; ok {
			t.Errorf("sysv units have no systemd scope, got %v", params["scope"])
		}
	})

	t.Run("unsupported lifecycle action", func(t *testing.T) {
		if _, err := p.Compile(facts, "mask", map[string]any{"name": "caddy"}); err == nil {
			t.Fatal("expected an error for an unsupported action")
		}
	})
}

func TestServicePlugin_CompileTaskBranches(t *testing.T) {
	ctx := context.Background()
	p := service.New()
	facts := plugin.HostFacts{OSFamily: "linux", NodeID: "node1"}

	t.Run("action from params", func(t *testing.T) {
		spec, err := p.CompileTask(ctx, facts, newapi.TaskRequest{
			Params: map[string]any{"action": " restart ", "name": "nginx"},
		})
		if err != nil {
			t.Fatalf("CompileTask error: %v", err)
		}
		if spec.Steps[0].Params["state"] != "restarted" {
			t.Errorf("expected restarted state, got %v", spec.Steps[0].Params["state"])
		}
	})

	t.Run("state aliases map to actions", func(t *testing.T) {
		tests := []struct {
			state   string
			param   string
			wantVal any
		}{
			{"started", "state", "started"},
			{"start", "state", "started"},
			{"stopped", "state", "stopped"},
			{"stop", "state", "stopped"},
			{"restarted", "state", "restarted"},
			{"restart", "state", "restarted"},
			{"reloaded", "state", "reloaded"},
			{"reload", "state", "reloaded"},
			{"enabled", "enabled", true},
			{"enable", "enabled", true},
			{"disabled", "enabled", false},
			{"disable", "enabled", false},
		}
		for _, tc := range tests {
			t.Run(tc.state, func(t *testing.T) {
				spec, err := p.CompileTask(ctx, facts, newapi.TaskRequest{
					Params: map[string]any{"state": tc.state, "name": "nginx"},
				})
				if err != nil {
					t.Fatalf("CompileTask(%q) error: %v", tc.state, err)
				}
				if got := spec.Steps[0].Params[tc.param]; got != tc.wantVal {
					t.Errorf("state %q: expected %s=%v, got %v", tc.state, tc.param, tc.wantVal, got)
				}
			})
		}
	})

	t.Run("unknown state surfaces as unsupported action", func(t *testing.T) {
		if _, err := p.CompileTask(ctx, facts, newapi.TaskRequest{
			Params: map[string]any{"state": "masked", "name": "nginx"},
		}); err == nil {
			t.Fatal("expected an error for an unmapped state")
		}
	})

	t.Run("no action or state is rejected", func(t *testing.T) {
		if _, err := p.CompileTask(ctx, facts, newapi.TaskRequest{}); err == nil {
			t.Fatal("expected an error when no action is provided")
		}
	})
}

func TestServicePlugin_ValidateActionAliases(t *testing.T) {
	p := service.New()
	facts := plugin.HostFacts{OSFamily: "linux", NodeID: "node1"}

	valid := []struct {
		action string
		opts   map[string]any
	}{
		{"write_dropin", map[string]any{"name": "sshd.service", "content": "[Service]\n"}},
		{"install-dropin", map[string]any{"name": "sshd.service", "content": "[Service]\n"}},
		{"daemon_reload", map[string]any{"scope": "user"}},
		{"DAEMON-RELOAD", map[string]any{"scope": "system"}},
	}
	for _, tc := range valid {
		if err := p.ValidateAction(facts, tc.action, tc.opts); err != nil {
			t.Errorf("ValidateAction(%q) unexpectedly failed: %v", tc.action, err)
		}
	}

	invalid := []struct {
		action string
		opts   map[string]any
	}{
		{"restart", map[string]any{"service": ""}},
		{"restart", map[string]any{"service": 42}},
	}
	for _, tc := range invalid {
		if err := p.ValidateAction(facts, tc.action, tc.opts); err == nil {
			t.Errorf("ValidateAction(%q, %v) unexpectedly passed", tc.action, tc.opts)
		}
	}
}

package ingress

import (
	"slices"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

func TestPluginImplementsActorAndManagementPlugin(t *testing.T) {
	var _ plugin.Actor = New()
	var _ newapi.ManagementPlugin = New()
}

func TestManagementActionsAndActionsProjection(t *testing.T) {
	p := New()
	mgmt := p.ManagementActions()
	legacy := p.Actions()

	if len(mgmt) != 3 {
		t.Fatalf("ManagementActions() = %d entries, want 3", len(mgmt))
	}
	if len(legacy) != len(mgmt) {
		t.Fatalf("Actions() = %d, ManagementActions() = %d, want equal length", len(legacy), len(mgmt))
	}

	wantOrder := []struct {
		name        string
		category    newapi.ManagementActionCategory
		idempotent  bool
		dangerous   bool
		invalidates []plugin.Kind
		optNames    []string
	}{
		{
			name:       "validate_config",
			category:   newapi.ActionCategoryDiagnostic,
			idempotent: true,
			dangerous:  false,
			optNames:   []string{"proxy"},
		},
		{
			name:        "reload_proxy",
			category:    newapi.ActionCategoryLifecycle,
			idempotent:  true,
			dangerous:   false,
			invalidates: []plugin.Kind{plugin.KindNetwork},
			optNames:    []string{"proxy"},
		},
		{
			name:        "renew_cert",
			category:    newapi.ActionCategorySecurity,
			idempotent:  true,
			dangerous:   false,
			invalidates: []plugin.Kind{plugin.KindNetwork},
			optNames:    []string{"provider", "dryRun"},
		},
	}

	for i, want := range wantOrder {
		spec := mgmt[i]
		if spec.Name != want.name {
			t.Errorf("mgmt[%d].Name = %q, want %q", i, spec.Name, want.name)
		}
		if spec.Label == "" || spec.Description == "" {
			t.Errorf("mgmt[%d] (%s) missing label or description: %+v", i, spec.Name, spec)
		}
		if spec.Category != want.category {
			t.Errorf("mgmt[%d] (%s).Category = %q, want %q", i, spec.Name, spec.Category, want.category)
		}
		if spec.Idempotent != want.idempotent || spec.Dangerous != want.dangerous {
			t.Errorf("mgmt[%d] (%s) flags = (idempotent=%v, dangerous=%v), want (%v, %v)",
				i, spec.Name, spec.Idempotent, spec.Dangerous, want.idempotent, want.dangerous)
		}
		if !slices.Equal(spec.InvalidatesKinds, want.invalidates) {
			t.Errorf("mgmt[%d] (%s).InvalidatesKinds = %v, want %v", i, spec.Name, spec.InvalidatesKinds, want.invalidates)
		}

		gotOptNames := make([]string, len(spec.Options))
		for j, opt := range spec.Options {
			gotOptNames[j] = opt.Name
		}
		if !slices.Equal(gotOptNames, want.optNames) {
			t.Errorf("mgmt[%d] (%s).Options = %v, want %v", i, spec.Name, gotOptNames, want.optNames)
		}

		if legacy[i].Name != spec.Name || legacy[i].Label != spec.Label || legacy[i].Description != spec.Description {
			t.Errorf("Actions()[%d] = %+v, want projection of %+v", i, legacy[i], spec.ActionSpec)
		}
		if len(legacy[i].Options) != len(spec.Options) {
			t.Errorf("Actions()[%d].Options len = %d, want %d", i, len(legacy[i].Options), len(spec.Options))
		}
	}

	// Verify exact option schemas.
	if opt := mgmt[0].Options[0]; opt.Type != "select" || !opt.Required || !slices.Equal(opt.Enum, []string{"caddy", "nginx", "traefik"}) {
		t.Errorf("validate_config proxy option = %+v", opt)
	}
	if opt := mgmt[1].Options[0]; opt.Type != "select" || !opt.Required || !slices.Equal(opt.Enum, []string{"caddy", "nginx", "traefik"}) {
		t.Errorf("reload_proxy proxy option = %+v", opt)
	}
	if opt := mgmt[2].Options[0]; opt.Type != "select" || !opt.Required || !slices.Equal(opt.Enum, []string{"certbot", "caddy"}) {
		t.Errorf("renew_cert provider option = %+v", opt)
	}
	if opt := mgmt[2].Options[1]; opt.Type != "bool" || opt.Required || opt.Default != false {
		t.Errorf("renew_cert dryRun option = %+v", opt)
	}
}

func assertNoShell(t *testing.T, task plugin.TaskSpec) {
	t.Helper()
	for i, step := range task.Steps {
		if step.Module == "ansible.builtin.shell" {
			t.Errorf("step[%d] (%s) uses forbidden ansible.builtin.shell", i, step.Name)
		}
		if _, hasCmd := step.Params["cmd"]; hasCmd {
			t.Errorf("step[%d] (%s) sets free-form cmd param instead of fixed argv", i, step.Name)
		}
		if argv, ok := step.Params["argv"].([]string); ok {
			for _, arg := range argv {
				if arg == "sh" || arg == "-c" || strings.Contains(arg, "sh -c") {
					t.Errorf("step[%d] (%s) argv contains shell wrapper: %v", i, step.Name, argv)
				}
			}
		}
	}
}

func assertCommandStep(t *testing.T, step plugin.TaskStep, wantArgv []string) {
	t.Helper()
	if step.Module != "ansible.builtin.command" {
		t.Fatalf("step %q module = %q, want ansible.builtin.command", step.Name, step.Module)
	}
	if len(step.Params) != 1 {
		t.Errorf("step %q params = %v, want only argv", step.Name, step.Params)
	}
	argv, ok := step.Params["argv"].([]string)
	if !ok {
		t.Fatalf("step %q argv = %T, want []string", step.Name, step.Params["argv"])
	}
	if !slices.Equal(argv, wantArgv) {
		t.Errorf("step %q argv = %v, want %v", step.Name, argv, wantArgv)
	}
}

func assertSystemdReloadStep(t *testing.T, step plugin.TaskStep, wantName string) {
	t.Helper()
	if step.Module != "ansible.builtin.systemd" {
		t.Fatalf("step %q module = %q, want ansible.builtin.systemd", step.Name, step.Module)
	}
	if len(step.Params) != 2 {
		t.Errorf("step %q params = %v, want only name and state", step.Name, step.Params)
	}
	if step.Params["name"] != wantName {
		t.Errorf("step %q name = %v, want %q", step.Name, step.Params["name"], wantName)
	}
	if step.Params["state"] != "reloaded" {
		t.Errorf("step %q state = %v, want reloaded", step.Name, step.Params["state"])
	}
}

func TestCompileValidateConfig(t *testing.T) {
	cases := []struct {
		proxy    string
		wantArgv []string
	}{
		{"caddy", []string{"caddy", "validate", "--config", "/etc/caddy/Caddyfile"}},
		{"nginx", []string{"nginx", "-t"}},
		{"traefik", []string{"traefik", "version"}},
	}

	p := New()
	for _, tc := range cases {
		t.Run(tc.proxy, func(t *testing.T) {
			opts := map[string]any{"proxy": tc.proxy}
			if err := p.ValidateAction(hostFacts(), "validate_config", opts); err != nil {
				t.Fatalf("ValidateAction error = %v", err)
			}
			task, err := p.Compile(hostFacts(), "validate_config", opts)
			if err != nil {
				t.Fatalf("Compile error = %v", err)
			}
			if task.Name == "" {
				t.Error("task.Name must not be empty")
			}
			assertNoShell(t, task)
			if len(task.Steps) != 1 {
				t.Fatalf("steps = %d, want 1", len(task.Steps))
			}
			assertCommandStep(t, task.Steps[0], tc.wantArgv)
		})
	}
}

func TestCompileReloadProxy(t *testing.T) {
	cases := []struct {
		proxy        string
		wantValidate []string // nil for traefik (no static validate subcommand)
	}{
		{"caddy", []string{"caddy", "validate", "--config", "/etc/caddy/Caddyfile"}},
		{"nginx", []string{"nginx", "-t"}},
		{"traefik", nil},
	}

	p := New()
	for _, tc := range cases {
		t.Run(tc.proxy, func(t *testing.T) {
			opts := map[string]any{"proxy": tc.proxy}
			if err := p.ValidateAction(hostFacts(), "reload_proxy", opts); err != nil {
				t.Fatalf("ValidateAction error = %v", err)
			}
			task, err := p.Compile(hostFacts(), "reload_proxy", opts)
			if err != nil {
				t.Fatalf("Compile error = %v", err)
			}
			if task.Name == "" {
				t.Error("task.Name must not be empty")
			}
			assertNoShell(t, task)

			if tc.wantValidate != nil {
				if len(task.Steps) != 2 {
					t.Fatalf("steps = %d, want 2 (validate + reload)", len(task.Steps))
				}
				assertCommandStep(t, task.Steps[0], tc.wantValidate)
				assertSystemdReloadStep(t, task.Steps[1], tc.proxy)
			} else {
				if len(task.Steps) != 1 {
					t.Fatalf("traefik steps = %d, want 1 (reload only)", len(task.Steps))
				}
				assertSystemdReloadStep(t, task.Steps[0], tc.proxy)
				if !strings.Contains(strings.ToLower(task.Steps[0].Name), "no standalone static validate") {
					t.Errorf("traefik step name %q should note lack of standalone static validate subcommand", task.Steps[0].Name)
				}
			}
		})
	}
}

func TestCompileRenewCert(t *testing.T) {
	cases := []struct {
		name     string
		opts     map[string]any
		wantArgv []string
	}{
		{
			name:     "certbot default (omitted dryRun)",
			opts:     map[string]any{"provider": "certbot"},
			wantArgv: []string{"certbot", "renew", "--non-interactive"},
		},
		{
			name:     "certbot dryRun false",
			opts:     map[string]any{"provider": "certbot", "dryRun": false},
			wantArgv: []string{"certbot", "renew", "--non-interactive"},
		},
		{
			name:     "certbot dryRun true",
			opts:     map[string]any{"provider": "certbot", "dryRun": true},
			wantArgv: []string{"certbot", "renew", "--non-interactive", "--dry-run"},
		},
		{
			name:     "caddy default (omitted dryRun)",
			opts:     map[string]any{"provider": "caddy"},
			wantArgv: []string{"caddy", "reload", "--config", "/etc/caddy/Caddyfile"},
		},
		{
			name:     "caddy dryRun false",
			opts:     map[string]any{"provider": "caddy", "dryRun": false},
			wantArgv: []string{"caddy", "reload", "--config", "/etc/caddy/Caddyfile"},
		},
		{
			name:     "caddy dryRun true",
			opts:     map[string]any{"provider": "caddy", "dryRun": true},
			wantArgv: []string{"caddy", "validate", "--config", "/etc/caddy/Caddyfile"},
		},
	}

	p := New()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := p.ValidateAction(hostFacts(), "renew_cert", tc.opts); err != nil {
				t.Fatalf("ValidateAction error = %v", err)
			}
			task, err := p.Compile(hostFacts(), "renew_cert", tc.opts)
			if err != nil {
				t.Fatalf("Compile error = %v", err)
			}
			if task.Name == "" {
				t.Error("task.Name must not be empty")
			}
			assertNoShell(t, task)
			if len(task.Steps) != 1 {
				t.Fatalf("steps = %d, want 1", len(task.Steps))
			}
			assertCommandStep(t, task.Steps[0], tc.wantArgv)
		})
	}
}

func TestValidateAndCompileRejectInvalidInputWithoutEchoing(t *testing.T) {
	cases := []struct {
		name      string
		action    string
		opts      map[string]any
		forbidden []string // rejected inputs that MUST NOT appear in the error string
	}{
		{
			name:      "unknown action",
			action:    "restart_all_evil",
			opts:      map[string]any{"proxy": "nginx"},
			forbidden: []string{"restart_all_evil"},
		},
		{
			name:      "unknown action with shell injection",
			action:    "reload; rm -rf /",
			opts:      nil,
			forbidden: []string{"reload; rm -rf /", "rm -rf"},
		},
		{
			name:      "validate_config unknown option key",
			action:    "validate_config",
			opts:      map[string]any{"proxy": "nginx", "secret_extra_key": "secret_val"},
			forbidden: []string{"secret_extra_key", "secret_val"},
		},
		{
			name:   "validate_config nil options",
			action: "validate_config",
			opts:   nil,
		},
		{
			name:   "validate_config missing proxy",
			action: "validate_config",
			opts:   map[string]any{},
		},
		{
			name:   "validate_config nil proxy",
			action: "validate_config",
			opts:   map[string]any{"proxy": nil},
		},
		{
			name:      "validate_config bad proxy enum",
			action:    "validate_config",
			opts:      map[string]any{"proxy": "haproxy"},
			forbidden: []string{"haproxy"},
		},
		{
			name:      "validate_config proxy uppercase",
			action:    "validate_config",
			opts:      map[string]any{"proxy": "NGINX"},
			forbidden: []string{"NGINX"},
		},
		{
			name:      "validate_config proxy shell injection",
			action:    "validate_config",
			opts:      map[string]any{"proxy": "nginx; $(id)"},
			forbidden: []string{"nginx; $(id)", "$(id)"},
		},
		{
			name:      "validate_config proxy wrong type int",
			action:    "validate_config",
			opts:      map[string]any{"proxy": 424242},
			forbidden: []string{"424242"},
		},
		{
			name:      "validate_config proxy empty string",
			action:    "validate_config",
			opts:      map[string]any{"proxy": ""},
			forbidden: nil,
		},
		{
			name:      "reload_proxy unknown option key",
			action:    "reload_proxy",
			opts:      map[string]any{"proxy": "caddy", "force_flag": true},
			forbidden: []string{"force_flag"},
		},
		{
			name:   "reload_proxy missing proxy",
			action: "reload_proxy",
			opts:   map[string]any{},
		},
		{
			name:      "reload_proxy bad proxy enum",
			action:    "reload_proxy",
			opts:      map[string]any{"proxy": "envoy"},
			forbidden: []string{"envoy"},
		},
		{
			name:      "reload_proxy wrong type bool",
			action:    "reload_proxy",
			opts:      map[string]any{"proxy": true},
			forbidden: []string{"true"},
		},
		{
			name:      "renew_cert unknown option key",
			action:    "renew_cert",
			opts:      map[string]any{"provider": "certbot", "config_path": "/etc/shadow"},
			forbidden: []string{"config_path", "/etc/shadow"},
		},
		{
			name:   "renew_cert nil options",
			action: "renew_cert",
			opts:   nil,
		},
		{
			name:   "renew_cert missing provider",
			action: "renew_cert",
			opts:   map[string]any{"dryRun": true},
		},
		{
			name:   "renew_cert nil provider",
			action: "renew_cert",
			opts:   map[string]any{"provider": nil},
		},
		{
			name:      "renew_cert bad provider enum",
			action:    "renew_cert",
			opts:      map[string]any{"provider": "acme.sh"},
			forbidden: []string{"acme.sh"},
		},
		{
			name:      "renew_cert provider wrong type int",
			action:    "renew_cert",
			opts:      map[string]any{"provider": 99999},
			forbidden: []string{"99999"},
		},
		{
			name:      "renew_cert dryRun string true rejected",
			action:    "renew_cert",
			opts:      map[string]any{"provider": "certbot", "dryRun": "true"},
			forbidden: []string{"true"},
		},
		{
			name:      "renew_cert dryRun string false rejected",
			action:    "renew_cert",
			opts:      map[string]any{"provider": "caddy", "dryRun": "false"},
			forbidden: []string{"false"},
		},
		{
			name:      "renew_cert dryRun int rejected",
			action:    "renew_cert",
			opts:      map[string]any{"provider": "certbot", "dryRun": 1337},
			forbidden: []string{"1337"},
		},
		{
			name:   "renew_cert dryRun explicit nil rejected",
			action: "renew_cert",
			opts:   map[string]any{"provider": "certbot", "dryRun": nil},
		},
		{
			name:      "renew_cert proxy key rejected as unknown",
			action:    "renew_cert",
			opts:      map[string]any{"provider": "certbot", "proxy": "nginx"},
			forbidden: []string{"nginx"},
		},
	}

	p := New()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := p.ValidateAction(hostFacts(), tc.action, tc.opts)
			if err == nil {
				t.Fatalf("ValidateAction(%q, %v) = nil, want error", tc.action, tc.opts)
			}
			for _, bad := range tc.forbidden {
				if strings.Contains(err.Error(), bad) {
					t.Errorf("ValidateAction error %q echoed rejected input %q", err.Error(), bad)
				}
			}

			task, compileErr := p.Compile(hostFacts(), tc.action, tc.opts)
			if compileErr == nil {
				t.Fatalf("Compile(%q, %v) = %+v, want error", tc.action, tc.opts, task)
			}
			if task.Name != "" || len(task.Steps) != 0 || len(task.SecretsMasked) != 0 {
				t.Errorf("Compile(%q, %v) returned non-zero TaskSpec %+v on error", tc.action, tc.opts, task)
			}
			for _, bad := range tc.forbidden {
				if strings.Contains(compileErr.Error(), bad) {
					t.Errorf("Compile error %q echoed rejected input %q", compileErr.Error(), bad)
				}
			}
		})
	}
}

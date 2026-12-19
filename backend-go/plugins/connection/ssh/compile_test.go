package ssh_test

import (
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	sshplugin "air-traffic-control/backend/plugins/connection/ssh"
)

func TestCompile_TimeoutOptionVariants(t *testing.T) {
	p := sshplugin.New()
	tests := []struct {
		name        string
		opts        map[string]any
		wantTimeout int
	}{
		{"int", map[string]any{"timeout": 5}, 5},
		{"zero int", map[string]any{"timeout": 0}, sshplugin.DefaultTimeoutSeconds},
		{"float", map[string]any{"timeout": float64(9)}, 9},
		{"zero float", map[string]any{"timeout": float64(0)}, sshplugin.DefaultTimeoutSeconds},
		{"string", map[string]any{"timeout": "7"}, 7},
		{"invalid string", map[string]any{"timeout": "soon"}, sshplugin.DefaultTimeoutSeconds},
		{"negative string", map[string]any{"timeout": "-3"}, sshplugin.DefaultTimeoutSeconds},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			spec, err := p.Compile(plugin.HostFacts{}, "test_connection", tc.opts)
			if err != nil {
				t.Fatalf("Compile failed: %v", err)
			}
			if len(spec.Steps) != 1 || spec.Steps[0].Params["timeout"] != tc.wantTimeout {
				t.Errorf("expected timeout %d, got %+v", tc.wantTimeout, spec.Steps)
			}
		})
	}
}

func TestCompile_AuthorizeKeyDefaults(t *testing.T) {
	p := sshplugin.New()
	facts := plugin.HostFacts{Overrides: map[string]string{"user": "deploy"}}

	spec, err := p.Compile(facts, "authorize_key", map[string]any{
		"public_key": "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITestKey",
	})
	if err != nil {
		t.Fatalf("Compile failed: %v", err)
	}
	if spec.Name != "Authorize SSH key for deploy" {
		t.Errorf("expected the effective user in the task name, got %q", spec.Name)
	}
	params := spec.Steps[0].Params
	if params["path"] != "~deploy/.ssh/authorized_keys" || params["state"] != "present" {
		t.Errorf("unexpected authorize_key defaults: %+v", params)
	}

	// A whitespace-only key passes schema validation but is empty after trimming.
	if _, err := p.Compile(facts, "authorize_key", map[string]any{"public_key": "  "}); err == nil {
		t.Error("expected an error for a blank public_key")
	}
}

func TestCompile_RestartSSHDDefaultAndUnknownAction(t *testing.T) {
	p := sshplugin.New()
	spec, err := p.Compile(plugin.HostFacts{}, "restart_sshd", nil)
	if err != nil {
		t.Fatalf("Compile failed: %v", err)
	}
	if spec.Steps[0].Params["name"] != "sshd" {
		t.Errorf("expected default sshd service, got %+v", spec.Steps[0].Params)
	}

	if _, err := p.Compile(plugin.HostFacts{}, "bogus_action", nil); err == nil {
		t.Error("expected an error for an unsupported action")
	}
}

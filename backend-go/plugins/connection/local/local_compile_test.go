package local_test

import (
	"context"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	localplugin "air-traffic-control/backend/plugins/connection/local"
)

func TestCompile_ValidationErrors(t *testing.T) {
	p := localplugin.New()
	facts := plugin.HostFacts{NodeID: "controller", HostRoute: "127.0.0.1"}

	if _, err := p.Compile(facts, "bogus", nil); err == nil {
		t.Fatal("expected error for unsupported action")
	}
	if _, err := p.Compile(facts, "  ", nil); err == nil {
		t.Fatal("expected error for blank action")
	}

	// CompileTask routes through Compile and propagates its validation error.
	if _, err := p.CompileTask(context.Background(), facts, newapi.TaskRequest{Action: "bogus"}); err == nil {
		t.Fatal("expected error for unsupported action from CompileTask")
	}
}

func TestCompile_OptionFallbacks(t *testing.T) {
	p := localplugin.New()
	facts := plugin.HostFacts{NodeID: "controller", HostRoute: "127.0.0.1"}

	// Non-string and blank option values fall back to the schema defaults.
	spec, err := p.Compile(facts, "ping", map[string]any{"data": 42})
	if err != nil {
		t.Fatalf("Compile ping failed: %v", err)
	}
	if got := spec.Steps[0].Params["data"]; got != "pong" {
		t.Errorf("ping data = %v, want default pong", got)
	}

	spec, err = p.Compile(facts, "gather_facts", map[string]any{"filter": "  "})
	if err != nil {
		t.Fatalf("Compile gather_facts failed: %v", err)
	}
	if got := spec.Steps[0].Params["filter"]; got != "*" {
		t.Errorf("gather_facts filter = %v, want default *", got)
	}

	spec, err = p.Compile(facts, "gather_facts", nil)
	if err != nil {
		t.Fatalf("Compile gather_facts without options failed: %v", err)
	}
	if got := spec.Steps[0].Params["filter"]; got != "*" {
		t.Errorf("gather_facts filter = %v, want default *", got)
	}
}

func TestCompile_SecretsMaskedFromGlobalStore(t *testing.T) {
	store := installGlobalSettingsStore(t)
	p := localplugin.New()
	facts := plugin.HostFacts{NodeID: "controller", HostRoute: "127.0.0.1"}

	if err := store.Save(localplugin.SettingsPageID, map[string]any{
		localplugin.FieldEnvironmentVaultVar: "vault_local_env_secret",
	}); err != nil {
		t.Fatalf("failed to save settings: %v", err)
	}

	spec, err := p.Compile(facts, "ping", nil)
	if err != nil {
		t.Fatalf("Compile ping failed: %v", err)
	}
	want := plugin.MaskedSecretValue("vault_local_env_secret")
	if got := spec.SecretsMasked[localplugin.FieldEnvironmentVaultVar]; got != want {
		t.Errorf("SecretsMasked = %q, want %q", got, want)
	}

	// A stored mask placeholder is never treated as secret material.
	if err := store.Save(localplugin.SettingsPageID, map[string]any{
		localplugin.FieldEnvironmentVaultVar: plugin.MaskedSecretValue("vault_local_env_secret"),
	}); err != nil {
		t.Fatalf("failed to save settings: %v", err)
	}
	spec, err = p.Compile(facts, "ping", nil)
	if err != nil {
		t.Fatalf("Compile ping failed: %v", err)
	}
	if spec.SecretsMasked != nil {
		t.Errorf("expected no masked secrets for a stored placeholder, got %+v", spec.SecretsMasked)
	}
}

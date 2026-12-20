package apk_test

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/plugins/package/apk"
)

func TestApkPlugin_CompileErrors(t *testing.T) {
	p := apk.New()
	facts := plugin.HostFacts{NodeID: "node-alpine", OSFamily: "linux"}

	if _, err := p.Compile(facts, "install", map[string]any{}); err == nil ||
		!strings.Contains(err.Error(), "package name is required") {
		t.Errorf("expected package-name-required error for install, got %v", err)
	}
	if _, err := p.Compile(facts, "remove", nil); err == nil ||
		!strings.Contains(err.Error(), "package name is required") {
		t.Errorf("expected package-name-required error for remove, got %v", err)
	}
	if _, err := p.Compile(facts, "bogus", map[string]any{"name": "htop"}); err == nil ||
		!strings.Contains(err.Error(), "unsupported package action") {
		t.Errorf("expected unsupported-action error, got %v", err)
	}

	if _, err := p.CompileTask(context.Background(), facts, newapi.TaskRequest{
		Action: "   ",
		Params: map[string]any{"action": 42},
	}); err == nil || !strings.Contains(err.Error(), "action is required") {
		t.Errorf("expected action-required error for non-string params action, got %v", err)
	}
}

func TestApkPlugin_CompileValidActions(t *testing.T) {
	p := apk.New()
	facts := plugin.HostFacts{NodeID: "node-alpine", OSFamily: "linux"}

	tests := []struct {
		action      string
		opts        map[string]any
		wantState   string
		wantName    string
		wantUpgrade bool
	}{
		{action: "install", opts: map[string]any{"name": "htop"}, wantState: "present", wantName: "htop"},
		{action: "remove", opts: map[string]any{"name": "curl"}, wantState: "absent", wantName: "curl"},
		{action: "update", opts: map[string]any{"name": "openssl"}, wantState: "latest", wantName: "openssl"},
		{action: "update", opts: map[string]any{"name": "*"}, wantState: "latest", wantUpgrade: true},
		{action: "update", opts: nil, wantState: "latest", wantUpgrade: true},
	}
	for _, tc := range tests {
		spec, err := p.Compile(facts, tc.action, tc.opts)
		if err != nil {
			t.Fatalf("Compile(%q, %#v) failed: %v", tc.action, tc.opts, err)
		}
		if len(spec.Steps) != 1 || spec.Steps[0].Module != "community.general.apk" {
			t.Fatalf("Compile(%q) returned unexpected steps: %+v", tc.action, spec.Steps)
		}
		params := spec.Steps[0].Params
		if params["state"] != tc.wantState {
			t.Errorf("Compile(%q) state = %v, want %q", tc.action, params["state"], tc.wantState)
		}
		if tc.wantUpgrade {
			if params["update_cache"] != true || params["upgrade"] != true {
				t.Errorf("Compile(%q) expected update_cache and upgrade, got %+v", tc.action, params)
			}
			if _, ok := params["name"]; ok {
				t.Errorf("Compile(%q) should not set name for wildcard update, got %+v", tc.action, params)
			}
			continue
		}
		if params["name"] != tc.wantName {
			t.Errorf("Compile(%q) name = %v, want %q", tc.action, params["name"], tc.wantName)
		}
	}
}

func TestApkPlugin_ValidateActionNormalizesInput(t *testing.T) {
	p := apk.New()
	facts := plugin.HostFacts{NodeID: "node-alpine", OSFamily: "linux"}

	if err := p.ValidateAction(facts, "  INSTALL  ", map[string]any{"name": "htop"}); err != nil {
		t.Errorf("expected case-insensitive, trimmed action to validate, got %v", err)
	}
}

func TestApkPlugin_CompileMultipleNames(t *testing.T) {
	p := apk.New()
	spec, err := p.Compile(plugin.HostFacts{NodeID: "node-alpine", OSFamily: "linux"}, "install", map[string]any{"names": []string{"htop", "curl"}})
	if err != nil {
		t.Fatalf("Compile failed: %v", err)
	}
	names, ok := spec.Steps[0].Params["name"].([]string)
	if !ok || len(names) != 2 || names[0] != "htop" || names[1] != "curl" {
		t.Fatalf("name = %#v, want the full list in one transaction", spec.Steps[0].Params["name"])
	}
}

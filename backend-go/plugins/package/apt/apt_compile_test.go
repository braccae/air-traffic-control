package apt_test

import (
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/package/apt"
)

func TestAptPlugin_CompileBranches(t *testing.T) {
	p := apt.New()
	facts := plugin.HostFacts{OSFamily: "linux"}

	t.Run("remove maps to absent", func(t *testing.T) {
		spec, err := p.Compile(facts, "remove", map[string]any{"name": "nginx"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(spec.Steps) != 1 {
			t.Fatalf("expected one step, got %+v", spec.Steps)
		}
		step := spec.Steps[0]
		if step.Module != "ansible.builtin.apt" || step.Params["state"] != "absent" || step.Params["name"] != "nginx" {
			t.Errorf("unexpected remove step: %+v", step)
		}
	})

	t.Run("update defaults to wildcard", func(t *testing.T) {
		spec, err := p.Compile(facts, "update", nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		params := spec.Steps[0].Params
		if params["state"] != "latest" || params["update_cache"] != true || params["upgrade"] != "dist" {
			t.Errorf("unexpected update step params: %+v", params)
		}
		if _, ok := params["name"]; ok {
			t.Errorf("wildcard update should not set name, got %+v", params)
		}
	})

	t.Run("missing name for non-update action", func(t *testing.T) {
		if _, err := p.Compile(facts, "install", nil); err == nil {
			t.Error("expected an error when name is missing for install")
		}
	})

	t.Run("unsupported action", func(t *testing.T) {
		if _, err := p.Compile(facts, "purge", map[string]any{"name": "nginx"}); err == nil {
			t.Error("expected an error for an unsupported action")
		}
	})

	t.Run("multiple names become one transaction", func(t *testing.T) {
		spec, err := p.Compile(facts, "install", map[string]any{"names": []string{"cowsay", "sl"}})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		params := spec.Steps[0].Params
		names, ok := params["name"].([]string)
		if !ok || len(names) != 2 || names[0] != "cowsay" || names[1] != "sl" {
			t.Errorf("name = %#v, want the full list in one step", params["name"])
		}
		if params["state"] != "present" {
			t.Errorf("state = %v", params["state"])
		}
	})
}

package libvirt_test

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/plugins/vm/libvirt"
)

func TestLibvirtPlugin_CompileTask(t *testing.T) {
	p, ok := plugin.Get("vm/libvirt")
	if !ok {
		t.Fatalf("vm/libvirt not registered")
	}
	tcp, ok := p.(newapi.TaskCompileProvider)
	if !ok {
		t.Fatalf("vm/libvirt does not implement newapi.TaskCompileProvider")
	}
	ctx := context.Background()
	facts := plugin.HostFacts{NodeID: "node-1", OSFamily: "linux"}

	t.Run("missing action", func(t *testing.T) {
		if _, err := tcp.CompileTask(ctx, facts, newapi.TaskRequest{}); err == nil {
			t.Fatal("expected an error when no action is provided")
		}
	})

	t.Run("action from params", func(t *testing.T) {
		spec, err := tcp.CompileTask(ctx, facts, newapi.TaskRequest{
			Params: map[string]any{"action": "start", "name": "param-vm"},
		})
		if err != nil {
			t.Fatalf("CompileTask failed: %v", err)
		}
		if got := spec.Steps[0].Params["state"]; got != "running" {
			t.Errorf("state = %v, want running", got)
		}
	})

	t.Run("explicit action wins over params", func(t *testing.T) {
		spec, err := tcp.CompileTask(ctx, facts, newapi.TaskRequest{
			Action: "  shutdown  ",
			Params: map[string]any{"action": "destroy", "name": "explicit-vm"},
		})
		if err != nil {
			t.Fatalf("CompileTask failed: %v", err)
		}
		if got := spec.Steps[0].Params["state"]; got != "shutdown" {
			t.Errorf("state = %v, want shutdown", got)
		}
	})

	t.Run("unsupported action", func(t *testing.T) {
		if _, err := tcp.CompileTask(ctx, facts, newapi.TaskRequest{
			Action: "frobnicate",
			Params: map[string]any{"name": "vm1"},
		}); err == nil {
			t.Fatal("expected an error for an unsupported action")
		}
	})
}

func TestLibvirtPlugin_Compile(t *testing.T) {
	p, ok := plugin.Get("vm/libvirt")
	if !ok {
		t.Fatalf("vm/libvirt not registered")
	}
	actor, ok := p.(plugin.Actor)
	if !ok {
		t.Fatalf("vm/libvirt does not implement plugin.Actor")
	}
	facts := plugin.HostFacts{NodeID: "node-1", OSFamily: "linux"}

	t.Run("missing domain name", func(t *testing.T) {
		if _, err := actor.Compile(facts, "start", nil); err == nil {
			t.Fatal("expected an error when the domain name is missing")
		}
	})

	t.Run("name from vmid", func(t *testing.T) {
		spec, err := actor.Compile(facts, "start", map[string]any{"vmid": " vm-from-vmid "})
		if err != nil {
			t.Fatalf("Compile failed: %v", err)
		}
		if got := spec.Steps[0].Params["name"]; got != "vm-from-vmid" {
			t.Errorf("name = %v, want vm-from-vmid", got)
		}
	})

	t.Run("lifecycle states", func(t *testing.T) {
		states := map[string]string{
			"start":    "running",
			"shutdown": "shutdown",
			"destroy":  "destroyed",
			"reboot":   "restarted",
			"reset":    "restarted",
			"suspend":  "paused",
			"resume":   "unpaused",
		}
		for action, want := range states {
			spec, err := actor.Compile(facts, action, map[string]any{"name": "vm1"})
			if err != nil {
				t.Fatalf("Compile(%q) failed: %v", action, err)
			}
			if len(spec.Steps) != 1 || spec.Steps[0].Module != "community.general.virt" {
				t.Errorf("Compile(%q) produced unexpected steps: %+v", action, spec.Steps)
			}
			if got := spec.Steps[0].Params["state"]; got != want {
				t.Errorf("Compile(%q) state = %v, want %v", action, got, want)
			}
		}
	})

	t.Run("unsupported action", func(t *testing.T) {
		if _, err := actor.Compile(facts, "frobnicate", map[string]any{"name": "vm1"}); err == nil {
			t.Fatal("expected an error for an unsupported action")
		}
	})

	t.Run("create with integer options", func(t *testing.T) {
		spec, err := actor.Compile(facts, "create", map[string]any{
			"name":   "int-vm",
			"vcpus":  4,
			"ramGiB": 8,
			"diskGb": 40,
			"bridge": "br0",
		})
		if err != nil {
			t.Fatalf("Compile failed: %v", err)
		}
		if spec.Steps[0].Module != "ansible.builtin.command" {
			t.Errorf("unexpected module: %s", spec.Steps[0].Module)
		}
		cmd, _ := spec.Steps[0].Params["cmd"].(string)
		for _, want := range []string{`--name "int-vm"`, "--vcpus 4", "--memory 8192", "--disk size=40", "bridge=br0"} {
			if !strings.Contains(cmd, want) {
				t.Errorf("create command missing %q: %s", want, cmd)
			}
		}
	})

	t.Run("create with float options and default bridge", func(t *testing.T) {
		old := plugin.GlobalSettingsStore()
		t.Cleanup(func() { plugin.SetGlobalSettingsStore(old) })
		plugin.SetGlobalSettingsStore(nil)

		spec, err := actor.Compile(facts, "create", map[string]any{
			"name":   "float-vm",
			"vcpus":  float64(6),
			"ramGiB": float64(2),
			"diskGb": float64(15),
		})
		if err != nil {
			t.Fatalf("Compile failed: %v", err)
		}
		cmd, _ := spec.Steps[0].Params["cmd"].(string)
		for _, want := range []string{"--vcpus 6", "--memory 2048", "--disk size=15", "bridge=" + libvirt.DefaultNetworkBridge} {
			if !strings.Contains(cmd, want) {
				t.Errorf("create command missing %q: %s", want, cmd)
			}
		}
	})

	t.Run("create falls back to defaults for invalid values", func(t *testing.T) {
		spec, err := actor.Compile(facts, "create", map[string]any{
			"name":   "default-vm",
			"vcpus":  0,
			"ramGiB": float64(0),
			"diskGb": -5,
		})
		if err != nil {
			t.Fatalf("Compile failed: %v", err)
		}
		cmd, _ := spec.Steps[0].Params["cmd"].(string)
		for _, want := range []string{
			"--vcpus 2",
			"--memory 4096",
			"--disk size=20",
			"bridge=" + libvirt.DefaultNetworkBridge,
		} {
			if !strings.Contains(cmd, want) {
				t.Errorf("create command missing default %q: %s", want, cmd)
			}
		}
	})
}

package lxc_test

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// scriptedRunner adapts a function to plugin.Runner so tests can react to the
// exact command a plugin executes and inject execution errors.
type scriptedRunner struct {
	run func(ctx context.Context, cmd string) (string, error)
}

func (r scriptedRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	return r.run(ctx, cmd)
}

func TestLXCPlugin_ProbeBranches(t *testing.T) {
	p, ok := plugin.Get("vm/lxc")
	if !ok {
		t.Fatalf("vm/lxc not registered")
	}
	ctx := context.Background()
	facts := plugin.HostFacts{OSFamily: "linux"}

	t.Run("nil runner", func(t *testing.T) {
		det, err := p.Probe(ctx, nil, facts)
		if err != nil {
			t.Fatalf("Probe returned error: %v", err)
		}
		if det.Detected || det.Status != "OFFLINE" || det.Error != "runner is nil" {
			t.Fatalf("unexpected nil-runner detection: %+v", det)
		}
	})

	t.Run("driver reachable", func(t *testing.T) {
		r := scriptedRunner{run: func(_ context.Context, cmd string) (string, error) {
			switch {
			case strings.Contains(cmd, "command -v virsh"):
				return "/usr/bin/virsh", nil
			case strings.Contains(cmd, "lxc:/// version"):
				return "Compiled against library: libvirt 10.0.0\nRunning hypervisor: LXC 6.0.0", nil
			default:
				return "", nil
			}
		}}
		det, err := p.Probe(ctx, r, facts)
		if err != nil {
			t.Fatalf("Probe returned error: %v", err)
		}
		if !det.Detected {
			t.Fatalf("expected the lxc driver to be detected: %+v", det)
		}
		if det.Status != "LXC driver active" {
			t.Errorf("Status = %q, want %q", det.Status, "LXC driver active")
		}
		if !strings.Contains(det.Details, "lxc:///") {
			t.Errorf("Details = %q, want it to mention lxc:///", det.Details)
		}
		if det.Error != "" {
			t.Errorf("Error = %q, want empty on success", det.Error)
		}
	})
}

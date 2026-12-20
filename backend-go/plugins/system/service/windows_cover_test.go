package service

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/winshell"
)

// coverPowerShellRunner is an offline runner that speaks PowerShell natively,
// like the WinRM connection plugin. It returns a fixed stdout for every script.
type coverPowerShellRunner struct {
	stdout string
}

func (r *coverPowerShellRunner) RunCommand(_ context.Context, _ string) (string, error) {
	return r.stdout, nil
}

func (r *coverPowerShellRunner) RunPowerShell(_ context.Context, _ string) (winshell.Result, error) {
	return winshell.Result{Stdout: r.stdout}, nil
}

func coverWindowsFacts() plugin.HostFacts {
	return plugin.HostFacts{
		NodeID:           "win-1",
		OSFamily:         "windows",
		HostRoute:        "10.20.0.4",
		ActiveConnection: "connection/winrm",
	}
}

func TestWindowsStateMapping(t *testing.T) {
	tests := []struct {
		in     string
		active string
		sub    string
	}{
		{"running", "active", "running"},
		{"stopped", "inactive", "stopped"},
		{"paused", "active", "paused"},
		{"start pending", "activating", "start"},
		{"stop pending", "deactivating", "stop"},
		{"continue pending", "activating", "continue"},
		{"pause pending", "deactivating", "pause"},
		{"", "unknown", "unknown"},
		{"   ", "unknown", "unknown"},
		{"Bogus State", "bogus state", "bogus state"},
		{"  RUNNING  ", "active", "running"},
	}
	for _, tt := range tests {
		active, sub := windowsState(tt.in)
		if active != tt.active || sub != tt.sub {
			t.Errorf("windowsState(%q) = (%q, %q), want (%q, %q)", tt.in, active, sub, tt.active, tt.sub)
		}
	}
}

// TestWindowsStateThroughRead proves the mapping end-to-end: every state is
// carried in a Win32_Service record and decoded by readWindowsServices.
func TestWindowsStateThroughRead(t *testing.T) {
	tests := []struct {
		state  string
		active string
		sub    string
	}{
		{"Paused", "active", "paused"},
		{"Start Pending", "activating", "start"},
		{"Stop Pending", "deactivating", "stop"},
		{"Continue Pending", "activating", "continue"},
		{"Pause Pending", "deactivating", "pause"},
		{"", "unknown", "unknown"},
		{"Bogus State", "bogus state", "bogus state"},
	}
	for _, tt := range tests {
		t.Run(tt.state, func(t *testing.T) {
			r := &coverPowerShellRunner{stdout: fmt.Sprintf(
				`[{"Name":"Svc","DisplayName":"d","State":%q,"StartMode":"Manual"}]`, tt.state)}
			payload, err := readWindowsServices(context.Background(), r, coverWindowsFacts())
			if err != nil {
				t.Fatalf("readWindowsServices: %v", err)
			}
			if len(payload.Services) != 1 {
				t.Fatalf("services = %+v", payload.Services)
			}
			if got := payload.Services[0]; got.Active != tt.active || got.Sub != tt.sub {
				t.Fatalf("state %q mapped to (%q, %q), want (%q, %q)", tt.state, got.Active, got.Sub, tt.active, tt.sub)
			}
		})
	}
}

func TestWindowsServiceOptions(t *testing.T) {
	opts := windowsServiceOptions()
	if len(opts) != 1 {
		t.Fatalf("options = %+v, want exactly one", opts)
	}
	opt := opts[0]
	if opt.Name != "name" || opt.Type != "string" || !opt.Required {
		t.Fatalf("unexpected option: %+v", opt)
	}
}

func TestCompileWindowsServiceRebootResidual(t *testing.T) {
	h := coverWindowsFacts()

	t.Run("float timeout is truncated", func(t *testing.T) {
		spec, err := compileWindowsService(h, "reboot", map[string]any{"timeout": float64(42)})
		if err != nil {
			t.Fatalf("compileWindowsService: %v", err)
		}
		if got := spec.Steps[0].Params["reboot_timeout"]; got != 42 {
			t.Fatalf("reboot_timeout = %v, want 42", got)
		}
	})

	t.Run("non-positive and wrong-typed timeouts keep the default", func(t *testing.T) {
		for _, timeout := range []any{float64(0), float64(-5), "soon"} {
			spec, err := compileWindowsService(h, "reboot", map[string]any{"timeout": timeout})
			if err != nil {
				t.Fatalf("compileWindowsService(%v): %v", timeout, err)
			}
			if got := spec.Steps[0].Params["reboot_timeout"]; got != defaultRebootTimeoutSeconds() {
				t.Errorf("timeout %v: reboot_timeout = %v, want default %d", timeout, got, defaultRebootTimeoutSeconds())
			}
		}
	})

	t.Run("missing or blank message uses the default", func(t *testing.T) {
		want := defaultRebootMessage()
		for _, opts := range []map[string]any{nil, {"msg": "   "}} {
			spec, err := compileWindowsService(h, "reboot", opts)
			if err != nil {
				t.Fatalf("compileWindowsService(%v): %v", opts, err)
			}
			step := spec.Steps[0]
			if got := step.Params["msg"]; got != want {
				t.Errorf("opts %v: msg = %v, want %q", opts, got, want)
			}
			if !strings.Contains(step.Name, want) {
				t.Errorf("opts %v: step name %q does not carry the default message", opts, step.Name)
			}
		}
	})
}

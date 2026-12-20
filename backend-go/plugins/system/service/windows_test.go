package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/winshell"
	"air-traffic-control/backend/plugins/system/service"
)

// powerShellRunner is an offline runner that speaks PowerShell natively, like
// the WinRM connection plugin, and records the scripts it receives.
type powerShellRunner struct {
	stdout  string
	stderr  string
	exit    int
	err     error
	scripts []string
}

func (r *powerShellRunner) RunCommand(_ context.Context, _ string) (string, error) {
	return r.stdout, r.err
}

func (r *powerShellRunner) RunPowerShell(_ context.Context, script string) (winshell.Result, error) {
	r.scripts = append(r.scripts, script)
	return winshell.Result{Stdout: r.stdout, Stderr: r.stderr, ExitCode: r.exit}, r.err
}

func windowsFacts() plugin.HostFacts {
	return plugin.HostFacts{
		NodeID:           "win-1",
		OSFamily:         "windows",
		HostRoute:        "10.20.0.4",
		ActiveConnection: "connection/winrm",
		Overrides:        map[string]string{"user": "Administrator"},
	}
}

func TestServicePlugin_WindowsRead(t *testing.T) {
	payload := `[
	  {"Name":"Spooler","DisplayName":"Print Spooler","State":"Running","StartMode":"Auto","ProcessId":1200,"StartName":"LocalSystem"},
	  {"Name":"W32Time","DisplayName":"Windows Time","State":"Stopped","StartMode":"Manual","ProcessId":null,"StartName":"LocalService"}
	]`

	t.Run("array payload", func(t *testing.T) {
		r := &powerShellRunner{stdout: payload}
		p := service.New()
		data, err := p.Read(context.Background(), r, windowsFacts())
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		out, ok := data.(service.ServiceReadPayload)
		if !ok {
			t.Fatalf("unexpected payload type %T", data)
		}
		if out.Manager != "windows" {
			t.Fatalf("manager = %q", out.Manager)
		}
		if len(out.Services) != 2 {
			t.Fatalf("services = %+v", out.Services)
		}
		spooler := out.Services[0]
		if spooler.Unit != "Spooler" || spooler.Active != "active" || spooler.Sub != "running" || !spooler.Enabled || spooler.UnitFileState != "Auto" {
			t.Fatalf("unexpected spooler mapping: %+v", spooler)
		}
		timeSvc := out.Services[1]
		if timeSvc.Active != "inactive" || timeSvc.Sub != "stopped" || timeSvc.Enabled {
			t.Fatalf("unexpected w32time mapping: %+v", timeSvc)
		}
		if len(r.scripts) != 1 || !strings.Contains(r.scripts[0], "Win32_Service") {
			t.Fatalf("expected a Win32_Service query, got %+v", r.scripts)
		}
	})

	t.Run("single object payload", func(t *testing.T) {
		r := &powerShellRunner{stdout: `{"Name":"Spooler","DisplayName":"Print Spooler","State":"Running","StartMode":"Auto"}`}
		data, err := service.New().Read(context.Background(), r, windowsFacts())
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		if got := len(data.(service.ServiceReadPayload).Services); got != 1 {
			t.Fatalf("services = %d, want 1", got)
		}
	})

	t.Run("transport failure", func(t *testing.T) {
		r := &powerShellRunner{err: errors.New("winrm unreachable")}
		if _, err := service.New().Read(context.Background(), r, windowsFacts()); err == nil || !strings.Contains(err.Error(), "winrm unreachable") {
			t.Fatalf("expected the transport error, got %v", err)
		}
	})

	t.Run("garbage output", func(t *testing.T) {
		r := &powerShellRunner{stdout: "not json"}
		if _, err := service.New().Read(context.Background(), r, windowsFacts()); err == nil {
			t.Fatal("expected a parse error")
		}
	})
}

func TestServicePlugin_WindowsProbe(t *testing.T) {
	p := service.New()

	r := &powerShellRunner{stdout: "42\n"}
	det, err := p.Probe(context.Background(), r, windowsFacts())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !det.Detected || det.Status != "ONLINE" || !strings.Contains(det.Details, "42") {
		t.Fatalf("unexpected detection: %+v", det)
	}

	failing := &powerShellRunner{err: errors.New("access denied")}
	det, err = p.Probe(context.Background(), failing, windowsFacts())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" || !strings.Contains(det.Error, "access denied") {
		t.Fatalf("unexpected detection: %+v", det)
	}
}

func TestServicePlugin_WindowsCompile(t *testing.T) {
	p := service.New()
	h := windowsFacts()

	tests := []struct {
		name       string
		action     string
		opts       map[string]any
		wantModule string
		wantParams map[string]any
		wantErr    string
	}{
		{
			name:       "start",
			action:     "start",
			opts:       map[string]any{"name": "Spooler"},
			wantModule: "ansible.windows.win_service",
			wantParams: map[string]any{"name": "Spooler", "state": "started"},
		},
		{
			name:       "stop with dependents",
			action:     "stop",
			opts:       map[string]any{"name": "Spooler", "force_dependent_services": true},
			wantModule: "ansible.windows.win_service",
			wantParams: map[string]any{"name": "Spooler", "state": "stopped", "force_dependent_services": true},
		},
		{
			name:       "restart",
			action:     "restart",
			opts:       map[string]any{"service": "Spooler"},
			wantModule: "ansible.windows.win_service",
			wantParams: map[string]any{"name": "Spooler", "state": "restarted"},
		},
		{
			name:       "enable",
			action:     "enable",
			opts:       map[string]any{"name": "Spooler"},
			wantModule: "ansible.windows.win_service",
			wantParams: map[string]any{"name": "Spooler", "start_mode": "auto"},
		},
		{
			name:       "disable",
			action:     "disable",
			opts:       map[string]any{"name": "Spooler"},
			wantModule: "ansible.windows.win_service",
			wantParams: map[string]any{"name": "Spooler", "start_mode": "disabled"},
		},
		{
			name:       "reboot",
			action:     "reboot",
			opts:       map[string]any{"timeout": 120, "msg": "maintenance"},
			wantModule: "ansible.windows.win_reboot",
			wantParams: map[string]any{"reboot_timeout": 120, "msg": "maintenance"},
		},
		{
			name:    "daemon reload is systemd only",
			action:  "daemon-reload",
			wantErr: "not supported on Windows",
		},
		{
			name:    "drop-in is systemd only",
			action:  "write-dropin",
			wantErr: "not supported on Windows",
		},
		{
			name:    "missing name",
			action:  "start",
			wantErr: "service name is required",
		},
		{
			name:    "unknown action",
			action:  "explode",
			opts:    map[string]any{"name": "Spooler"},
			wantErr: "unsupported Windows service action",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec, err := p.Compile(h, tt.action, tt.opts)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Compile: %v", err)
			}
			if len(spec.Steps) != 1 {
				t.Fatalf("steps = %+v", spec.Steps)
			}
			step := spec.Steps[0]
			if step.Module != tt.wantModule {
				t.Fatalf("module = %q, want %q", step.Module, tt.wantModule)
			}
			for k, v := range tt.wantParams {
				if step.Params[k] != v {
					t.Fatalf("param %q = %v, want %v (all: %+v)", k, step.Params[k], v, step.Params)
				}
			}
			if _, hasBecome := step.Params["become"]; hasBecome || step.Become != nil {
				t.Fatalf("Windows tasks must not request POSIX become: %+v", step)
			}
		})
	}
}

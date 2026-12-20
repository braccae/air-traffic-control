package hyperv

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/winshell"
)

func windowsFacts() plugin.HostFacts {
	return plugin.HostFacts{
		NodeID:           "win-1",
		OSFamily:         "windows",
		HostRoute:        "10.20.0.4",
		ActiveConnection: "connection/winrm",
	}
}

// fakeRunner is an offline plugin.Runner + winshell.PowerShellRunner.
type fakeRunner struct {
	scripts []string
	result  winshell.Result
	err     error
}

func (f *fakeRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	f.scripts = append(f.scripts, cmd)
	return f.result.Stdout, f.err
}

func (f *fakeRunner) RunPowerShell(_ context.Context, script string) (winshell.Result, error) {
	f.scripts = append(f.scripts, script)
	return f.result, f.err
}

func TestCompatible(t *testing.T) {
	p := New()
	if !p.Compatible(plugin.HostFacts{OSFamily: "windows"}) {
		t.Fatal("expected windows hosts to be compatible")
	}
	for _, family := range []string{"linux", "router_switch", ""} {
		if p.Compatible(plugin.HostFacts{OSFamily: family}) {
			t.Fatalf("expected %q to be incompatible", family)
		}
	}
}

func TestRead(t *testing.T) {
	envelope := `{"vmmsStatus":"Running","vms":[
	  {"name":"DC01","id":"9f0d","state":"Running","generation":2,"version":"10.0","vcpus":4,"memoryAssignedBytes":8589934592,"uptimeSeconds":3600},
	  {"name":"WEB01","id":"1a2b","state":"Off","generation":1,"version":"9.0","vcpus":2,"memoryAssignedBytes":0,"uptimeSeconds":0}
	]}`

	t.Run("two vms", func(t *testing.T) {
		r := &fakeRunner{result: winshell.Result{Stdout: envelope}}
		data, err := New().Read(context.Background(), r, windowsFacts())
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		payload := data.(map[string]any)
		if payload["serviceStatus"] != "active" || payload["hasHyperv"] != true {
			t.Fatalf("unexpected envelope: %+v", payload)
		}
		vms, ok := payload["vms"].([]vmItem)
		if !ok || len(vms) != 2 {
			t.Fatalf("vms = %+v", payload["vms"])
		}
		if vms[0].Name != "DC01" || vms[0].Status != "RUNNING" || vms[0].VCPUs != 4 || vms[0].RamGiB != 8 {
			t.Fatalf("unexpected first vm: %+v", vms[0])
		}
		if vms[1].Status != "STOPPED" || vms[1].RamGiB != 0 {
			t.Fatalf("unexpected second vm: %+v", vms[1])
		}
		if len(r.scripts) != 1 || !strings.Contains(r.scripts[0], "Get-VM") {
			t.Fatalf("expected a Get-VM query, got %+v", r.scripts)
		}
	})

	t.Run("empty host", func(t *testing.T) {
		r := &fakeRunner{result: winshell.Result{Stdout: `{"vmmsStatus":"Stopped","vms":[]}`}}
		data, err := New().Read(context.Background(), r, windowsFacts())
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		payload := data.(map[string]any)
		if payload["serviceStatus"] != "inactive" || payload["hasHyperv"] != true {
			t.Fatalf("unexpected envelope: %+v", payload)
		}
		if got := len(payload["vms"].([]vmItem)); got != 0 {
			t.Fatalf("vms = %d, want 0", got)
		}
	})

	t.Run("hyper-v role missing", func(t *testing.T) {
		r := &fakeRunner{result: winshell.Result{Stdout: `{"vmmsStatus":"Missing","vms":[]}`}}
		data, err := New().Read(context.Background(), r, windowsFacts())
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		if data.(map[string]any)["hasHyperv"] != false {
			t.Fatalf("expected hasHyperv=false: %+v", data)
		}
	})

	t.Run("transport error", func(t *testing.T) {
		r := &fakeRunner{err: errors.New("winrm timeout")}
		if _, err := New().Read(context.Background(), r, windowsFacts()); err == nil || !strings.Contains(err.Error(), "winrm timeout") {
			t.Fatalf("expected the transport error, got %v", err)
		}
	})

	t.Run("garbage output", func(t *testing.T) {
		r := &fakeRunner{result: winshell.Result{Stdout: "not json"}}
		if _, err := New().Read(context.Background(), r, windowsFacts()); err == nil {
			t.Fatal("expected a parse error")
		}
	})

	t.Run("nil runner", func(t *testing.T) {
		if _, err := New().Read(context.Background(), nil, windowsFacts()); err == nil {
			t.Fatal("expected a nil runner error")
		}
	})
}

func TestProbe(t *testing.T) {
	r := &fakeRunner{result: winshell.Result{Stdout: "3\n"}}
	det, err := New().Probe(context.Background(), r, windowsFacts())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !det.Detected || det.Status != "3 VM(s)" {
		t.Fatalf("unexpected detection: %+v", det)
	}

	failing := &fakeRunner{err: errors.New("module missing")}
	det, err = New().Probe(context.Background(), failing, windowsFacts())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" || !strings.Contains(det.Error, "module missing") {
		t.Fatalf("unexpected detection: %+v", det)
	}
}

func TestCompile(t *testing.T) {
	p := New()
	h := windowsFacts()

	tests := []struct {
		name      string
		action    string
		opts      map[string]any
		wantState string
		wantForce bool
		wantErr   string
	}{
		{name: "start", action: "start", opts: map[string]any{"name": "DC01"}, wantState: "running"},
		{name: "shutdown", action: "shutdown", opts: map[string]any{"name": "DC01"}, wantState: "stopped"},
		{name: "stop alias", action: "stop", opts: map[string]any{"name": "DC01"}, wantState: "stopped"},
		{name: "destroy forces", action: "destroy", opts: map[string]any{"name": "DC01"}, wantState: "stopped", wantForce: true},
		{name: "reboot", action: "reboot", opts: map[string]any{"name": "DC01"}, wantState: "restarted"},
		{name: "reset forces", action: "reset", opts: map[string]any{"name": "DC01"}, wantState: "restarted", wantForce: true},
		{name: "suspend", action: "suspend", opts: map[string]any{"name": "DC01"}, wantState: "paused"},
		{name: "resume", action: "resume", opts: map[string]any{"name": "DC01"}, wantState: "running"},
		{name: "save", action: "save", opts: map[string]any{"name": "DC01"}, wantState: "saved"},
		{name: "explicit force", action: "shutdown", opts: map[string]any{"name": "DC01", "force": true}, wantState: "stopped", wantForce: true},
		{name: "vmid alias", action: "start", opts: map[string]any{"vmid": "DC01"}, wantState: "running"},
		{name: "missing name", action: "start", wantErr: "name"},
		{name: "unknown action", action: "explode", opts: map[string]any{"name": "DC01"}, wantErr: "unsupported Hyper-V action"},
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
			if step.Module != "microsoft.hyperv.hv_vm_state" {
				t.Fatalf("module = %q", step.Module)
			}
			if step.Params["state"] != tt.wantState {
				t.Fatalf("state = %v, want %v", step.Params["state"], tt.wantState)
			}
			if _, hasForce := step.Params["force"]; hasForce != tt.wantForce {
				t.Fatalf("force = %v, want %v (params %+v)", hasForce, tt.wantForce, step.Params)
			}
			if _, hasBecome := step.Params["become"]; hasBecome || step.Become != nil {
				t.Fatalf("Windows tasks must not request POSIX become: %+v", step)
			}
		})
	}
}

func TestContextMenuEntries(t *testing.T) {
	p := New()
	entries := p.ContextMenuEntries(context.Background(), windowsFacts())
	if len(entries) != 6 {
		t.Fatalf("expected 6 entries, got %+v", entries)
	}
	if got := p.ContextMenuEntries(context.Background(), plugin.HostFacts{OSFamily: "linux"}); len(got) != 0 {
		t.Fatalf("expected no entries for linux, got %+v", got)
	}
}

func TestHypervStatus(t *testing.T) {
	tests := map[string]string{
		"Running": "RUNNING",
		"Off":     "STOPPED",
		"Paused":  "PAUSED",
		"Saved":   "SAVED",
		"":        "",
	}
	for in, want := range tests {
		if got := hypervStatus(in); got != want {
			t.Fatalf("hypervStatus(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMemoryGiB(t *testing.T) {
	tests := []struct {
		in   int64
		want int
	}{
		{0, 0},
		{-1, 0},
		{1, 1},
		{1 << 30, 1},
		{(1 << 30) + 1, 2},
		{8 << 30, 8},
	}
	for _, tt := range tests {
		if got := memoryGiB(tt.in); got != tt.want {
			t.Fatalf("memoryGiB(%d) = %d, want %d", tt.in, got, tt.want)
		}
	}
}

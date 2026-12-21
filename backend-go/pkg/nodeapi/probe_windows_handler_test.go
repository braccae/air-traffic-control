package nodeapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/plugin"
)

type probeFakeWinRMRunner struct {
	output string
	err    error
	run    func(ctx context.Context, cmd string) (string, error)
	script string
}

func (f *probeFakeWinRMRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	f.script = cmd
	if f.run != nil {
		return f.run(ctx, cmd)
	}
	return f.output, f.err
}

func seedProbeNode(t *testing.T, store *hostcache.Store, id, nodeType string) {
	t.Helper()
	node := NewObject()
	node.SetString("id", id)
	node.SetString("name", id)
	node.SetString("nodeType", nodeType)
	node.SetString("ip", "100.64.0.5")
	node.SetString("sshUser", "Administrator")
	if err := node.SetJSON("winrmPort", 5986); err != nil {
		t.Fatalf("SetJSON: %v", err)
	}
	seedNodeObject(t, store, node)
}

func runProbe(t *testing.T, api *API, id string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	api.handleProbeHostBound(rec, httptest.NewRequest(http.MethodPost, "/api/nodes/"+id+"/probe-host", nil), id)
	return rec
}

func probeError(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	msg, _ := body["error"].(string)
	return msg
}

func TestProbeHostWindowsSuccess(t *testing.T) {
	store := openRefreshStore(t)
	seedProbeNode(t, store, "node-win", "windows")

	runner := &probeFakeWinRMRunner{}
	var deadline time.Time
	var hasDeadline bool
	runner.run = func(ctx context.Context, _ string) (string, error) {
		deadline, hasDeadline = ctx.Deadline()
		return windowsProbeSample, nil
	}
	var facts plugin.HostFacts
	api := &API{store: store, winrmRunner: func(f plugin.HostFacts) (plugin.Runner, error) {
		facts = f
		return runner, nil
	}}

	rec := runProbe(t, api, "node-win")
	if rec.Code != http.StatusOK {
		t.Fatalf("probe = %d: %s", rec.Code, rec.Body.String())
	}
	var body boundProbeHostResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !body.Success || body.Hardware.VCPUs != 8 || body.Hardware.RamGiB != 16 || body.Node == nil {
		t.Fatalf("response = %+v", body)
	}
	if runner.script != WindowsProbeCommand() {
		t.Errorf("runner got %q, want the Windows probe command", runner.script)
	}
	if facts.OSFamily != "windows" || facts.HostRoute != "100.64.0.5" || facts.Overrides["winrm_port"] != "5986" {
		t.Errorf("facts = %+v, want the node's WinRM route and port", facts)
	}
	if remaining := time.Until(deadline); !hasDeadline || remaining <= 0 || remaining > windowsProbeTimeout {
		t.Errorf("probe deadline = %s (set=%v), want within %s", remaining, hasDeadline, windowsProbeTimeout)
	}

	rec2, found, err := store.GetHostByID("node-win")
	if err != nil || !found {
		t.Fatalf("GetHostByID: found=%v err=%v", found, err)
	}
	stored, err := ParseObject(rec2.NodeJSON)
	if err != nil {
		t.Fatalf("ParseObject: %v", err)
	}
	specsRaw, _ := stored.Get("specs")
	specs, err := ParseObject(specsRaw)
	if err != nil {
		t.Fatalf("parse specs: %v", err)
	}
	if cpu, _ := specs.GetString("cpu"); cpu == "" {
		t.Error("stored specs lost the CPU")
	}
	if sb, _ := specs.GetString("secureBoot"); sb != "Enabled" {
		t.Errorf("stored secureBoot = %q, want Enabled", sb)
	}
}

func TestProbeHostWindowsErrors(t *testing.T) {
	cases := []struct {
		name    string
		factory WinRMRunnerFactory
		want    string
	}{
		{"factory missing", nil, "winrm runner factory is not configured"},
		{"factory error", func(plugin.HostFacts) (plugin.Runner, error) {
			return nil, errors.New("no WinRM credential for 100.64.0.5")
		}, "no WinRM credential for 100.64.0.5"},
		{"factory empty error", func(plugin.HostFacts) (plugin.Runner, error) {
			return nil, errors.New("")
		}, "WinRM runner for node node-win could not be created"},
		{"nil runner", func(plugin.HostFacts) (plugin.Runner, error) {
			return nil, nil
		}, "WinRM runner for node node-win is not configured"},
		{"runner error", func(plugin.HostFacts) (plugin.Runner, error) {
			return &probeFakeWinRMRunner{err: errors.New("winrm command failed: connection refused")}, nil
		}, "winrm command failed: connection refused"},
		{"runner empty error", func(plugin.HostFacts) (plugin.Runner, error) {
			return &probeFakeWinRMRunner{err: errors.New("")}, nil
		}, "Failed to probe hardware on node node-win"},
		{"parse error", func(plugin.HostFacts) (plugin.Runner, error) {
			return &probeFakeWinRMRunner{output: "not json"}, nil
		}, "no JSON object"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := openRefreshStore(t)
			seedProbeNode(t, store, "node-win", "windows")
			rec := runProbe(t, &API{store: store, winrmRunner: tc.factory}, "node-win")
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("status = %d, want 502", rec.Code)
			}
			if got := probeError(t, rec); !strings.Contains(got, tc.want) {
				t.Fatalf("error = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestProbeHostLinuxKeepsSSHPath(t *testing.T) {
	store := openRefreshStore(t)
	seedProbeNode(t, store, "node-linux", "linux")
	called := false
	api := &API{
		store: store,
		runner: &stubRunner{runFn: func(context.Context, *Object, string, time.Duration) (string, error) {
			return "===ARCH===\nx86_64", nil
		}},
		winrmRunner: func(plugin.HostFacts) (plugin.Runner, error) {
			called = true
			return nil, errors.New("must not be called")
		},
	}
	if rec := runProbe(t, api, "node-linux"); rec.Code != http.StatusOK {
		t.Fatalf("linux probe = %d: %s", rec.Code, rec.Body.String())
	}
	if called {
		t.Fatal("the WinRM runner factory was called for a linux node")
	}
}

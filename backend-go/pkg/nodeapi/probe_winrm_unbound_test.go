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

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/connection/winrm"
)

func runUnboundProbe(t *testing.T, api *API, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	api.handleProbeHostUnbound(rec, httptest.NewRequest(http.MethodPost, "/api/nodes/probe-host", strings.NewReader(body)))
	return rec
}

func decodeUnboundProbe(t *testing.T, rec *httptest.ResponseRecorder) probeHostResponse {
	t.Helper()
	var resp probeHostResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode probe response %q: %v", rec.Body.String(), err)
	}
	return resp
}

func TestProbeHostUnboundWindowsAdHoc(t *testing.T) {
	store := openRefreshStore(t)
	runner := &probeFakeWinRMRunner{output: windowsProbeSample}
	var facts plugin.HostFacts
	sshCalled := false
	api := &API{
		store: store,
		now:   fixedNow,
		runner: &stubRunner{runFn: func(context.Context, *Object, string, time.Duration) (string, error) {
			sshCalled = true
			return "", errors.New("SSH must not run for a Windows target")
		}},
		winrmRunner: func(f plugin.HostFacts) (plugin.Runner, error) {
			facts = f
			return runner, nil
		},
	}

	body := `{"host":"win-adhoc.example","port":5986,"sshUser":"Administrator","authMethod":"ntlm","vaultSecretId":"win-secret","nodeType":"windows","https":true}`
	rec := runUnboundProbe(t, api, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("probe = %d: %s", rec.Code, rec.Body.String())
	}
	resp := decodeUnboundProbe(t, rec)
	if !resp.Success || resp.Hardware.VCPUs != 8 || resp.Hardware.RamGiB != 16 {
		t.Fatalf("response = %+v", resp)
	}
	if resp.RawOutput != windowsProbeSample {
		t.Errorf("raw output = %q, want the host's real output", resp.RawOutput)
	}
	if sshCalled {
		t.Fatal("the SSH runner ran for a Windows target")
	}
	if runner.script != WindowsProbeCommand() {
		t.Errorf("runner got %q, want the Windows probe command", runner.script)
	}
	if facts.OSFamily != "windows" || facts.HostRoute != "win-adhoc.example" {
		t.Errorf("facts = %+v, want Windows on the requested host", facts)
	}
	wantOverrides := map[string]string{
		winrm.OverrideUser:        "Administrator",
		winrm.OverrideWinRMPort:   "5986",
		winrm.OverrideWinRMHTTPS:  "true",
		"authMethod":              "ntlm",
		winrm.OverrideVaultSecret: "win-secret",
		"port":                    "5986",
		"connection_protocol":     "winrm",
	}
	for key, want := range wantOverrides {
		if got := facts.Overrides[key]; got != want {
			t.Errorf("override %s = %q, want %q", key, got, want)
		}
	}

	// The unbound probe persists nothing.
	hosts, err := store.GetAllHosts()
	if err != nil {
		t.Fatalf("GetAllHosts: %v", err)
	}
	if len(hosts) != 0 {
		t.Fatalf("unbound probe wrote %d hosts, want none", len(hosts))
	}
}

func TestProbeHostUnboundWindowsSavedNodeKeepsStoredHTTPS(t *testing.T) {
	store := openRefreshStore(t)
	node := NewObject()
	node.SetString("id", "node-win")
	node.SetString("name", "win-saved")
	node.SetString("nodeType", "windows")
	node.SetString("ip", "100.64.0.5")
	node.SetString("sshUser", "Administrator")
	node.SetString("vaultSecretId", "stored-secret")
	if err := node.SetJSON("winrmPort", 5986); err != nil {
		t.Fatalf("SetJSON: %v", err)
	}
	seedNodeObject(t, store, node)

	var facts plugin.HostFacts
	api := &API{
		store: store,
		winrmRunner: func(f plugin.HostFacts) (plugin.Runner, error) {
			facts = f
			return &probeFakeWinRMRunner{output: windowsProbeSample}, nil
		},
	}

	// No https field: the pointer is nil, so the plugin keeps inferring from
	// the stored port instead of an override.
	rec := runUnboundProbe(t, api, `{"host":"win-saved"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("probe = %d: %s", rec.Code, rec.Body.String())
	}
	if facts.OSFamily != "windows" || facts.HostRoute != "100.64.0.5" {
		t.Errorf("facts = %+v, want the stored Windows node", facts)
	}
	if got := facts.Overrides[winrm.OverrideWinRMPort]; got != "5986" {
		t.Errorf("winrm_port = %q, want the stored 5986", got)
	}
	if got := facts.Overrides[winrm.OverrideVaultSecret]; got != "stored-secret" {
		t.Errorf("vaultSecretId = %q, want the stored secret", got)
	}
	if got, ok := facts.Overrides[winrm.OverrideWinRMHTTPS]; ok {
		t.Errorf("winrm_https = %q, want no override when https is absent", got)
	}
}

func TestProbeHostUnboundWindowsExplicitHTTPSFalse(t *testing.T) {
	store := openRefreshStore(t)
	seedProbeNode(t, store, "node-win", "windows")

	var facts plugin.HostFacts
	api := &API{
		store: store,
		winrmRunner: func(f plugin.HostFacts) (plugin.Runner, error) {
			facts = f
			return &probeFakeWinRMRunner{output: windowsProbeSample}, nil
		},
	}

	rec := runUnboundProbe(t, api, `{"host":"node-win","https":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("probe = %d: %s", rec.Code, rec.Body.String())
	}
	if got := facts.Overrides[winrm.OverrideWinRMHTTPS]; got != "false" {
		t.Errorf("winrm_https = %q, want explicit false", got)
	}
}

func TestProbeHostUnboundLinuxKeepsSSHPath(t *testing.T) {
	store := openRefreshStore(t)
	sshCalled := false
	winrmCalled := false
	var probed *Object
	api := &API{
		store: store,
		now:   fixedNow,
		runner: &stubRunner{runFn: func(_ context.Context, node *Object, _ string, _ time.Duration) (string, error) {
			sshCalled = true
			probed = node
			return "===ARCH===\nx86_64", nil
		}},
		winrmRunner: func(plugin.HostFacts) (plugin.Runner, error) {
			winrmCalled = true
			return nil, errors.New("must not be called")
		},
	}

	// nodeType absent means linux: today's behavior must stay byte-identical.
	rec := runUnboundProbe(t, api, `{"host":"10.1.2.3"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("linux probe = %d: %s", rec.Code, rec.Body.String())
	}
	if !sshCalled {
		t.Fatal("the SSH runner was not called for a linux target")
	}
	if winrmCalled {
		t.Fatal("the WinRM runner factory was called for a linux target")
	}
	if nodeType, _ := probed.GetString("nodeType"); nodeType != "linux" {
		t.Errorf("probed node type = %q, want linux", nodeType)
	}
}

func TestProbeHostUnboundWindowsErrors(t *testing.T) {
	cases := []struct {
		name    string
		factory WinRMRunnerFactory
		want    string
	}{
		{"factory missing", nil, "winrm runner factory is not configured"},
		{"factory error", func(plugin.HostFacts) (plugin.Runner, error) {
			return nil, errors.New("no WinRM credential for node-win")
		}, "no WinRM credential for node-win"},
		{"factory empty error", func(plugin.HostFacts) (plugin.Runner, error) {
			return nil, errors.New("")
		}, "WinRM runner for node-win could not be created"},
		{"nil runner", func(plugin.HostFacts) (plugin.Runner, error) {
			return nil, nil
		}, "WinRM runner for node-win is not configured"},
		{"runner error", func(plugin.HostFacts) (plugin.Runner, error) {
			return &probeFakeWinRMRunner{err: errors.New("winrm command failed: connection refused")}, nil
		}, "winrm command failed: connection refused"},
		{"parse error", func(plugin.HostFacts) (plugin.Runner, error) {
			return &probeFakeWinRMRunner{output: "not json"}, nil
		}, "Failed to parse hardware probe output from node-win"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := openRefreshStore(t)
			seedProbeNode(t, store, "node-win", "windows")
			rec := runUnboundProbe(t, &API{store: store, winrmRunner: tc.factory}, `{"host":"node-win"}`)
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("status = %d, want 502", rec.Code)
			}
			if got := probeError(t, rec); !strings.Contains(got, tc.want) {
				t.Fatalf("error = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestProbeHostUnboundWindowsPartialOutput(t *testing.T) {
	store := openRefreshStore(t)
	seedProbeNode(t, store, "node-win", "windows")
	api := &API{
		store: store,
		winrmRunner: func(plugin.HostFacts) (plugin.Runner, error) {
			return &probeFakeWinRMRunner{output: `{"cpu":"Only CPU"}`}, nil
		},
	}

	rec := runUnboundProbe(t, api, `{"host":"node-win"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("partial probe = %d: %s", rec.Code, rec.Body.String())
	}
	resp := decodeUnboundProbe(t, rec)
	if !resp.Success || resp.Hardware.CPU != "Only CPU" {
		t.Fatalf("response = %+v", resp)
	}
	if resp.Hardware.VCPUs != 0 || resp.Hardware.RamGiB != 0 ||
		resp.Hardware.Motherboard != "" || resp.Hardware.BIOS != "" ||
		resp.Hardware.OSDescription != "" || resp.Hardware.SecureBoot != "" {
		t.Errorf("hardware = %+v, want missing fields left empty", resp.Hardware)
	}
	if resp.Hardware.IOMMU != "Unknown" {
		t.Errorf("iommu = %q, want the honest Unknown constant", resp.Hardware.IOMMU)
	}
}

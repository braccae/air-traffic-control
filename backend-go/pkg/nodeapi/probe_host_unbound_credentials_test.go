package nodeapi

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/connection/winrm"
)

// recordingWinRMProbeAPI returns an API whose WinRM factory records the host
// facts it is handed and answers with the sample hardware, so a test can assert
// exactly which credential overrides the unbound probe resolved.
func recordingWinRMProbeAPI(store *hostcache.Store) (*API, *plugin.HostFacts) {
	facts := &plugin.HostFacts{}
	return &API{
		store: store,
		now:   fixedNow,
		winrmRunner: func(f plugin.HostFacts) (plugin.Runner, error) {
			*facts = f
			return &probeFakeWinRMRunner{output: windowsProbeSample}, nil
		},
	}, facts
}

// TestProbeHostUnboundWindowsAdHocPasswordEnv covers the acceptance body: an
// unregistered Windows host gets the request's password env and WinRM port.
func TestProbeHostUnboundWindowsAdHocPasswordEnv(t *testing.T) {
	store := openRefreshStore(t)
	api, facts := recordingWinRMProbeAPI(store)

	rec := runUnboundProbe(t, api, `{"host":"10.8.10.241","nodeType":"windows","port":5985,"passwordEnv":"ATC_WIN_PASSWORD"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("probe = %d: %s", rec.Code, rec.Body.String())
	}
	if facts.OSFamily != "windows" {
		t.Errorf("OSFamily = %q, want windows", facts.OSFamily)
	}
	if got := facts.Overrides[winrm.OverridePasswordEnv]; got != "ATC_WIN_PASSWORD" {
		t.Errorf("password_env = %q, want ATC_WIN_PASSWORD", got)
	}
	if got := facts.Overrides[winrm.OverrideWinRMPort]; got != "5985" {
		t.Errorf("winrm_port = %q, want the requested 5985", got)
	}
}

// TestProbeHostUnboundPasswordEnvKeepsHTTPS asserts both request overrides
// land together instead of one replacing the other.
func TestProbeHostUnboundPasswordEnvKeepsHTTPS(t *testing.T) {
	store := openRefreshStore(t)
	api, facts := recordingWinRMProbeAPI(store)

	rec := runUnboundProbe(t, api, `{"host":"10.8.10.241","nodeType":"windows","port":5986,"passwordEnv":"ATC_WIN_PASSWORD","https":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("probe = %d: %s", rec.Code, rec.Body.String())
	}
	if got := facts.Overrides[winrm.OverrideWinRMHTTPS]; got != "true" {
		t.Errorf("winrm_https = %q, want true", got)
	}
	if got := facts.Overrides[winrm.OverridePasswordEnv]; got != "ATC_WIN_PASSWORD" {
		t.Errorf("password_env = %q, want ATC_WIN_PASSWORD", got)
	}
}

// TestProbeHostUnboundSavedNodeMergesPasswordEnvWithoutWriting asserts the
// request credential is merged beside a saved node's own overrides and that the
// stored record is untouched afterwards.
func TestProbeHostUnboundSavedNodeMergesPasswordEnvWithoutWriting(t *testing.T) {
	store := openRefreshStore(t)
	node := NewObject()
	node.SetString("id", "node-win-saved")
	node.SetString("name", "win-saved")
	node.SetString("nodeType", "windows")
	node.SetString("ip", "10.8.10.241")
	node.SetString("sshUser", "Administrator")
	if err := node.SetJSON("winrmPort", 5985); err != nil {
		t.Fatalf("SetJSON winrmPort: %v", err)
	}
	if err := node.SetJSON("pluginOverrides", map[string]any{"winrm_transport": "ntlm"}); err != nil {
		t.Fatalf("SetJSON pluginOverrides: %v", err)
	}
	seedNodeObject(t, store, node)
	before, found, err := store.GetHostByID("node-win-saved")
	if err != nil || !found {
		t.Fatalf("GetHostByID before: found=%v err=%v", found, err)
	}

	api, facts := recordingWinRMProbeAPI(store)
	rec := runUnboundProbe(t, api, `{"host":"win-saved","passwordEnv":"ATC_WIN_PASSWORD"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("probe = %d: %s", rec.Code, rec.Body.String())
	}
	if got := facts.Overrides["winrm_transport"]; got != "ntlm" {
		t.Errorf("winrm_transport = %q, want the saved ntlm to survive", got)
	}
	if got := facts.Overrides[winrm.OverridePasswordEnv]; got != "ATC_WIN_PASSWORD" {
		t.Errorf("password_env = %q, want ATC_WIN_PASSWORD", got)
	}

	after, found, err := store.GetHostByID("node-win-saved")
	if err != nil || !found {
		t.Fatalf("GetHostByID after: found=%v err=%v", found, err)
	}
	if string(before.NodeJSON) != string(after.NodeJSON) {
		t.Errorf("stored node changed:\nbefore %s\nafter  %s", before.NodeJSON, after.NodeJSON)
	}
}

// TestProbeHostUnboundRequestPasswordEnvWinsOverSaved asserts request
// precedence and that a whitespace-only value changes nothing.
func TestProbeHostUnboundRequestPasswordEnvWinsOverSaved(t *testing.T) {
	store := openRefreshStore(t)
	node := NewObject()
	node.SetString("id", "node-win-env")
	node.SetString("name", "win-env")
	node.SetString("nodeType", "windows")
	node.SetString("ip", "10.8.10.242")
	if err := node.SetJSON("pluginOverrides", map[string]any{"password_env": "SAVED_VAR"}); err != nil {
		t.Fatalf("SetJSON pluginOverrides: %v", err)
	}
	seedNodeObject(t, store, node)

	api, facts := recordingWinRMProbeAPI(store)
	if rec := runUnboundProbe(t, api, `{"host":"win-env","passwordEnv":"REQUEST_VAR"}`); rec.Code != http.StatusOK {
		t.Fatalf("probe = %d: %s", rec.Code, rec.Body.String())
	}
	if got := facts.Overrides[winrm.OverridePasswordEnv]; got != "REQUEST_VAR" {
		t.Errorf("password_env = %q, want the request value REQUEST_VAR", got)
	}

	if rec := runUnboundProbe(t, api, `{"host":"win-env","passwordEnv":"   "}`); rec.Code != http.StatusOK {
		t.Fatalf("whitespace probe = %d: %s", rec.Code, rec.Body.String())
	}
	if got := facts.Overrides[winrm.OverridePasswordEnv]; got != "SAVED_VAR" {
		t.Errorf("password_env = %q, want the saved SAVED_VAR", got)
	}
}

// TestProbeHostUnboundEmptyPasswordEnvAddsNoOverride asserts an absent, empty
// or whitespace-only request field grows no password_env key.
func TestProbeHostUnboundEmptyPasswordEnvAddsNoOverride(t *testing.T) {
	cases := map[string]string{
		"absent":     `{"host":"10.8.10.243","nodeType":"windows"}`,
		"empty":      `{"host":"10.8.10.243","nodeType":"windows","passwordEnv":""}`,
		"whitespace": `{"host":"10.8.10.243","nodeType":"windows","passwordEnv":"   "}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			store := openRefreshStore(t)
			api, facts := recordingWinRMProbeAPI(store)
			if rec := runUnboundProbe(t, api, body); rec.Code != http.StatusOK {
				t.Fatalf("probe = %d: %s", rec.Code, rec.Body.String())
			}
			if got, ok := facts.Overrides[winrm.OverridePasswordEnv]; ok {
				t.Fatalf("password_env = %q, want no override", got)
			}
		})
	}
}

// TestProbeHostUnboundLinuxIgnoresPasswordEnv asserts a non-Windows target
// stays on the SSH path and never grows a WinRM credential override.
func TestProbeHostUnboundLinuxIgnoresPasswordEnv(t *testing.T) {
	store := openRefreshStore(t)
	winrmCalled := false
	var probed *Object
	api := &API{
		store: store,
		now:   fixedNow,
		runner: &stubRunner{runFn: func(_ context.Context, node *Object, _ string, _ time.Duration) (string, error) {
			probed = node
			return "===ARCH===\nx86_64", nil
		}},
		winrmRunner: func(plugin.HostFacts) (plugin.Runner, error) {
			winrmCalled = true
			return nil, errors.New("must not be called")
		},
	}

	if rec := runUnboundProbe(t, api, `{"host":"10.8.10.244","passwordEnv":"ATC_WIN_PASSWORD"}`); rec.Code != http.StatusOK {
		t.Fatalf("linux probe = %d: %s", rec.Code, rec.Body.String())
	}
	if winrmCalled {
		t.Fatal("the WinRM runner factory was called for a linux target")
	}
	if probed == nil {
		t.Fatal("the SSH runner never saw the probed node")
	}
	if raw, ok := probed.Get("pluginOverrides"); ok {
		t.Fatalf("linux probe node grew pluginOverrides: %s", raw)
	}
}

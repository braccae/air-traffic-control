package tailscale

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// TestListDevicesPropagatesAPIError covers the transport failure branch: a
// non-2xx control response must surface instead of being decoded as devices.
func TestListDevicesPropagatesAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"devices unavailable"}`, http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	c := &tailscaleAPIClient{tailnet: "-", baseURL: srv.URL, http: srv.Client()}
	if _, err := c.listDevices(context.Background()); err == nil {
		t.Fatal("listDevices succeeded on a non-2xx response")
	}
}

// TestCleanupStaleDevicesPropagatesListError covers the early return before any
// device policy runs: a failing device list must not be mistaken for "empty".
func TestCleanupStaleDevicesPropagatesListError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"devices unavailable"}`, http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	c := &tailscaleAPIClient{tailnet: "-", baseURL: srv.URL, http: srv.Client()}
	result, err := cleanupStaleDevices(context.Background(), c, "atc", "n1", "atc")
	if err == nil {
		t.Fatal("cleanupStaleDevices succeeded although the device list failed")
	}
	if result.Requested != "atc" || result.CurrentNodeID != "n1" {
		t.Fatalf("result identity = %+v, want it populated before the failure", result)
	}
}

// TestCleanupDevicesFallsBackToConfiguredHostname covers the fallback used when
// the live node does not report a requested hostname: the configured hostname
// (empty here) is used instead of leaving the field unset.
func TestCleanupDevicesFallsBackToConfiguredHostname(t *testing.T) {
	fakeTailscaleCLI(t, `printf '%s\n' '{"Self":{"ID":"n1","HostName":"","DNSName":"","Online":true},"BackendState":"Running","Peer":{}}'`)
	p := hostSocketPlugin(t)
	// No configured hostname either: SelfStatus keeps RequestedHostname empty
	// and CleanupDevices must take the fallback branch.
	p.hostname = ""

	store := plugin.GlobalSettingsStore()
	if store == nil {
		t.Fatal("no global settings store")
	}
	if err := store.Save(SettingsPageID, map[string]any{
		FieldAPIKey:  "test-key",
		FieldTailnet: "-",
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"devices":[]}`))
	}))
	defer srv.Close()
	orig := tailscaleAPIBaseURL
	tailscaleAPIBaseURL = srv.URL
	t.Cleanup(func() { tailscaleAPIBaseURL = orig })

	result, err := p.CleanupDevices(context.Background())
	if err != nil {
		t.Fatalf("CleanupDevices: %v", err)
	}
	if result.Requested != "" {
		t.Fatalf("Requested = %q, want the empty configured hostname", result.Requested)
	}
	if result.CurrentNodeID != "n1" {
		t.Fatalf("CurrentNodeID = %q", result.CurrentNodeID)
	}
	if result.Message != "no stale devices found; nothing changed" {
		t.Fatalf("Message = %q", result.Message)
	}
}

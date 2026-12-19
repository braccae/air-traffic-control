package proxmox_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestProxmox_ProbeUnconfigured(t *testing.T) {
	p, _ := plugin.Get("vm/proxmox")
	det, err := p.Probe(context.Background(), nil, plugin.HostFacts{NodeID: "n"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if det.Detected || det.Status != "UNCONFIGURED" || det.Error == "" {
		t.Errorf("expected an UNCONFIGURED detection, got %+v", det)
	}
}

func TestProxmox_ProbeSSHFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "api down", http.StatusBadGateway)
	}))
	defer srv.Close()

	p, _ := plugin.Get("vm/proxmox")
	facts := plugin.HostFacts{
		NodeID:    "n",
		HostRoute: srv.URL,
		Overrides: map[string]string{"proxmox_api_host": srv.URL},
	}

	t.Run("json version", func(t *testing.T) {
		runner := &fakeRunner{responses: map[string]string{
			"pvesh get /version": `{"version":"8.2.4","release":"8.2"}`,
		}}
		det, err := p.Probe(context.Background(), runner, facts)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !det.Detected || !strings.Contains(det.Status, "8.2.4") || !strings.Contains(det.Status, "via SSH") {
			t.Errorf("expected an SSH-detected PVE, got %+v", det)
		}
		if !strings.Contains(det.Details, "SSH/pvesh fallback") {
			t.Errorf("details should explain the fallback, got %q", det.Details)
		}
	})

	t.Run("fallback fails", func(t *testing.T) {
		runner := &fakeRunner{responses: map[string]string{}}
		det, err := p.Probe(context.Background(), runner, facts)
		if err != nil {
			t.Fatalf("probe must not hard-error, got %v", err)
		}
		if det.Detected || det.Status != "UNREACHABLE" || det.Error == "" {
			t.Errorf("expected UNREACHABLE when the fallback fails, got %+v", det)
		}
	})
}

func TestProxmox_ProbeWithoutNodes(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api2/json/version", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"version": "8.2.4", "release": "8.2"}})
	})
	mux.HandleFunc("/api2/json/nodes", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": nil})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	p, _ := plugin.Get("vm/proxmox")
	facts := plugin.HostFacts{NodeID: "n", HostRoute: srv.URL, Overrides: map[string]string{
		"proxmox_api_host":         srv.URL,
		"proxmox_api_token_id":     "atc",
		"proxmox_api_token_secret": testTokenSecret,
	}}
	det, err := p.Probe(context.Background(), nil, facts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !det.Detected || strings.Contains(det.Status, "node(s)") {
		t.Errorf("empty node list must not add a node count, got %+v", det)
	}
}

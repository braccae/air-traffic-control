package main

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/tailscale"
	tsconn "air-traffic-control/backend/plugins/connection/tailscale"
)

// tsMuxStub is the minimal plugin.Plugin used to stand in for the real
// connection/tailscale plugin in front of newServerMux's tailnet handlers.
// Optional handler interfaces are added by the embedding stubs below.
type tsMuxStub struct{}

func (tsMuxStub) Meta() plugin.Meta {
	return plugin.Meta{ID: tsconn.SettingsPageID, Kind: plugin.KindConnection, Name: "tailscale-mux-stub"}
}

func (tsMuxStub) Compatible(plugin.HostFacts) bool { return true }

func (tsMuxStub) Requirements() plugin.Requirements { return plugin.Requirements{} }

func (tsMuxStub) Probe(context.Context, plugin.Runner, plugin.HostFacts) (plugin.Detection, error) {
	return plugin.Detection{}, nil
}

// tsPeersStub adds the TsnetPeers interface the peers handler probes for.
type tsPeersStub struct {
	tsMuxStub
	peers []tailscale.PeerStatus
}

func (s tsPeersStub) TsnetPeers(context.Context) ([]tailscale.PeerStatus, error) {
	return s.peers, nil
}

// tsPeersSelfStub also adds SelfStatus, so the peers handler can build the
// self entry from the plugin instead of leaving it zero-valued.
type tsPeersSelfStub struct {
	tsPeersStub
	self tsconn.SelfStatus
}

func (s tsPeersSelfStub) SelfStatus(context.Context) tsconn.SelfStatus { return s.self }

// swapTailscalePlugin replaces the process-wide connection/tailscale plugin
// for the duration of the test and restores the original with t.Cleanup. A nil
// replacement removes the registration entirely. The plugin package exposes no
// removal API, so this reaches its registry map directly while holding the
// registry's own lock (the same approach pkg/rcloneapi's tests use).
func swapTailscalePlugin(t *testing.T, replacement plugin.Plugin) {
	t.Helper()
	reg := reflect.ValueOf(plugin.DefaultRegistry()).Elem()
	muField := reg.FieldByName("mu")
	pluginsField := reg.FieldByName("plugins")
	if !muField.IsValid() || !pluginsField.IsValid() {
		t.Fatalf("plugin registry layout changed: mu valid=%v, plugins valid=%v", muField.IsValid(), pluginsField.IsValid())
	}
	mu := (*sync.RWMutex)(unsafe.Pointer(muField.UnsafeAddr()))
	plugins := (*map[string]plugin.Plugin)(unsafe.Pointer(pluginsField.UnsafeAddr()))

	apply := func(p plugin.Plugin, present bool) {
		if present {
			(*plugins)[tsconn.SettingsPageID] = p
		} else {
			delete(*plugins, tsconn.SettingsPageID)
		}
	}

	mu.Lock()
	original, had := (*plugins)[tsconn.SettingsPageID]
	apply(replacement, replacement != nil)
	mu.Unlock()

	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		apply(original, had)
	})
}

// TestServerMux_TailscalePeersFromTsnetStub covers the peers handler's
// preferred tsnet branch: a plugin that reports non-nil peers and a self
// status must answer with the tsnet envelope, copying the self fields.
func TestServerMux_TailscalePeersFromTsnetStub(t *testing.T) {
	mux := newTestServerMux(t, nil, nil, "", nil)
	swapTailscalePlugin(t, tsPeersSelfStub{
		tsPeersStub: tsPeersStub{peers: []tailscale.PeerStatus{{ID: "peer-1", HostName: "peer-one", Online: true}}},
		self: tsconn.SelfStatus{
			Hostname:     "atc-self",
			DNSName:      "atc-self.example.ts.net.",
			TailscaleIPs: []string{"100.64.0.1", "fd7a:115c::1"},
			Online:       true,
		},
	})

	rec := serveTestMux(mux, http.MethodGet, "/api/tailscale/peers")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/tailscale/peers = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Success bool                   `json:"success"`
		Source  string                 `json:"source"`
		Self    tailscale.PeerStatus   `json:"self"`
		Peers   []tailscale.PeerStatus `json:"peers"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode peers response: %v", err)
	}
	if !body.Success || body.Source != "tsnet" {
		t.Fatalf("peers envelope success=%v source=%q, want true/tsnet", body.Success, body.Source)
	}
	if body.Self.HostName != "atc-self" || body.Self.DNSName != "atc-self.example.ts.net." || !body.Self.Online {
		t.Fatalf("self entry = %+v, want the stub's self status", body.Self)
	}
	if len(body.Self.TailscaleIPs) != 2 || body.Self.TailscaleIPs[0] != "100.64.0.1" {
		t.Fatalf("self addresses = %v, want the stub's addresses", body.Self.TailscaleIPs)
	}
	if len(body.Peers) != 1 || body.Peers[0].ID != "peer-1" {
		t.Fatalf("peers = %+v, want the stub's peer", body.Peers)
	}
}

// TestServerMux_TailscaleFallbackArms covers the 503 arms shared by the self,
// repair and cleanup handlers: no plugin registered at all, and a registered
// plugin that does not implement the handler's optional interface.
func TestServerMux_TailscaleFallbackArms(t *testing.T) {
	mux := newTestServerMux(t, nil, nil, "", nil)

	tests := []struct {
		name    string
		stub    plugin.Plugin // nil removes the registration
		method  string
		target  string
		wantErr string
	}{
		{
			name: "self without plugin", stub: nil,
			method: http.MethodGet, target: "/api/tailscale/self",
			wantErr: "connection/tailscale plugin is not registered",
		},
		{
			name: "self without status interface", stub: tsMuxStub{},
			method: http.MethodGet, target: "/api/tailscale/self",
			wantErr: "does not expose tsnet status",
		},
		{
			name: "repair without plugin", stub: nil,
			method: http.MethodPost, target: "/api/tailscale/repair",
			wantErr: "connection/tailscale plugin is not registered",
		},
		{
			name: "repair without repair interface", stub: tsMuxStub{},
			method: http.MethodPost, target: "/api/tailscale/repair",
			wantErr: "does not expose repair",
		},
		{
			name: "cleanup without plugin", stub: nil,
			method: http.MethodPost, target: "/api/tailscale/devices/cleanup",
			wantErr: "connection/tailscale plugin is not registered",
		},
		{
			name: "cleanup without cleanup interface", stub: tsMuxStub{},
			method: http.MethodPost, target: "/api/tailscale/devices/cleanup",
			wantErr: "does not expose device cleanup",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			swapTailscalePlugin(t, tt.stub)

			rec := serveTestMux(mux, tt.method, tt.target)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("%s %s = %d, want 503: %s", tt.method, tt.target, rec.Code, rec.Body.String())
			}
			var body map[string]any
			if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
				t.Fatalf("decode %s response: %v", tt.target, err)
			}
			if body["success"] != false {
				t.Fatalf("%s success = %v, want false", tt.target, body["success"])
			}
			if msg, _ := body["error"].(string); !strings.Contains(msg, tt.wantErr) {
				t.Fatalf("%s error = %q, want one containing %q", tt.target, msg, tt.wantErr)
			}
		})
	}
}

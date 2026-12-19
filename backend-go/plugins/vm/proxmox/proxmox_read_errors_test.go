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

// readFacts builds host facts pointing a Proxmox read at the given server with
// token auth, so no password login round-trip is needed.
func readFacts(serverURL string) plugin.HostFacts {
	return plugin.HostFacts{
		NodeID:    "node-pve",
		OSFamily:  "linux",
		HostRoute: serverURL,
		Overrides: map[string]string{
			"proxmox_api_host":         serverURL,
			"proxmox_api_user":         "root@pam",
			"proxmox_api_token_id":     "atc",
			"proxmox_api_token_secret": testTokenSecret,
		},
	}
}

// readServer serves a minimal PVE API: healthy /version and /nodes, a local
// /cluster/status entry and whatever the test registers for /cluster/resources.
func readServer(t *testing.T, resources http.HandlerFunc) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api2/json/version", func(w http.ResponseWriter, r *http.Request) {
		writeEnvelopeData(w, map[string]any{"version": "8.2.4", "release": "8.2"})
	})
	mux.HandleFunc("/api2/json/nodes", func(w http.ResponseWriter, r *http.Request) {
		writeEnvelopeData(w, []map[string]any{{"node": "pve", "status": "online"}})
	})
	mux.HandleFunc("/api2/json/cluster/status", func(w http.ResponseWriter, r *http.Request) {
		writeEnvelopeData(w, []map[string]any{
			{"type": "cluster", "name": "leo-banjo"},
			{"type": "node", "name": "pve", "ip": "10.0.0.1", "local": 1},
		})
	})
	mux.HandleFunc("/api2/json/cluster/resources", resources)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestProxmox_ReadUnconfiguredHost(t *testing.T) {
	p, _ := plugin.Get("vm/proxmox")
	reader := p.(plugin.Reader)

	_, err := reader.Read(context.Background(), nil, plugin.HostFacts{NodeID: "node-pve"})
	if err == nil || !strings.Contains(err.Error(), "no Proxmox API host configured") {
		t.Fatalf("expected a configuration error, got %v", err)
	}
}

func TestProxmox_ReadSurfacesNodesError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api2/json/version", func(w http.ResponseWriter, r *http.Request) {
		writeEnvelopeData(w, map[string]any{"version": "8.2.4"})
	})
	mux.HandleFunc("/api2/json/nodes", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("nodes unavailable"))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	p, _ := plugin.Get("vm/proxmox")
	reader := p.(plugin.Reader)
	_, err := reader.Read(context.Background(), nil, readFacts(srv.URL))
	if err == nil || !strings.Contains(err.Error(), "nodes unavailable") {
		t.Fatalf("expected the nodes API error to propagate, got %v", err)
	}
}

func TestProxmox_ReadSurfacesResourcesError(t *testing.T) {
	srv := readServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("resources unavailable"))
	})

	p, _ := plugin.Get("vm/proxmox")
	reader := p.(plugin.Reader)
	_, err := reader.Read(context.Background(), nil, readFacts(srv.URL))
	if err == nil || !strings.Contains(err.Error(), "resources unavailable") {
		t.Fatalf("expected the resources API error to propagate, got %v", err)
	}
}

func TestProxmox_ReadSortsContainersByVMID(t *testing.T) {
	srv := readServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeEnvelopeData(w, []map[string]any{
			{"id": "lxc/203", "type": "lxc", "node": "pve", "vmid": 203, "name": "ct-b", "status": "stopped"},
			{"id": "lxc/201", "type": "lxc", "node": "pve", "vmid": 201, "name": "ct-a", "status": "running"},
			{"id": "qemu/100", "type": "qemu", "node": "pve", "vmid": 100, "name": "vm-a", "status": "stopped"},
		})
	})

	p, _ := plugin.Get("vm/proxmox")
	reader := p.(plugin.Reader)
	data, err := reader.Read(context.Background(), nil, readFacts(srv.URL))
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}

	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Containers []struct {
			VMID int `json:"vmid"`
		} `json:"containers"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Containers) != 2 || decoded.Containers[0].VMID != 201 || decoded.Containers[1].VMID != 203 {
		t.Errorf("containers must be sorted by vmid, got %+v", decoded.Containers)
	}
}

package proxmox_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

type proxmoxClusterPayload struct {
	Node    string `json:"node"`
	VMs     []any  `json:"vms"`
	Nodes   []any  `json:"nodes"`
	Cluster struct {
		Quorate     bool `json:"quorate"`
		QuorumKnown bool `json:"quorumKnown"`
		Nodes       []struct {
			Name       string    `json:"name"`
			Online     bool      `json:"online"`
			HAState    string    `json:"haState"`
			CPUUsage   float64   `json:"cpuUsage"`
			CPUCores   int       `json:"cpuCores"`
			MemUsed    int64     `json:"memUsed"`
			MemTotal   int64     `json:"memTotal"`
			LoadAvg    []float64 `json:"loadAvg"`
			Uptime     int64     `json:"uptime"`
			PVEVersion string    `json:"pveVersion"`
		} `json:"nodes"`
		HAResources []struct {
			ID            string `json:"id"`
			ActiveNode    string `json:"activeNode"`
			RequestedNode string `json:"requestedNode"`
			Error         bool   `json:"error"`
		} `json:"haResources"`
		Migrations []struct {
			TaskID  string `json:"taskId"`
			VMID    int    `json:"vmid"`
			VMName  string `json:"vmName"`
			Running bool   `json:"running"`
			OK      bool   `json:"ok"`
		} `json:"migrations"`
		Warnings []string `json:"warnings"`
	} `json:"cluster"`
	Errors []string `json:"errors"`
}

func readClusterPayload(t *testing.T, data any) proxmoxClusterPayload {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	var out proxmoxClusterPayload
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestProxmox_ReadClusterOverview(t *testing.T) {
	var nodeStatusCalls []string
	mux := http.NewServeMux()
	mux.HandleFunc("/api2/json/version", func(w http.ResponseWriter, r *http.Request) {
		writeEnvelopeData(w, map[string]any{"version": "8.2.4", "release": "8.2"})
	})
	mux.HandleFunc("/api2/json/nodes", func(w http.ResponseWriter, r *http.Request) {
		writeEnvelopeData(w, []map[string]any{
			{"node": "pong", "status": "online"},
			{"node": "cold-war", "status": "online"},
			{"node": "noodle", "status": "offline"},
		})
	})
	mux.HandleFunc("/api2/json/cluster/status", func(w http.ResponseWriter, r *http.Request) {
		writeEnvelopeData(w, []map[string]any{
			{"type": "cluster", "name": "leo-banjo", "nodes": 3, "quorate": 1},
			{"type": "node", "name": "pong", "ip": "10.0.0.1", "local": 1, "online": 1},
			{"type": "node", "name": "cold-war", "ip": "10.0.0.2", "online": 1},
			{"type": "node", "name": "noodle", "ip": "10.0.0.3", "online": 0},
		})
	})
	mux.HandleFunc("/api2/json/cluster/resources", func(w http.ResponseWriter, r *http.Request) {
		writeEnvelopeData(w, []map[string]any{
			{"id": "qemu/101", "type": "qemu", "node": "pong", "vmid": 101, "name": "web01", "status": "stopped"},
		})
	})
	mux.HandleFunc("/api2/json/nodes/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api2/json/nodes/"), "/status")
		nodeStatusCalls = append(nodeStatusCalls, name)
		writeEnvelopeData(w, map[string]any{
			"cpu": 0.25, "maxcpu": 8, "mem": 4 << 30, "maxmem": 16 << 30,
			"uptime": 7200, "pveversion": "pve-manager/8.2.4", "loadavg": []string{"1.5", "1.0", "0.5"},
		})
	})
	mux.HandleFunc("/api2/json/cluster/ha/resources", func(w http.ResponseWriter, r *http.Request) {
		writeEnvelopeData(w, []map[string]any{
			{"sid": "vm:101", "type": "vm", "state": "started", "node": "pong"},
		})
	})
	mux.HandleFunc("/api2/json/cluster/ha/status/current", func(w http.ResponseWriter, r *http.Request) {
		writeEnvelopeData(w, []map[string]any{
			{"type": "node", "node": "pong", "state": "online"},
			{"type": "service", "sid": "vm:101", "node": "cold-war", "state": "error", "status": "resource failed"},
		})
	})
	mux.HandleFunc("/api2/json/cluster/tasks", func(w http.ResponseWriter, r *http.Request) {
		writeEnvelopeData(w, []map[string]any{
			{"upid": "UPID:pong:qmigrate:101", "type": "qmigrate", "id": "101", "node": "pong", "user": "root@pam", "starttime": 100, "endtime": 110, "status": "OK"},
			{"upid": "UPID:pong:vzdump:101", "type": "vzdump", "id": "101", "node": "pong", "starttime": 200, "endtime": 210, "status": "OK"},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	p, _ := plugin.Get("vm/proxmox")
	reader := p.(plugin.Reader)
	data, err := reader.Read(context.Background(), nil, readFacts(srv.URL))
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	got := readClusterPayload(t, data)

	// Existing fields stay intact.
	if got.Node != "pong" || len(got.VMs) != 1 || len(got.Nodes) != 3 {
		t.Errorf("existing payload fields changed: node=%q vms=%d nodes=%d", got.Node, len(got.VMs), len(got.Nodes))
	}
	if len(got.Errors) != 0 {
		t.Errorf("healthy cluster read must not warn: %v", got.Errors)
	}

	if !got.Cluster.Quorate || !got.Cluster.QuorumKnown {
		t.Errorf("expected known quorum: %+v", got.Cluster)
	}
	if len(got.Cluster.Nodes) != 3 {
		t.Fatalf("expected 3 node health rows, got %+v", got.Cluster.Nodes)
	}
	var noodleFound bool
	for _, n := range got.Cluster.Nodes {
		switch n.Name {
		case "pong":
			if !n.Online || n.CPUUsage != 0.25 || n.CPUCores != 8 || n.PVEVersion != "pve-manager/8.2.4" || n.HAState != "online" {
				t.Errorf("pong node health not populated: %+v", n)
			}
		case "noodle":
			noodleFound = true
			if n.Online {
				t.Errorf("noodle must be offline per /cluster/status: %+v", n)
			}
		}
	}
	if !noodleFound {
		t.Error("missing noodle node health")
	}
	if len(nodeStatusCalls) != 3 {
		t.Errorf("expected one NodeStatus call per member, got %v", nodeStatusCalls)
	}

	if len(got.Cluster.HAResources) != 1 {
		t.Fatalf("expected 1 HA resource, got %+v", got.Cluster.HAResources)
	}
	ha := got.Cluster.HAResources[0]
	if ha.ID != "vm:101" || ha.RequestedNode != "pong" || ha.ActiveNode != "cold-war" || !ha.Error {
		t.Errorf("HA resource not merged with runtime status: %+v", ha)
	}

	if len(got.Cluster.Migrations) != 1 {
		t.Fatalf("non-migration tasks must be filtered, got %+v", got.Cluster.Migrations)
	}
	m := got.Cluster.Migrations[0]
	if m.VMID != 101 || m.VMName != "web01" || !m.OK || m.Running {
		t.Errorf("migration not enriched from cluster resources: %+v", m)
	}
}

func TestProxmox_ReadClusterNodeStatusCapped(t *testing.T) {
	var calls []string
	mux := http.NewServeMux()
	mux.HandleFunc("/api2/json/version", func(w http.ResponseWriter, r *http.Request) {
		writeEnvelopeData(w, map[string]any{"version": "8.2.4"})
	})
	mux.HandleFunc("/api2/json/nodes", func(w http.ResponseWriter, r *http.Request) {
		rows := make([]map[string]any, 0, 10)
		for i := 0; i < 10; i++ {
			rows = append(rows, map[string]any{"node": fmt.Sprintf("node%02d", i), "status": "online"})
		}
		writeEnvelopeData(w, rows)
	})
	mux.HandleFunc("/api2/json/cluster/status", func(w http.ResponseWriter, r *http.Request) {
		rows := []map[string]any{{"type": "cluster", "name": "c", "quorate": 1}}
		for i := 0; i < 10; i++ {
			rows = append(rows, map[string]any{"type": "node", "name": fmt.Sprintf("node%02d", i), "online": 1})
		}
		// Mark one member local so node resolution does not need an SSH probe.
		rows[1]["local"] = 1
		writeEnvelopeData(w, rows)
	})
	mux.HandleFunc("/api2/json/cluster/resources", func(w http.ResponseWriter, r *http.Request) {
		writeEnvelopeData(w, []map[string]any{})
	})
	mux.HandleFunc("/api2/json/nodes/", func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.Path)
		writeEnvelopeData(w, map[string]any{"cpu": 0.1})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	p, _ := plugin.Get("vm/proxmox")
	reader := p.(plugin.Reader)
	if _, err := reader.Read(context.Background(), nil, readFacts(srv.URL)); err != nil {
		t.Fatalf("read failed: %v", err)
	}
	if len(calls) != 8 {
		t.Errorf("NodeStatus must be capped at 8 calls, got %d: %v", len(calls), calls)
	}
	// The cap applies to the sorted member list, so the first 8 names win.
	if len(calls) > 0 && !strings.Contains(calls[0], "node00") {
		t.Errorf("expected deterministic sorted node order, got %v", calls)
	}
}

func TestProxmox_ReadClusterPartialFailureIsWarning(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api2/json/version", func(w http.ResponseWriter, r *http.Request) {
		writeEnvelopeData(w, map[string]any{"version": "8.2.4"})
	})
	mux.HandleFunc("/api2/json/nodes", func(w http.ResponseWriter, r *http.Request) {
		writeEnvelopeData(w, []map[string]any{{"node": "pve", "status": "online"}})
	})
	mux.HandleFunc("/api2/json/cluster/status", func(w http.ResponseWriter, r *http.Request) {
		writeEnvelopeData(w, []map[string]any{
			{"type": "cluster", "name": "c", "quorate": 1},
			{"type": "node", "name": "pve", "local": 1, "online": 1},
		})
	})
	mux.HandleFunc("/api2/json/cluster/resources", func(w http.ResponseWriter, r *http.Request) {
		writeEnvelopeData(w, []map[string]any{})
	})
	mux.HandleFunc("/api2/json/nodes/", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "status unavailable", http.StatusInternalServerError)
	})
	mux.HandleFunc("/api2/json/cluster/ha/resources", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "ha disabled", http.StatusNotFound)
	})
	mux.HandleFunc("/api2/json/cluster/ha/status/current", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "forbidden", http.StatusForbidden)
	})
	mux.HandleFunc("/api2/json/cluster/tasks", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "tasks unavailable", http.StatusInternalServerError)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	p, _ := plugin.Get("vm/proxmox")
	reader := p.(plugin.Reader)
	data, err := reader.Read(context.Background(), nil, readFacts(srv.URL))
	if err != nil {
		t.Fatalf("optional cluster endpoints must not fail the whole read: %v", err)
	}
	got := readClusterPayload(t, data)

	joined := strings.Join(got.Errors, "\n")
	for _, want := range []string{"node status pve", "ha resources", "ha status", "cluster tasks"} {
		if !strings.Contains(joined, want) {
			t.Errorf("errors %q missing %q", got.Errors, want)
		}
	}
	// The member is still reported from /cluster/status even without NodeStatus.
	if len(got.Cluster.Nodes) != 1 || got.Cluster.Nodes[0].Name != "pve" || !got.Cluster.Nodes[0].Online {
		t.Errorf("member must survive a NodeStatus failure: %+v", got.Cluster.Nodes)
	}
	if !got.Cluster.Quorate {
		t.Errorf("quorum still comes from /cluster/status: %+v", got.Cluster)
	}
}

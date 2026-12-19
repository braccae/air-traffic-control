package proxmoxapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

type proxmoxResponse struct {
	Success bool `json:"success"`
	Result
	Error string `json:"error"`
}

func newTestAPI(t *testing.T) (*API, *hostcache.Store) {
	t.Helper()
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("open hostcache store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	api, err := NewAPI(Options{Store: store})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	return api, store
}

func getProxmox(t *testing.T, api *API) (*httptest.ResponseRecorder, proxmoxResponse) {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodGet, "/api/proxmox", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	var body proxmoxResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode response %q: %v", rec.Body.String(), err)
		}
	}
	return rec, body
}

func seedHost(t *testing.T, store *hostcache.Store, nodeJSON string) {
	t.Helper()
	if err := store.UpsertHost(hostcache.NodeRecord{NodeJSON: json.RawMessage(nodeJSON)}); err != nil {
		t.Fatalf("seed host: %v", err)
	}
}

func seedSection(t *testing.T, store *hostcache.Store, hostID, raw string) {
	t.Helper()
	if err := store.UpsertHostSection(hostID, Section, json.RawMessage(raw)); err != nil {
		t.Fatalf("seed proxmox section for %s: %v", hostID, err)
	}
}

// setSectionUpdatedAt pins the cache timestamp so "most recent section wins"
// is deterministic instead of depending on millisecond clock resolution.
func setSectionUpdatedAt(t *testing.T, store *hostcache.Store, hostID string, at int64) {
	t.Helper()
	if _, err := store.SQLDB().Exec(
		`UPDATE host_section_cache SET updated_at = ? WHERE host_id = ? AND section = ?`,
		at, hostID, Section,
	); err != nil {
		t.Fatalf("set section updated_at for %s: %v", hostID, err)
	}
}

func TestNewAPIRequiresStore(t *testing.T) {
	if _, err := NewAPI(Options{}); err == nil {
		t.Fatal("expected an error for a nil store")
	}
}

func TestOverviewEmptyStore(t *testing.T) {
	api, _ := newTestAPI(t)

	rec, body := getProxmox(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/proxmox = %d: %s", rec.Code, rec.Body.String())
	}
	if !body.Success || !body.ReadOnly {
		t.Fatalf("expected success and readOnly, got %+v", body)
	}
	if len(body.Clusters) != 0 || len(body.Warnings) != 0 || body.Summary != (Summary{}) {
		t.Fatalf("empty-store payload = %+v", body)
	}
	if _, err := time.Parse(time.RFC3339, body.GeneratedAt); err != nil {
		t.Fatalf("generatedAt %q is not RFC3339: %v", body.GeneratedAt, err)
	}
	// An empty overview must encode slices as [] rather than null.
	if !strings.Contains(rec.Body.String(), `"clusters":[]`) || !strings.Contains(rec.Body.String(), `"warnings":[]`) {
		t.Fatalf("empty payload has null lists: %s", rec.Body.String())
	}
}

func TestOverviewOneHost(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha","shortName":"alpha"}`)
	seedSection(t, store, "node-a", `{
		"endpoint": "https://pve.example:8006",
		"version": "8.2.4",
		"release": "8.2",
		"nodes": [{"node":"pve1","status":"online","maxcpu":8,"maxmem":2048,"mem":1024}],
		"vms": [
			{"vmid":100,"name":"web01","type":"qemu","status":"running"},
			{"vmid":101,"name":"db01","type":"qemu","status":"stopped"}
		],
		"containers": [{"vmid":200,"name":"ct01","type":"lxc","status":"running"}],
		"summary": {"vms":2,"containers":1,"running":2},
		"cluster": {
			"quorate": true,
			"quorumKnown": true,
			"nodes": [
				{"name":"pve1","online":true,"level":"ok","haState":"online","cpuCores":8,"memUsed":1024,"memTotal":2048,"pveVersion":"pve-manager/8.2.4"}
			],
			"haResources": [
				{"id":"vm:100","type":"vm","state":"started","activeNode":"pve1","statusText":"started","error":false}
			],
			"migrations": [
				{"taskId":"UPID:pve1:00000001:00000002:65F12345:qmigrate:100:root@pam:","type":"qmigrate","vmid":100,"vmName":"web01","sourceNode":"pve1","targetNode":"pve2","running":false,"failed":false,"ok":true,"startTime":1700000000}
			],
			"warnings": []
		},
		"errors": []
	}`)

	rec, body := getProxmox(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/proxmox = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Clusters) != 1 {
		t.Fatalf("clusters = %+v, want 1", body.Clusters)
	}
	cluster := body.Clusters[0]
	if cluster.Endpoint != "https://pve.example:8006" || cluster.Version != "8.2.4" || cluster.Release != "8.2" {
		t.Fatalf("cluster identity = %+v", cluster)
	}
	if len(cluster.HostIDs) != 1 || cluster.HostIDs[0] != "node-a" {
		t.Fatalf("hostIds = %+v", cluster.HostIDs)
	}
	if len(cluster.Hostnames) != 1 || cluster.Hostnames[0] != "alpha" {
		t.Fatalf("hostnames = %+v", cluster.Hostnames)
	}
	if !cluster.Quorate || !cluster.QuorumKnown {
		t.Fatalf("quorum = %+v", cluster)
	}
	if len(cluster.Nodes) != 1 {
		t.Fatalf("nodes = %+v, want 1", cluster.Nodes)
	}
	node := cluster.Nodes[0]
	if node.Name != "pve1" || !node.Online || node.Level != levelOK || node.CPUCores != 8 ||
		node.MemUsed != 1024 || node.MemTotal != 2048 || node.HAState != "online" || node.PVEVersion != "pve-manager/8.2.4" {
		t.Fatalf("node = %+v", node)
	}
	if cluster.Guests != (Guests{VMs: 2, Containers: 1, Running: 2}) {
		t.Fatalf("guests = %+v", cluster.Guests)
	}
	if len(cluster.HAResources) != 1 || cluster.HAResources[0].ID != "vm:100" || cluster.HAResources[0].ActiveNode != "pve1" {
		t.Fatalf("haResources = %+v", cluster.HAResources)
	}
	if len(cluster.Migrations) != 1 || cluster.Migrations[0].TaskID == "" || !cluster.Migrations[0].OK || cluster.Migrations[0].VMID != 100 {
		t.Fatalf("migrations = %+v", cluster.Migrations)
	}

	want := Summary{Clusters: 1, Hosts: 1, Nodes: 1, NodesOnline: 1, Guests: 3, GuestsRunning: 2, HAResources: 1, Migrations: 1}
	if body.Summary != want {
		t.Fatalf("summary = %+v, want %+v", body.Summary, want)
	}
}

func TestOverviewMergesHostsOfSameEndpoint(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{
		"endpoint": "https://pve.example:8006/",
		"cluster": {
			"quorate": true, "quorumKnown": true,
			"nodes": [{"name":"pve1","online":true,"cpuCores":4,"memUsed":100,"memTotal":200}],
			"haResources": [{"id":"vm:100","type":"vm","state":"started","activeNode":"pve1"}],
			"migrations": [{"taskId":"T1","type":"qmigrate","vmid":100,"startTime":100}]
		},
		"vms": [{"vmid":100,"name":"web01","type":"qemu","status":"running"}]
	}`)
	setSectionUpdatedAt(t, store, "node-a", 1000)

	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedSection(t, store, "node-b", `{
		"endpoint": "https://pve.example:8006",
		"cluster": {
			"quorate": false, "quorumKnown": true,
			"nodes": [
				{"name":"pve1","online":false,"haState":"online","cpuCores":8,"memUsed":150,"memTotal":200,"pveVersion":"pve-manager/8.2.4","level":"warning"},
				{"name":"pve2","online":true,"cpuCores":16,"memUsed":10,"memTotal":100}
			],
			"haResources": [
				{"id":"vm:100","type":"vm","state":"error","activeNode":"pve2","statusText":"failed","error":true},
				{"id":"vm:101","type":"vm","state":"stopped"}
			],
			"migrations": [
				{"taskId":"T1","type":"qmigrate","vmid":100,"startTime":100},
				{"taskId":"T2","type":"vzmigrate","vmid":200,"startTime":200}
			]
		},
		"vms": [
			{"vmid":100,"name":"web01","type":"qemu","status":"running"},
			{"vmid":101,"name":"db01","type":"qemu","status":"stopped"}
		],
		"containers": [{"vmid":200,"name":"ct01","type":"lxc","status":"running"}]
	}`)
	setSectionUpdatedAt(t, store, "node-b", 2000)

	_, body := getProxmox(t, api)
	if len(body.Clusters) != 1 {
		t.Fatalf("clusters = %+v, want one merged cluster", body.Clusters)
	}
	cluster := body.Clusters[0]
	if len(cluster.HostIDs) != 2 || cluster.HostIDs[0] != "node-a" || cluster.HostIDs[1] != "node-b" {
		t.Fatalf("hostIds = %+v", cluster.HostIDs)
	}
	if len(cluster.Hostnames) != 2 || cluster.Hostnames[0] != "alpha" || cluster.Hostnames[1] != "beta" {
		t.Fatalf("hostnames = %+v", cluster.Hostnames)
	}
	// The newest section reports lost quorum; the older "true" must not win.
	if cluster.Quorate || !cluster.QuorumKnown {
		t.Fatalf("quorum = quorate %v known %v, want false/true", cluster.Quorate, cluster.QuorumKnown)
	}
	// pve1 exists on both hosts and must be merged, not duplicated.
	if len(cluster.Nodes) != 2 || cluster.Nodes[0].Name != "pve1" || cluster.Nodes[1].Name != "pve2" {
		t.Fatalf("nodes = %+v, want pve1 and pve2", cluster.Nodes)
	}
	pve1 := cluster.Nodes[0]
	if !pve1.Online {
		t.Fatalf("pve1 = %+v, want online from either host", pve1)
	}
	if pve1.CPUCores != 8 || pve1.MemTotal != 200 || pve1.PVEVersion != "pve-manager/8.2.4" {
		t.Fatalf("pve1 did not keep the richer fields: %+v", pve1)
	}
	// Guests are deduped by type+vmid: 100 appears twice but counts once.
	if cluster.Guests != (Guests{VMs: 2, Containers: 1, Running: 2}) {
		t.Fatalf("guests = %+v", cluster.Guests)
	}
	if len(cluster.HAResources) != 2 {
		t.Fatalf("haResources = %+v, want 2", cluster.HAResources)
	}
	if cluster.HAResources[0].ID != "vm:100" || cluster.HAResources[0].ActiveNode != "pve2" || !cluster.HAResources[0].Error {
		t.Fatalf("vm:100 = %+v, want the newer runtime fields", cluster.HAResources[0])
	}
	// Migrations are newest first and T1 is merged, not duplicated.
	if len(cluster.Migrations) != 2 || cluster.Migrations[0].TaskID != "T2" || cluster.Migrations[1].TaskID != "T1" {
		t.Fatalf("migrations = %+v, want T2 then T1", cluster.Migrations)
	}
	if body.Summary.Hosts != 2 || body.Summary.Nodes != 2 || body.Summary.HAResources != 2 || body.Summary.Migrations != 2 {
		t.Fatalf("summary = %+v", body.Summary)
	}
}

func TestOverviewTwoClustersSortedByEndpoint(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedSection(t, store, "node-b", `{"endpoint":"https://b.example:8006"}`)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{"endpoint":"https://a.example:8006"}`)

	_, body := getProxmox(t, api)
	if len(body.Clusters) != 2 {
		t.Fatalf("clusters = %+v, want 2", body.Clusters)
	}
	if body.Clusters[0].Endpoint != "https://a.example:8006" || body.Clusters[1].Endpoint != "https://b.example:8006" {
		t.Fatalf("cluster order = %q, %q", body.Clusters[0].Endpoint, body.Clusters[1].Endpoint)
	}
	if body.Summary.Clusters != 2 || body.Summary.Hosts != 2 {
		t.Fatalf("summary = %+v", body.Summary)
	}
}

func TestOverviewMalformedSectionIsPerHostWarning(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{not json`)

	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedSection(t, store, "node-b", `{"endpoint":"https://pve.example:8006","cluster":{"nodes":[{"name":"pve1","online":true}]}}`)

	seedHost(t, store, `{"id":"node-c","name":"gamma"}`)
	seedSection(t, store, "node-c", `{"version":"8.2"}`)

	rec, body := getProxmox(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/proxmox = %d, want 200 even with malformed sections: %s", rec.Code, rec.Body.String())
	}
	if len(body.Clusters) != 1 || len(body.Clusters[0].Nodes) != 1 {
		t.Fatalf("clusters = %+v, want only beta's cluster", body.Clusters)
	}
	joined := strings.Join(body.Warnings, "\n")
	if !strings.Contains(joined, "alpha: malformed proxmox section") {
		t.Fatalf("warnings = %+v, want alpha's decode warning", body.Warnings)
	}
	if !strings.Contains(joined, "gamma: proxmox section has no endpoint") {
		t.Fatalf("warnings = %+v, want gamma's missing-endpoint warning", body.Warnings)
	}
	if body.Summary.Warnings != len(body.Warnings) {
		t.Fatalf("summary.warnings = %d, warnings = %d", body.Summary.Warnings, len(body.Warnings))
	}
}

func TestOverviewSkipsHostWithoutSection(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedSection(t, store, "node-b", `{"endpoint":"https://pve.example:8006"}`)

	_, body := getProxmox(t, api)
	if len(body.Clusters) != 1 || len(body.Clusters[0].HostIDs) != 1 || body.Clusters[0].HostIDs[0] != "node-b" {
		t.Fatalf("clusters = %+v, want only node-b", body.Clusters)
	}
	if body.Summary.Hosts != 1 {
		t.Fatalf("summary = %+v", body.Summary)
	}
}

func TestOverviewAcceptsDataAndSuccessEnvelopes(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{"success":true,"data":{"endpoint":"https://pve.example:8006","cluster":{"quorate":true,"quorumKnown":true,"nodes":[{"name":"pve1","online":true}]}}}`)

	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedSection(t, store, "node-b", `{"data":{"endpoint":"https://pve.example:8006","vms":[{"vmid":100,"type":"qemu","status":"running"}]}}`)

	_, body := getProxmox(t, api)
	if len(body.Clusters) != 1 {
		t.Fatalf("clusters = %+v, want one merged cluster", body.Clusters)
	}
	cluster := body.Clusters[0]
	if len(cluster.Nodes) != 1 || !cluster.Nodes[0].Online {
		t.Fatalf("nodes = %+v", cluster.Nodes)
	}
	if cluster.Guests != (Guests{VMs: 1, Running: 1}) {
		t.Fatalf("guests = %+v", cluster.Guests)
	}
}

func TestOverviewMethodNotAllowed(t *testing.T) {
	api, _ := newTestAPI(t)

	mux := http.NewServeMux()
	api.Register(mux)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		req := httptest.NewRequest(method, "/api/proxmox", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s /api/proxmox = %d, want 405", method, rec.Code)
		}
	}
}

func TestOverviewStoreErrorIsReported(t *testing.T) {
	api, store := newTestAPI(t)

	if err := store.SQLDB().Close(); err != nil {
		t.Fatalf("close store db: %v", err)
	}

	rec, _ := getProxmox(t, api)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET /api/proxmox on closed store = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body["success"] != false || body["error"] == "" {
		t.Fatalf("error payload = %+v", body)
	}
}

func TestOverviewDeterministicAcrossRuns(t *testing.T) {
	api, store := newTestAPI(t)
	api.now = func() time.Time { return time.Unix(1700000000, 0).UTC() }

	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedSection(t, store, "node-b", `{
		"endpoint":"https://pve.example:8006",
		"cluster":{
			"nodes":[{"name":"pve2","online":true},{"name":"pve1","online":false}],
			"haResources":[{"id":"vm:102"},{"id":"vm:100"}],
			"migrations":[{"taskId":"T1","startTime":100},{"taskId":"T2","startTime":100}],
			"warnings":["w2","w1"]
		}
	}`)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{"endpoint":"https://pve.example:8006","vms":[{"vmid":100,"type":"qemu","status":"running"}]}`)

	first, err := api.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("first snapshot: %v", err)
	}
	second, err := api.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("second snapshot: %v", err)
	}
	firstJSON, err := json.Marshal(first)
	if err != nil {
		t.Fatalf("marshal first: %v", err)
	}
	secondJSON, err := json.Marshal(second)
	if err != nil {
		t.Fatalf("marshal second: %v", err)
	}
	if string(firstJSON) != string(secondJSON) {
		t.Fatalf("snapshots differ:\n%s\n%s", firstJSON, secondJSON)
	}

	// And through the wire twice.
	mux := http.NewServeMux()
	api.Register(mux)
	do := func() string {
		req := httptest.NewRequest(http.MethodGet, "/api/proxmox", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Body.String()
	}
	if a, b := do(), do(); a != b {
		t.Fatalf("wire responses differ:\n%s\n%s", a, b)
	}
}

func TestSnapshotHonorsCancelledContext(t *testing.T) {
	api, _ := newTestAPI(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := api.Snapshot(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Snapshot(cancelled) error = %v, want context.Canceled", err)
	}
}

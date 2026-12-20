package proxmoxapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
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

// ---------------------------------------------------------------------------
// Decode-path hardening: tolerant converters, malformed sections, merge edges.
//
// Documented ceilings (cannot be reached from a test without contorting it):
//   - api.go:526-528 unwrapData inner unmarshal error: the outer object already
//     parsed as JSON, so fields["data"] is valid JSON; when it starts with '{'
//     it always unmarshals into a non-nil map.
//   - api.go:576-577 decodeStringList entry unmarshal error: entries come from
//     a successful []json.RawMessage unmarshal, so each entry is valid JSON.
// ---------------------------------------------------------------------------

func requireWarnings(t *testing.T, warnings []string, wants ...string) {
	t.Helper()
	joined := strings.Join(warnings, "\n")
	for _, want := range wants {
		if !strings.Contains(joined, want) {
			t.Errorf("warnings missing %q:\n%s", want, joined)
		}
	}
}

func checkConvert[T comparable](t *testing.T, name string, convert func(any) (T, bool), in any, want T, ok bool) {
	t.Helper()
	if got, good := convert(in); got != want || good != ok {
		t.Errorf("%s(%#v) = %v,%v want %v,%v", name, in, got, good, want, ok)
	}
}

func TestValueConverters(t *testing.T) {
	checkConvert(t, "anyInt", anyInt, nil, 0, true)
	checkConvert(t, "anyInt", anyInt, float64(3.9), 3, true)
	checkConvert(t, "anyInt", anyInt, math.NaN(), 0, false)
	checkConvert(t, "anyInt", anyInt, math.Inf(-1), 0, false)
	checkConvert(t, "anyInt", anyInt, json.Number("42"), 42, true)
	checkConvert(t, "anyInt", anyInt, json.Number("1.5"), 1, true)
	checkConvert(t, "anyInt", anyInt, json.Number("abc"), 0, false)
	checkConvert(t, "anyInt", anyInt, " 12.9 ", 12, true)
	checkConvert(t, "anyInt", anyInt, " ", 0, true)
	checkConvert(t, "anyInt", anyInt, "abc", 0, false)
	checkConvert(t, "anyInt", anyInt, "NaN", 0, false)
	checkConvert(t, "anyInt", anyInt, true, 1, true)
	checkConvert(t, "anyInt", anyInt, false, 0, true)
	checkConvert(t, "anyInt", anyInt, []any{}, 0, false)

	checkConvert(t, "anyFloat", anyFloat, nil, 0, true)
	checkConvert(t, "anyFloat", anyFloat, 2.5, 2.5, true)
	checkConvert(t, "anyFloat", anyFloat, math.NaN(), 0, false)
	checkConvert(t, "anyFloat", anyFloat, " 2.5 ", 2.5, true)
	checkConvert(t, "anyFloat", anyFloat, "", 0, true)
	checkConvert(t, "anyFloat", anyFloat, "abc", 0, false)
	checkConvert(t, "anyFloat", anyFloat, "Inf", 0, false)
	checkConvert(t, "anyFloat", anyFloat, true, 1, true)
	checkConvert(t, "anyFloat", anyFloat, false, 0, true)
	checkConvert(t, "anyFloat", anyFloat, map[string]any{}, 0, false)

	checkConvert(t, "anyBool", anyBool, nil, false, true)
	checkConvert(t, "anyBool", anyBool, true, true, true)
	checkConvert(t, "anyBool", anyBool, false, false, true)
	checkConvert(t, "anyBool", anyBool, float64(2), true, true)
	checkConvert(t, "anyBool", anyBool, float64(0), false, true)
	checkConvert(t, "anyBool", anyBool, "online", true, true)
	checkConvert(t, "anyBool", anyBool, " OFF ", false, true)
	checkConvert(t, "anyBool", anyBool, "", false, true)
	checkConvert(t, "anyBool", anyBool, "garbage", false, false)
	checkConvert(t, "anyBool", anyBool, []any{}, false, false)

	checkConvert(t, "anyString", anyString, nil, "", true)
	checkConvert(t, "anyString", anyString, "x", "x", true)
	checkConvert(t, "anyString", anyString, 42.5, "42.5", true)
	checkConvert(t, "anyString", anyString, true, "true", true)
	checkConvert(t, "anyString", anyString, map[string]any{}, "", false)

	upids := map[string]int64{
		"":                          0,
		"UPID:pve1:1:2":             0,
		"TASK:pve1:1:2:65F12345":    0,
		"UPID:pve1:1:2:zz:qmigrate": 0,
		"UPID:pve1:00001234:0000ABCD:65F12345:qmigrate:100:root@pam:": 0x65F12345,
		"upid:pve1:00001234:0000ABCD:00000010:qmigrate:100:root@pam:": 16,
	}
	for in, want := range upids {
		if got := upidStartTime(in); got != want {
			t.Errorf("upidStartTime(%q) = %d want %d", in, got, want)
		}
	}

	var warnings []string
	if got := numberValue(nil, "node", "mem", &warnings); got != 0 || len(warnings) != 0 {
		t.Errorf("numberValue(nil) = %d warnings %v, want 0 without a warning", got, warnings)
	}
	if got := numberValue("x", "node", "mem", &warnings); got != 0 || len(warnings) != 1 {
		t.Errorf("numberValue(\"x\") = %d warnings %v, want 0 with one warning", got, warnings)
	}
	if got := numberValue(" 7 ", "node", "mem", &warnings); got != 7 || len(warnings) != 1 {
		t.Errorf("numberValue(\" 7 \") = %d warnings %v, want 7 with one warning", got, warnings)
	}
}

func TestFieldHelpers(t *testing.T) {
	var warnings []string
	fields := map[string]json.RawMessage{
		"bad":  json.RawMessage("{"),
		"obj":  json.RawMessage(`{}`),
		"text": json.RawMessage(`42`),
	}
	if got := intField(fields, "missing", &warnings); got != 0 || len(warnings) != 0 {
		t.Fatalf("intField(missing) = %d warnings %v", got, warnings)
	}
	if got := intField(fields, "bad", &warnings); got != 0 || len(warnings) != 1 {
		t.Fatalf("intField(bad) = %d warnings %v", got, warnings)
	}
	if got := intField(fields, "obj", &warnings); got != 0 || len(warnings) != 2 {
		t.Fatalf("intField(obj) = %d warnings %v", got, warnings)
	}
	if got := stringField(fields, "missing", &warnings); got != "" || len(warnings) != 2 {
		t.Fatalf("stringField(missing) = %q warnings %v", got, warnings)
	}
	if got := stringField(fields, "text", &warnings); got != "" || len(warnings) != 3 {
		t.Fatalf("stringField(text) = %q warnings %v", got, warnings)
	}
	for _, raw := range []string{"{", `"maybe"`} {
		if v, present, ok := boolField(map[string]json.RawMessage{"q": json.RawMessage(raw)}, "q", &warnings); v || !present || ok {
			t.Errorf("boolField(%q) = %v,%v,%v want false,true,false", raw, v, present, ok)
		}
	}
	if v, present, ok := boolField(map[string]json.RawMessage{}, "q", &warnings); v || present || !ok {
		t.Errorf("boolField(absent) = %v,%v,%v want false,false,true", v, present, ok)
	}
}

func TestDecodeSectionMalformedFields(t *testing.T) {
	state, warnings := decodeSection(json.RawMessage(`{
		"endpoint": 42,
		"version": " 8.2 ",
		"nodes": {"not": "a list"},
		"vms": [
			{"vmid": "abc"},
			{"vmid": 100, "type": "VM", "status": "running"},
			{"vmid": 101, "type": "weird"},
			42
		],
		"containers": "nope",
		"summary": [],
		"cluster": {
			"quorate": "garbage",
			"nodes": [{"name": "pve1"}, 7, {"online": true}],
			"haResources": {"x": 1},
			"migrations": "nope",
			"warnings": [1, " ", null, "boom"]
		},
		"errors": [true, {"x": 1}, ""]
	}`))

	if state.Endpoint != "" || state.Version != "8.2" {
		t.Errorf("identity = %q %q, want empty endpoint and trimmed version", state.Endpoint, state.Version)
	}
	if len(state.VMs) != 3 || state.VMs[1].Type != "qemu" || state.VMs[2].Type != "weird" {
		t.Errorf("vms = %+v", state.VMs)
	}
	if state.Containers != nil || state.Summary != (summaryRow{}) {
		t.Errorf("containers/summary = %+v %+v", state.Containers, state.Summary)
	}
	if state.Cluster.Quorate || state.Cluster.QuorumKnown {
		t.Errorf("quorum = %+v, want unknown", state.Cluster)
	}
	if len(state.Cluster.Warnings) != 2 || state.Cluster.Warnings[0] != "1" || state.Cluster.Warnings[1] != "boom" {
		t.Errorf("cluster warnings = %+v", state.Cluster.Warnings)
	}
	if len(state.Errors) != 1 || state.Errors[0] != "true" {
		t.Errorf("errors = %+v", state.Errors)
	}
	requireWarnings(t, warnings,
		"endpoint: expected a string", "nodes: expected a list", "vms[0]: vmid is not a number", "vms[3]",
		"containers: expected a list", "summary:", "quorate: expected a boolean",
		"nodes[1]", "nodes[2]: missing name, skipped", "haResources: expected a list", "migrations: expected a list",
	)
}

func TestDecodeSectionNodeRows(t *testing.T) {
	state, warnings := decodeSection(json.RawMessage(`{
		"endpoint": "https://pve.example:8006",
		"nodes": [
			{"name": "a", "online": "garbage", "cpuCores": "abc", "cpuUsage": "x", "uptime": "nope", "maxcpu": 2, "mem": 5, "maxmem": 10},
			{"node": "b", "status": "online"},
			{"name": "c", "online": true, "cpuUsage": "0.5"}
		],
		"vms": [{"vmid": 100, "type": "container", "status": "running"}],
		"containers": [{"vmid": 200, "type": "CT"}]
	}`))

	if len(state.Nodes) != 3 {
		t.Fatalf("nodes = %+v, want 3", state.Nodes)
	}
	if a := state.Nodes[0]; a.Name != "a" || a.Online || a.CPUCores != 2 || a.MemUsed != 5 || a.MemTotal != 10 {
		t.Errorf("node a = %+v, want maxcpu/mem/maxmem fallbacks", a)
	}
	if b := state.Nodes[1]; b.Name != "b" || !b.Online {
		t.Errorf("node b = %+v, want name from node and online from status", b)
	}
	if c := state.Nodes[2]; c.CPUUsage != 0.5 {
		t.Errorf("node c = %+v, want numeric-string cpuUsage", c)
	}
	if state.VMs[0].Type != "lxc" || state.Containers[0].Type != "lxc" {
		t.Errorf("guest types = %+v %+v", state.VMs, state.Containers)
	}
	requireWarnings(t, warnings,
		`node "a": online is not a boolean`, `node "a": cpuCores is not a number`,
		`node "a": cpuUsage is not a number`, `node "a": uptime is not a number`,
	)
}

func TestDecodeSectionEdgeInputs(t *testing.T) {
	for _, raw := range []string{"", "   "} {
		if _, warnings := decodeSection(json.RawMessage(raw)); len(warnings) != 1 || warnings[0] != "proxmox section is empty" {
			t.Errorf("decodeSection(%q) warnings = %v", raw, warnings)
		}
	}
	if _, warnings := decodeSection(json.RawMessage("null")); len(warnings) != 1 || warnings[0] != "proxmox section is not a JSON object" {
		t.Errorf("null warnings = %v", warnings)
	}
	for _, raw := range []string{"[]", "42", `"text"`} {
		if _, warnings := decodeSection(json.RawMessage(raw)); len(warnings) != 1 || !strings.Contains(warnings[0], "malformed proxmox section") {
			t.Errorf("decodeSection(%s) warnings = %v", raw, warnings)
		}
	}

	state, warnings := decodeSection(json.RawMessage(`{}`))
	if len(warnings) != 0 || state.Cluster.Nodes == nil || state.Cluster.HAResources == nil || state.Cluster.Migrations == nil {
		t.Errorf("empty object = %+v warnings %v", state, warnings)
	}

	envelopes := []struct {
		raw      string
		endpoint string
	}{
		{`{"data": 42, "endpoint": "outer"}`, "outer"},
		{`{"data": null, "endpoint": "outer"}`, "outer"},
		{`{"data": [1], "endpoint": "outer"}`, "outer"},
		{`{"data": {"endpoint": "inner"}, "endpoint": "outer"}`, "inner"},
		{`{"data": {}, "endpoint": "outer"}`, ""},
	}
	for _, tc := range envelopes {
		state, _ := decodeSection(json.RawMessage(tc.raw))
		if state.Endpoint != tc.endpoint {
			t.Errorf("decodeSection(%s) endpoint = %q, want %q", tc.raw, state.Endpoint, tc.endpoint)
		}
	}

	state, warnings = decodeSection(json.RawMessage(`{"endpoint":"e","cluster":"nope"}`))
	if len(warnings) != 1 || !strings.Contains(warnings[0], "cluster:") || state.Cluster.Nodes == nil {
		t.Errorf("bad cluster = %+v warnings %v", state.Cluster, warnings)
	}
	state, _ = decodeSection(json.RawMessage(`{"endpoint":"e","cluster":{"quorate":true}}`))
	if !state.Cluster.Quorate || !state.Cluster.QuorumKnown {
		t.Errorf("quorate without quorumKnown = %+v, want quorum known", state.Cluster)
	}
}

func TestDecodeHAAndMigrationRows(t *testing.T) {
	state, warnings := decodeSection(json.RawMessage(`{
		"endpoint": "e",
		"cluster": {
			"haResources": [42, {"type": "vm"}, {"id": "vm:1", "error": "maybe"}, {"sid": "vm:2", "status": "ok"}],
			"migrations": [
				{"taskId": "T-ok", "status": "OK", "endTime": 5},
				{"taskId": "T-failed", "status": "ERROR", "endTime": 1},
				{"taskId": "T-run"},
				{"upid": "UPID:pve1:1:2:65F12345:qmigrate:100:root@pam:"},
				{"taskId": "T-vmid", "vmid": "x"},
				42,
				{"vmid": 1}
			]
		}
	}`))

	if len(state.Cluster.HAResources) != 2 {
		t.Fatalf("haResources = %+v, want 2", state.Cluster.HAResources)
	}
	if ha := state.Cluster.HAResources[0]; ha.ID != "vm:1" || ha.Error {
		t.Errorf("vm:1 = %+v, want a non-boolean error to be dropped", ha)
	}
	if ha := state.Cluster.HAResources[1]; ha.ID != "vm:2" || ha.StatusText != "ok" {
		t.Errorf("vm:2 = %+v, want id from sid and status text from status", ha)
	}

	migrations := map[string]migrationRow{}
	for _, m := range state.Cluster.Migrations {
		migrations[m.TaskID] = m
	}
	if len(migrations) != 5 {
		t.Fatalf("migrations = %+v, want 5", state.Cluster.Migrations)
	}
	if mOK, mFailed, mRun := migrations["T-ok"], migrations["T-failed"], migrations["T-run"]; !mOK.OK || mOK.Failed || mOK.Running || !mFailed.Failed || mFailed.OK || !mRun.Running {
		t.Errorf("status inference = %+v %+v %+v", mOK, mFailed, mRun)
	}
	if m := migrations["UPID:pve1:1:2:65F12345:qmigrate:100:root@pam:"]; m.StartTime != 0x65F12345 {
		t.Errorf("UPID migration = %+v, want start time parsed from the UPID", m)
	}
	requireWarnings(t, warnings,
		"haResources[0]",
		"haResources[1]: missing id, skipped",
		"haResources[2]: error is not a boolean",
		"migrations[4]: vmid is not a number",
		"migrations[5]",
		"migrations[6]: missing taskId, skipped",
	)
}

func TestMergeAccumulators(t *testing.T) {
	if !(stamp{at: 1, host: "b"}).newerThan(stamp{at: 1, host: "a"}) {
		t.Error("equal timestamps should tiebreak on host id")
	}

	// A chain that makes every mergeNode field-fill branch run.
	acc := newClusterAcc("https://pve.example:8006")
	acc.mergeNode(nodeRow{Name: "n1", HAState: "started"}, stamp{at: 5, host: "a"})
	acc.mergeNode(nodeRow{Name: "n1", CPUCores: 4}, stamp{at: 10, host: "a"})
	acc.mergeNode(nodeRow{Name: "n1", MemUsed: 5}, stamp{at: 20, host: "a"})
	acc.mergeNode(nodeRow{Name: "n1", MemTotal: 6, PVEVersion: "v"}, stamp{at: 15, host: "a"})
	acc.mergeNode(nodeRow{Name: "n1", Online: true, Level: "ok", CPUUsage: 0.5, LoadAvg: []float64{1}, Uptime: 7}, stamp{at: 30, host: "a"})
	got := acc.nodes["n1"].row
	want := nodeRow{Name: "n1", Online: true, HAState: "started", CPUCores: 4, MemUsed: 5, MemTotal: 6, PVEVersion: "v", Level: "ok", CPUUsage: 0.5, LoadAvg: []float64{1}, Uptime: 7}
	if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Errorf("merged node = %+v, want %+v", got, want)
	}

	full := nodeRow{Online: true, HAState: "s", CPUCores: 1, MemUsed: 1, MemTotal: 1, PVEVersion: "v", Level: "ok", CPUUsage: 1, LoadAvg: []float64{1}, Uptime: 1}
	if got, empty := nodeScore(full), nodeScore(nodeRow{}); got != 10 || empty != 0 {
		t.Errorf("nodeScore = %d full, %d empty; want 10, 0", got, empty)
	}
	if !nodeBetter(nodeRow{Online: true}, nodeRow{HAState: "x"}) || nodeBetter(nodeRow{HAState: "x"}, nodeRow{Online: true}) {
		t.Error("equal score: online should win the tiebreak in exactly one direction")
	}

	// mergeGuest: inserts, newer-wins with name backfill, older fills an empty name.
	guests := newClusterAcc("e")
	guests.mergeGuest(guestRow{}, stamp{at: 1})
	guests.mergeGuest(guestRow{VMID: 100, Type: "qemu"}, stamp{at: 1})
	guests.mergeGuest(guestRow{VMID: 100, Type: "qemu", Name: "web", Status: "running"}, stamp{at: 2})
	guests.mergeGuest(guestRow{VMID: 100, Type: "qemu"}, stamp{at: 3})
	if g := guests.guests["qemu:100"].row; g.Name != "web" {
		t.Errorf("guest after newer empty name = %+v, want backfilled name", g)
	}
	guests.mergeGuest(guestRow{VMID: 100, Type: "qemu", Name: "old"}, stamp{at: 0})
	if g := guests.guests["qemu:100"].row; g.Name != "web" {
		t.Errorf("guest after older name = %+v, want kept name", g)
	}
	other := newClusterAcc("e")
	other.mergeGuest(guestRow{VMID: 1, Type: "lxc"}, stamp{at: 2})
	other.mergeGuest(guestRow{VMID: 1, Type: "lxc", Name: "ct"}, stamp{at: 1})
	if g := other.guests["lxc:1"].row; g.Name != "ct" {
		t.Errorf("guest after older named row = %+v, want filled name", g)
	}
	if guestKey(guestRow{Type: "qemu", VMID: 5}) != "qemu:5" || guestKey(guestRow{Type: "lxc", Name: "ct"}) != "lxc:name:ct" || guestKey(guestRow{}) != "" {
		t.Error("guestKey fallbacks changed")
	}

	// mergeHA: older fills empty fields, error is sticky in both directions.
	ha := newClusterAcc("e")
	ha.mergeHA(haRow{ID: "vm:1", State: "started", Error: true}, stamp{at: 10})
	ha.mergeHA(haRow{ID: "vm:1", Type: "vm", ActiveNode: "pve1", StatusText: "ok"}, stamp{at: 5})
	if got := ha.ha["vm:1"].row; got.Type != "vm" || got.ActiveNode != "pve1" || got.StatusText != "ok" || got.State != "started" || !got.Error {
		t.Errorf("merged HA = %+v", got)
	}
	ha.mergeHA(haRow{ID: "vm:2"}, stamp{at: 1})
	ha.mergeHA(haRow{ID: "vm:2", Type: "vm", State: "error", Error: true}, stamp{at: 2})
	if got := ha.ha["vm:2"].row; got.Type != "vm" || got.State != "error" || !got.Error {
		t.Errorf("newer HA = %+v, want the newer row as base", got)
	}
	ha.mergeHA(haRow{ID: "vm:3", Error: true}, stamp{at: 10})
	ha.mergeHA(haRow{ID: "vm:3", State: "started"}, stamp{at: 5})
	if got := ha.ha["vm:3"].row; got.State != "started" || !got.Error {
		t.Errorf("older HA state = %+v, want the empty state filled", got)
	}

	// mergeMigration: an older but richer section fills the newer sparse one.
	migrations := newClusterAcc("e")
	migrations.mergeMigration(migrationRow{TaskID: "T1"}, stamp{at: 10})
	migrations.mergeMigration(migrationRow{TaskID: "T1", Type: "qmigrate", VMID: 100, VMName: "web", SourceNode: "a", TargetNode: "b", StartTime: 5}, stamp{at: 5})
	if got := migrations.migrations["T1"].row; got.Type != "qmigrate" || got.VMID != 100 || got.VMName != "web" || got.SourceNode != "a" || got.TargetNode != "b" || got.StartTime != 5 {
		t.Errorf("merged migration = %+v", got)
	}
}

func TestClusterCapsAndMergeHostWarnings(t *testing.T) {
	acc := newClusterAcc("https://pve.example:8006")
	for i := 0; i < maxNodesPerCluster+1; i++ {
		acc.mergeNode(nodeRow{Name: fmt.Sprintf("node-%02d", i)}, stamp{at: int64(i)})
	}
	acc.mergeHA(haRow{ID: "vm:1"}, stamp{at: 1})
	acc.mergeHA(haRow{ID: "vm:2"}, stamp{at: 2})
	acc.mergeMigration(migrationRow{TaskID: "T1", StartTime: 1}, stamp{at: 1})
	acc.mergeMigration(migrationRow{TaskID: "T2", StartTime: 2}, stamp{at: 2})

	cluster, keptHA, keptMigrations := acc.toCluster(1, 1)
	if len(cluster.Nodes) != maxNodesPerCluster || keptHA != 1 || keptMigrations != 1 {
		t.Fatalf("caps = nodes %d ha %d migrations %d", len(cluster.Nodes), keptHA, keptMigrations)
	}
	if len(cluster.HAResources) != 1 || cluster.HAResources[0].ID != "vm:1" {
		t.Errorf("haResources = %+v, want vm:1", cluster.HAResources)
	}
	if len(cluster.Migrations) != 1 || cluster.Migrations[0].TaskID != "T2" {
		t.Errorf("migrations = %+v, want the newest T2", cluster.Migrations)
	}
	requireWarnings(t, cluster.Warnings, "node limit reached", "HA resource limit reached", "migration limit reached")

	hosts := newClusterAcc("e")
	hosts.mergeHost("node-a", "alpha", 10, sectionState{
		Cluster: clusterRow{Warnings: []string{"cluster warn"}},
		Errors:  []string{"ssh failed"},
	}, []string{"decode warn"})
	wantWarnings := []string{"alpha: decode warn", "alpha: cluster warn", "alpha: ssh failed"}
	if strings.Join(hosts.warnings, "|") != strings.Join(wantWarnings, "|") {
		t.Errorf("mergeHost warnings = %+v, want %+v", hosts.warnings, wantWarnings)
	}
}

func TestNodeLevelHelpers(t *testing.T) {
	cases := []struct {
		name string
		node nodeRow
		want string
	}{
		{"ha error", nodeRow{Online: true, HAState: "error"}, levelError},
		{"memory", nodeRow{Online: true, MemUsed: 95, MemTotal: 100}, levelWarning},
		{"cpu", nodeRow{Online: true, CPUUsage: 0.95}, levelWarning},
		{"load", nodeRow{Online: true, CPUCores: 2, LoadAvg: []float64{3}}, levelWarning},
		{"cached error kept", nodeRow{Online: true, Level: "error"}, levelError},
		{"cached offline dropped", nodeRow{Online: true, Level: "offline"}, levelOK},
		{"computed offline wins", nodeRow{Level: "warning"}, levelOffline},
	}
	for _, tc := range cases {
		if got := nodeLevel(tc.node); got != tc.want {
			t.Errorf("%s: nodeLevel(%+v) = %q, want %q", tc.name, tc.node, got, tc.want)
		}
	}

	severities := []struct {
		level string
		want  int
	}{
		{levelError, 3},
		{levelOffline, 4},
		{levelWarning, 2},
		{levelOK, 1},
		{"weird", 1},
	}
	for _, tc := range severities {
		if got := levelSeverity(tc.level); got != tc.want {
			t.Errorf("levelSeverity(%q) = %d, want %d", tc.level, got, tc.want)
		}
	}

	haStates := []struct {
		state, status string
		want          bool
	}{
		{"error", "", true},
		{"fence", "", true},
		{"failed", "", true},
		{"failure", "", true},
		{"started", "task failed", true},
		{"started", "fenced by node", true},
		{"started", "ok", false},
	}
	for _, tc := range haStates {
		if got := isHAErrorState(tc.state, tc.status); got != tc.want {
			t.Errorf("isHAErrorState(%q, %q) = %v, want %v", tc.state, tc.status, got, tc.want)
		}
	}

	guestTypes := []struct {
		in, fallback, want string
	}{
		{"", "qemu", "qemu"},
		{"vm", "lxc", "qemu"},
		{"QEMU", "lxc", "qemu"},
		{"container", "qemu", "lxc"},
		{"ct", "qemu", "lxc"},
		{"LXC", "qemu", "lxc"},
		{" snapshot ", "qemu", "snapshot"},
	}
	for _, tc := range guestTypes {
		if got := normalizeGuestType(tc.in, tc.fallback); got != tc.want {
			t.Errorf("normalizeGuestType(%q, %q) = %q, want %q", tc.in, tc.fallback, got, tc.want)
		}
	}
}

func TestSmallHelpers(t *testing.T) {
	if got := hostnameOf(hostcache.NodeRecord{ID: "id", Name: " name ", ShortName: "short"}); got != "name" {
		t.Errorf("hostnameOf(name) = %q", got)
	}
	if got := hostnameOf(hostcache.NodeRecord{ID: "id", ShortName: " short "}); got != "short" {
		t.Errorf("hostnameOf(shortName) = %q", got)
	}
	if got := hostnameOf(hostcache.NodeRecord{ID: "id"}); got != "id" {
		t.Errorf("hostnameOf(id) = %q", got)
	}
	if got := withHost("alpha", "   "); got != "" {
		t.Errorf("withHost(blank) = %q, want empty", got)
	}
	if got := withHost("alpha", " boom "); got != "alpha: boom" {
		t.Errorf("withHost = %q", got)
	}
	if got := cleanList([]string{" b ", "a", "b", "", "  "}); strings.Join(got, ",") != "a,b" {
		t.Errorf("cleanList = %+v", got)
	}
}

// countdownContext returns nil from Err for the first checks calls and then
// cancels, so each context guard inside Snapshot can be reached deterministically.
type countdownContext struct {
	context.Context
	checks int
}

func (c *countdownContext) Err() error {
	if c.checks <= 0 {
		return context.Canceled
	}
	c.checks--
	return nil
}

func TestSnapshotCancelsBetweenStoreReads(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{"endpoint":"https://pve.example:8006"}`)

	// 1: before the hosts read, 2: before the host loop, 3: after the section read.
	for _, checks := range []int{1, 2, 3} {
		ctx := &countdownContext{Context: context.Background(), checks: checks}
		if _, err := api.Snapshot(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("%d checks: err = %v, want context.Canceled", checks, err)
		}
	}
}

func TestSnapshotSectionReadError(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	if _, err := store.SQLDB().Exec(`DROP TABLE host_section_cache`); err != nil {
		t.Fatalf("drop section table: %v", err)
	}
	if _, err := api.Snapshot(context.Background()); err == nil || !strings.Contains(err.Error(), "read proxmox section for node-a") {
		t.Fatalf("Snapshot error = %v, want a proxmox section read error", err)
	}
}

func TestSnapshotSortsEqualHostnamesByID(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-b","name":"dup"}`)
	seedSection(t, store, "node-b", `{"endpoint":"https://b.example:8006"}`)
	seedHost(t, store, `{"id":"node-a","name":"dup"}`)
	seedSection(t, store, "node-a", `{"endpoint":"https://a.example:8006"}`)

	result, err := api.Snapshot(context.Background())
	if err != nil || len(result.Clusters) != 2 || result.Clusters[0].Endpoint != "https://a.example:8006" {
		t.Fatalf("Snapshot = %+v, %v; want both endpoints with a first", result.Clusters, err)
	}
}

func TestSnapshotHostAndClusterLimits(t *testing.T) {
	t.Run("host limit", func(t *testing.T) {
		api, store := newTestAPI(t)
		for i := 0; i <= maxHosts; i++ {
			id := fmt.Sprintf("node-%02d", i)
			seedHost(t, store, fmt.Sprintf(`{"id":%q,"name":%q}`, id, "host-"+id))
			seedSection(t, store, id, `{"endpoint":"https://pve.example:8006"}`)
		}
		result, err := api.Snapshot(context.Background())
		if err != nil {
			t.Fatalf("Snapshot: %v", err)
		}
		if len(result.Clusters) != 1 || len(result.Clusters[0].HostIDs) != maxHosts {
			t.Fatalf("clusters = %d hosts = %d, want one cluster with %d hosts", len(result.Clusters), len(result.Clusters[0].HostIDs), maxHosts)
		}
		requireWarnings(t, result.Warnings, "host limit reached (64): 1 host section(s) skipped")
	})

	t.Run("cluster limit", func(t *testing.T) {
		api, store := newTestAPI(t)
		for i := 0; i <= maxClusters; i++ {
			id := fmt.Sprintf("node-%02d", i)
			seedHost(t, store, fmt.Sprintf(`{"id":%q,"name":%q}`, id, "host-"+id))
			seedSection(t, store, id, fmt.Sprintf(`{"endpoint":"https://pve-%d.example:8006"}`, i))
		}
		result, err := api.Snapshot(context.Background())
		if err != nil {
			t.Fatalf("Snapshot: %v", err)
		}
		if len(result.Clusters) != maxClusters {
			t.Fatalf("clusters = %d, want %d", len(result.Clusters), maxClusters)
		}
		requireWarnings(t, result.Warnings, "cluster limit reached (8): 1 host section(s) skipped")
	})
}

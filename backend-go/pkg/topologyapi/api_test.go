package topologyapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/topology"
)

type topologyResponse struct {
	Success bool             `json:"success"`
	Nodes   []topology.Node  `json:"nodes"`
	Edges   []topology.Edge  `json:"edges"`
	Summary topology.Summary `json:"summary"`
	Error   string           `json:"error"`
}

func newTestAPI(t *testing.T) (*API, *hostcache.Store) {
	t.Helper()
	store, err := hostcache.Open(":memory:")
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

func getTopology(t *testing.T, api *API) (*httptest.ResponseRecorder, topologyResponse) {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodGet, "/api/topology", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	var body topologyResponse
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

func TestNewAPIRequiresStore(t *testing.T) {
	if _, err := NewAPI(Options{}); err == nil {
		t.Fatal("expected an error for a nil store")
	}
}

func TestTopologyGraphAggregatesCachedState(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha","shortName":"alpha","datacenter":"dc-1","ip":"10.0.0.5","tailscaleIp":"100.64.0.5"}`)
	seedHost(t, store, `{"id":"node-b","name":"beta","shortName":"beta","datacenter":"dc-2","ip":"10.0.0.6","tailscaleIp":"100.64.0.6"}`)

	if err := store.UpsertHostSection("node-a", "interfaces", json.RawMessage(
		`{"interfaces":[{"name":"eth0","ip":"10.0.0.5/24","mac":"aa:bb:cc:dd:ee:01"}]}`,
	)); err != nil {
		t.Fatalf("seed interfaces: %v", err)
	}
	if err := store.UpsertHostSection("node-a", "vms", json.RawMessage(
		`{"vms":[{"vmid":100,"name":"web","status":"RUNNING","vcpus":2,"ramGiB":4}]}`,
	)); err != nil {
		t.Fatalf("seed vms: %v", err)
	}
	if err := store.UpsertHostContainers("node-a", hostcache.ContainersUpdate{
		RootContainersJSON: json.RawMessage(`[{"id":"c1","name":"api","image":"nginx"}]`),
	}); err != nil {
		t.Fatalf("seed containers: %v", err)
	}
	if err := store.UpsertHostSection("node-a", "tailscale", json.RawMessage(
		`{"Peer":{"peer-b":{"HostName":"beta","DNSName":"beta.tailnet.ts.net.","TailscaleIPs":["100.64.0.6"]}}}`,
	)); err != nil {
		t.Fatalf("seed tailscale: %v", err)
	}
	if err := store.UpsertHostSection("node-b", "wireguard", json.RawMessage(
		`{"interfaces":[{"name":"wg0","peers":[{"publicKey":"key-b","allowedIps":["10.0.0.5/32"],"endpoint":"10.0.0.5:51820"}]}]}`,
	)); err != nil {
		t.Fatalf("seed wireguard: %v", err)
	}

	rec, body := getTopology(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/topology = %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content type = %q", ct)
	}
	if !body.Success {
		t.Fatalf("expected success, got %+v", body)
	}

	// 2 hosts + 1 VM + 1 container.
	if len(body.Nodes) != 4 {
		t.Fatalf("nodes = %+v, want 4", body.Nodes)
	}
	if got := body.Summary.NodesByKind; got["host"] != 2 || got["vm"] != 1 || got["container"] != 1 {
		t.Fatalf("nodesByKind = %+v", got)
	}
	// host-vm, host-container, tailscale link, wireguard link.
	if len(body.Edges) != 4 {
		t.Fatalf("edges = %+v, want 4", body.Edges)
	}
	if got := body.Summary.EdgesByKind; got["host-vm"] != 1 || got["host-container"] != 1 || got["network-link"] != 2 {
		t.Fatalf("edgesByKind = %+v", got)
	}
	for _, edge := range body.Edges {
		if edge.Kind == topology.EdgeNetworkLink && edge.Label != "tailscale" && edge.Label != "wireguard" {
			t.Fatalf("network link label = %+v", edge)
		}
	}
}

func TestTopologyGraphEmptyStore(t *testing.T) {
	api, _ := newTestAPI(t)

	rec, body := getTopology(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/topology = %d: %s", rec.Code, rec.Body.String())
	}
	if !body.Success || len(body.Nodes) != 0 || len(body.Edges) != 0 {
		t.Fatalf("unexpected empty-store payload: %+v", body)
	}
	if body.Summary.Nodes != 0 || body.Summary.Edges != 0 || body.Summary.Skipped != 0 {
		t.Fatalf("summary = %+v", body.Summary)
	}
}

func TestTopologyGraphToleratesMalformedBlobRows(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha","ip":"10.0.0.5"}`)
	seedHost(t, store, `{"id":"node-b","name":"beta"}`)

	// Opaque blobs written by other components can be corrupt or the wrong
	// shape; they must be ignored, not fail the graph.
	if err := store.UpsertHostSection("node-a", "interfaces", json.RawMessage(`{not json`)); err != nil {
		t.Fatalf("seed malformed interfaces: %v", err)
	}
	if err := store.UpsertHostSection("node-a", "vms", json.RawMessage(`{"vms":"nope"}`)); err != nil {
		t.Fatalf("seed malformed vms: %v", err)
	}
	if err := store.UpsertHostContainers("node-a", hostcache.ContainersUpdate{
		RootContainersJSON: json.RawMessage(`[not-json`),
	}); err != nil {
		t.Fatalf("seed malformed containers: %v", err)
	}
	if err := store.UpsertHostSection("node-a", "tailscale", json.RawMessage(`{"Peer":"nope"}`)); err != nil {
		t.Fatalf("seed malformed tailscale: %v", err)
	}
	if err := store.UpsertHostSection("node-a", "wireguard", json.RawMessage(`42`)); err != nil {
		t.Fatalf("seed malformed wireguard: %v", err)
	}

	// A bare array is the legacy shape for the interfaces section.
	if err := store.UpsertHostSection("node-b", "interfaces", json.RawMessage(
		`[{"name":"eth9","ip":"10.9.9.9/24","mac":"aa:bb:cc:dd:ee:99"}]`,
	)); err != nil {
		t.Fatalf("seed bare interfaces: %v", err)
	}

	rec, body := getTopology(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/topology = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Nodes) != 2 || len(body.Edges) != 0 {
		t.Fatalf("graph = %+v / %+v, want only the two hosts", body.Nodes, body.Edges)
	}
	beta, ok := nodeByName(body.Nodes, "beta")
	if !ok {
		t.Fatalf("beta host missing: %+v", body.Nodes)
	}
	if beta.IP != "10.9.9.9" || beta.MAC != "aa:bb:cc:dd:ee:99" {
		t.Fatalf("legacy bare-array interface not applied: %+v", beta)
	}
}

func TestTopologyGraphMethodNotAllowed(t *testing.T) {
	api, _ := newTestAPI(t)

	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodPost, "/api/topology", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/topology = %d, want 405", rec.Code)
	}
}

func TestTopologyGraphStoreErrorIsReported(t *testing.T) {
	api, store := newTestAPI(t)

	if err := store.SQLDB().Close(); err != nil {
		t.Fatalf("close store db: %v", err)
	}

	rec, _ := getTopology(t, api)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET /api/topology on closed store = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body["success"] != false || body["error"] == "" {
		t.Fatalf("error payload = %+v", body)
	}
}

func nodeByName(nodes []topology.Node, name string) (topology.Node, bool) {
	for _, n := range nodes {
		if n.Name == name {
			return n, true
		}
	}
	return topology.Node{}, false
}

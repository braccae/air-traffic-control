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

func TestTopologyGraphLinksNeighbors(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha","ip":"10.0.0.5"}`)
	seedHost(t, store, `{"id":"node-b","name":"beta","ip":"10.0.0.6"}`)

	// The interface section is what claims a host's MAC for neighbor
	// resolution.
	if err := store.UpsertHostSection("node-b", "interfaces", json.RawMessage(
		`{"interfaces":[{"name":"eth0","ip":"10.0.0.6/24","mac":"aa:bb:cc:dd:ee:02"}]}`,
	)); err != nil {
		t.Fatalf("seed interfaces: %v", err)
	}

	// node-a sees node-b through both ARP (MAC) and LLDP (management IP).
	if err := store.UpsertHostSection("node-a", "neighbors", json.RawMessage(
		`{"neighbors":[{"ip":"10.0.0.6","mac":"aa:bb:cc:dd:ee:02","dev":"eth0","family":"inet","state":"reachable"}],
		  "lldp":[{"localPort":"eth0","systemName":"switch1","chassisId":"aa:bb:cc:dd:ee:02","portId":"Gi0/1","mgmtIps":["10.0.0.6"]}],
		  "source":"ip neigh + optional lldpctl","readOnly":true}`,
	)); err != nil {
		t.Fatalf("seed neighbors: %v", err)
	}

	rec, body := getTopology(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/topology = %d: %s", rec.Code, rec.Body.String())
	}

	links := make(map[string]int)
	for _, edge := range body.Edges {
		if edge.Kind == topology.EdgeNetworkLink {
			links[edge.Label]++
			if edge.From != topology.HostNodeID("node-a") || edge.To != topology.HostNodeID("node-b") {
				t.Errorf("neighbor edge = %+v", edge)
			}
		}
	}
	if links["arp"] != 1 || links["lldp"] != 1 {
		t.Fatalf("network links = %+v, want one arp and one lldp edge: %+v", links, body.Edges)
	}
	if body.Summary.Skipped != 0 {
		t.Fatalf("skipped = %+v", body.Summary.SkippedByReason)
	}
}

func TestTopologyGraphNeighborsBareArray(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedHost(t, store, `{"id":"node-b","name":"beta","ip":"10.0.0.6"}`)
	if err := store.UpsertHostSection("node-b", "interfaces", json.RawMessage(
		`{"interfaces":[{"name":"eth0","ip":"10.0.0.6/24","mac":"aa:bb:cc:dd:ee:02"}]}`,
	)); err != nil {
		t.Fatalf("seed interfaces: %v", err)
	}

	// Legacy/foreign writers may store a bare array of ARP rows.
	if err := store.UpsertHostSection("node-a", "neighbors", json.RawMessage(
		`[{"ip":"10.0.0.6","mac":"aa:bb:cc:dd:ee:99"}]`,
	)); err != nil {
		t.Fatalf("seed neighbors: %v", err)
	}

	_, body := getTopology(t, api)
	if len(body.Edges) != 1 || body.Edges[0].Label != "arp" {
		t.Fatalf("edges = %+v, want one arp link resolved by IP", body.Edges)
	}
}

func TestTopologyGraphMalformedNeighborsSection(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha","ip":"10.0.0.5"}`)
	seedHost(t, store, `{"id":"node-b","name":"beta","ip":"10.0.0.6"}`)

	for _, blob := range []string{`{not json`, `{"neighbors":"nope"}`, `{"lldp":[{"chassisId":"aa:bb:cc:dd:ee:02","mgmtIps":"not-a-list"}]}`, `42`} {
		if err := store.UpsertHostSection("node-a", "neighbors", json.RawMessage(blob)); err != nil {
			t.Fatalf("seed neighbors %s: %v", blob, err)
		}
		rec, body := getTopology(t, api)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/topology (%s) = %d: %s", blob, rec.Code, rec.Body.String())
		}
		if len(body.Edges) != 0 {
			t.Fatalf("malformed %s produced edges: %+v", blob, body.Edges)
		}
	}
}

func TestTopologyGraphLinksCloudflareMeshPeers(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha","shortName":"alpha"}`)
	seedHost(t, store, `{"id":"node-b","name":"beta","shortName":"beta"}`)

	// The cached connection/cloudflaremesh read payload: peers are nested
	// under api and carry a name only, never an address.
	if err := store.UpsertHostSection("node-a", "cloudflaremesh", json.RawMessage(
		`{"plugin":"connection/cloudflaremesh","provider":"cloudflare-mesh",
		  "api":{"configured":true,"nodeName":"alpha","matched":true,
		         "peers":[{"id":"p1","name":" beta ","status":"active","online":true,"connections":2},
		                  {"id":"p2","name":"","status":"active"}],
		         "routes":[]}}`,
	)); err != nil {
		t.Fatalf("seed cloudflaremesh: %v", err)
	}

	_, body := getTopology(t, api)
	if len(body.Edges) != 1 {
		t.Fatalf("edges = %+v, want one cloudflare-mesh link", body.Edges)
	}
	edge := body.Edges[0]
	if edge.Kind != topology.EdgeNetworkLink || edge.Label != "cloudflare-mesh" ||
		edge.From != topology.HostNodeID("node-a") || edge.To != topology.HostNodeID("node-b") {
		t.Fatalf("edge = %+v", edge)
	}
	// The nameless peer is skipped, never linked.
	if body.Summary.Skipped != 1 {
		t.Fatalf("skipped = %+v, want the nameless peer only", body.Summary.SkippedByReason)
	}
}

func TestTopologyGraphToleratesMalformedCloudflareMeshSection(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedHost(t, store, `{"id":"node-b","name":"beta"}`)

	// An absent section contributes nothing.
	if _, body := getTopology(t, api); len(body.Edges) != 0 {
		t.Fatalf("absent section produced edges: %+v", body.Edges)
	}

	for _, blob := range []string{
		`{not json`,
		`{"api":{"peers":"nope"}}`,
		`{"api":{"peers":[{"name":""}]}}`,
		`42`,
	} {
		if err := store.UpsertHostSection("node-a", "cloudflaremesh", json.RawMessage(blob)); err != nil {
			t.Fatalf("seed cloudflaremesh %s: %v", blob, err)
		}
		rec, body := getTopology(t, api)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/topology (%s) = %d: %s", blob, rec.Code, rec.Body.String())
		}
		if len(body.Edges) != 0 {
			t.Fatalf("malformed %s produced edges: %+v", blob, body.Edges)
		}
	}
}

func TestDecodeCloudflareMeshPeersTolerant(t *testing.T) {
	apiPayload := decodeCloudflareMeshPeers("node-a", json.RawMessage(
		`{"api":{"peers":[{"id":"p1","name":" beta "}]}}`,
	))
	if len(apiPayload) != 1 {
		t.Fatalf("api payload = %+v, want 1 record", apiPayload)
	}
	if apiPayload[0].NodeID != "node-a" || apiPayload[0].Source != topology.SourceCloudflareMesh ||
		apiPayload[0].Name != "beta" || len(apiPayload[0].IPs) != 0 {
		t.Fatalf("record = %+v", apiPayload[0])
	}

	envelope := decodeCloudflareMeshPeers("node-a", json.RawMessage(`{"peers":[{"name":"gamma"}]}`))
	if len(envelope) != 1 || envelope[0].Name != "gamma" {
		t.Fatalf("envelope = %+v", envelope)
	}

	array := decodeCloudflareMeshPeers("node-a", json.RawMessage(`[{"name":"delta"}]`))
	if len(array) != 1 || array[0].Name != "delta" {
		t.Fatalf("array = %+v", array)
	}

	if rows := decodeCloudflareMeshPeers("node-a", json.RawMessage(`{not json`)); len(rows) != 0 {
		t.Fatalf("malformed = %+v", rows)
	}
	if rows := decodeCloudflareMeshPeers("node-a", nil); len(rows) != 0 {
		t.Fatalf("nil = %+v", rows)
	}
}

func TestDecodeNeighborsTolerant(t *testing.T) {
	got := decodeNeighbors("node-a", json.RawMessage(
		`{"neighbors":[{"ip":" 10.0.0.6 ","mac":"AA:BB:CC:DD:EE:02"}],"lldp":[{"chassisId":"aa:bb:cc:dd:ee:03","mgmtIps":["","10.0.0.7"]},{"chassisId":"not-a-mac","mgmtIps":[]}]}`,
	))
	if len(got) != 3 {
		t.Fatalf("records = %+v, want 3", got)
	}
	if got[0].Source != topology.SourceARP || got[0].IP != "10.0.0.6" || got[0].MAC != "AA:BB:CC:DD:EE:02" {
		t.Errorf("arp = %+v", got[0])
	}
	if got[1].Source != topology.SourceLLDP || got[1].IP != "10.0.0.7" || got[1].MAC != "aa:bb:cc:dd:ee:03" {
		t.Errorf("lldp = %+v", got[1])
	}
	if got[2].MAC != "" {
		t.Errorf("non-MAC chassis id must be dropped: %+v", got[2])
	}
	if rows := decodeNeighbors("node-a", json.RawMessage(`[]`)); len(rows) != 0 {
		t.Errorf("empty array = %+v", rows)
	}
	if rows := decodeNeighbors("node-a", nil); len(rows) != 0 {
		t.Errorf("nil = %+v", rows)
	}
}

package topologyapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/topology"
)

// requireTopologyError asserts the handler answered 500 with the standard
// error payload and that its message contains want.
func requireTopologyError(t *testing.T, rec *httptest.ResponseRecorder, want string) {
	t.Helper()
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET /api/topology = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	if body["success"] != false {
		t.Fatalf("error payload = %+v", body)
	}
	msg, _ := body["error"].(string)
	if !strings.Contains(msg, want) {
		t.Fatalf("error = %q, want it to contain %q", msg, want)
	}
}

// failSectionRead keeps the real host_section_cache rows but swaps the table
// for a view whose data_json raises a JSON error for one section only. Every
// other section still reads normally, so the targeted read arm of Snapshot is
// the only one that can fail.
func failSectionRead(t *testing.T, store *hostcache.Store, section string) {
	t.Helper()
	for _, stmt := range []string{
		`ALTER TABLE host_section_cache RENAME TO host_section_cache_real`,
		fmt.Sprintf(`CREATE VIEW host_section_cache AS
			SELECT host_id, section,
			       CASE WHEN section = '%s' THEN json('broken') ELSE data_json END AS data_json,
			       updated_at
			FROM host_section_cache_real`, section),
	} {
		if _, err := store.SQLDB().Exec(stmt); err != nil {
			t.Fatalf("inject %s read fault: %v", section, err)
		}
	}
}

// TestTopologyGraphSectionReadErrors forces each per-section store read to fail
// on its own and asserts Snapshot reports that section by name instead of
// serving a partial graph.
func TestTopologyGraphSectionReadErrors(t *testing.T) {
	tests := []struct {
		name    string
		section string // cached section whose read is poisoned
		drop    string // table dropped instead of poisoning a section
		wantErr string
	}{
		{name: "interfaces", section: "interfaces", wantErr: "read interfaces section for node-a"},
		{name: "vms", section: "vms", wantErr: "read vms section for node-a"},
		{name: "containers", drop: "host_containers_cache", wantErr: "read containers for node-a"},
		{name: "tailscale", section: "tailscale", wantErr: "read tailscale section for node-a"},
		{name: "wireguard", section: "wireguard", wantErr: "read wireguard section for node-a"},
		{name: "cloudflaremesh", section: "cloudflaremesh", wantErr: "read cloudflaremesh section for node-a"},
		{name: "neighbors", section: "neighbors", wantErr: "read neighbors section for node-a"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			api, store := newTestAPI(t)
			seedHost(t, store, `{"id":"node-a","name":"alpha"}`)

			if tc.drop != "" {
				if _, err := store.SQLDB().Exec(`DROP TABLE ` + tc.drop); err != nil {
					t.Fatalf("drop %s: %v", tc.drop, err)
				}
			} else {
				// The row must exist: the view's CASE is only evaluated for
				// the row the WHERE clause selects.
				if err := store.UpsertHostSection("node-a", tc.section, json.RawMessage(`{"seeded":true}`)); err != nil {
					t.Fatalf("seed %s section: %v", tc.section, err)
				}
				failSectionRead(t, store, tc.section)
			}

			rec, _ := getTopology(t, api)
			requireTopologyError(t, rec, tc.wantErr)
		})
	}
}

// TestTopologyGraphResolvesPeerDirectIP asserts the ip field kept by
// decodePeers really reaches the graph: a peer entry whose only address is the
// direct ip resolves to the matching host node.
func TestTopologyGraphResolvesPeerDirectIP(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha","ip":"10.0.0.5"}`)
	seedHost(t, store, `{"id":"node-b","name":"beta","tailscaleIp":"100.64.0.6"}`)

	if err := store.UpsertHostSection("node-a", "tailscale", json.RawMessage(
		`[{"ip":"100.64.0.6"}]`,
	)); err != nil {
		t.Fatalf("seed tailscale: %v", err)
	}

	_, body := getTopology(t, api)
	if len(body.Edges) != 1 {
		t.Fatalf("edges = %+v, want one network link", body.Edges)
	}
	edge := body.Edges[0]
	if edge.Kind != topology.EdgeNetworkLink || edge.Label != "tailscale" ||
		edge.From != topology.HostNodeID("node-a") || edge.To != topology.HostNodeID("node-b") {
		t.Fatalf("edge = %+v", edge)
	}
}

func TestDecodePeersEmptyRaw(t *testing.T) {
	if got := decodePeers("node-a", topology.SourceTailscale, nil); got != nil {
		t.Fatalf("decodePeers(nil) = %+v, want nil", got)
	}
	if got := decodePeers("node-a", topology.SourceTailscale, json.RawMessage{}); got != nil {
		t.Fatalf("decodePeers(empty) = %+v, want nil", got)
	}
}

// TestDecodePeersMergesEveryShape feeds one blob carrying all three known peer
// shapes in a single call: the generic envelope, the WireGuard interfaces
// payload and the Tailscale Peer map. Records keep the merge order and the
// Tailscale peers are sorted by key so the output is deterministic.
func TestDecodePeersMergesEveryShape(t *testing.T) {
	raw := json.RawMessage(`{
		"peers":[{"hostName":"envelope-peer"}],
		"interfaces":[{"name":"wg0","peers":[{"publicKey":"wg-peer","endpoint":"10.0.0.9:51820"}]}],
		"Peer":{
			"ts-z":{"hostName":"zeta","tailscaleIps":["100.64.0.10"]},
			"ts-a":{"hostName":"alpha","tailscaleIps":["100.64.0.11"]}
		}
	}`)

	got := decodePeers("node-a", topology.SourceWireguard, raw)
	names := make([]string, 0, len(got))
	for _, peer := range got {
		names = append(names, peer.Name)
	}
	want := []string{"envelope-peer", "10.0.0.9", "alpha", "zeta"}
	if !slices.Equal(names, want) {
		t.Fatalf("peer names = %v, want %v", names, want)
	}
	for _, peer := range got {
		if peer.NodeID != "node-a" || peer.Source != topology.SourceWireguard {
			t.Fatalf("peer identity = %+v", peer)
		}
	}
	// The Tailscale peers keep their real addresses.
	if !slices.Equal(got[2].IPs, []string{"100.64.0.11"}) || !slices.Equal(got[3].IPs, []string{"100.64.0.10"}) {
		t.Fatalf("tailscale peer ips = %v / %v", got[2].IPs, got[3].IPs)
	}
}

func TestDecodePeersWireGuardInterfaces(t *testing.T) {
	got := decodePeers("node-a", topology.SourceWireguard, json.RawMessage(
		`{"interfaces":[{"name":"wg0","peers":[{"publicKey":"key-a","endpoint":"10.0.0.9:51820"}]}]}`,
	))
	if len(got) != 1 {
		t.Fatalf("wireguard peers = %+v, want 1", got)
	}
	peer := got[0]
	if peer.NodeID != "node-a" || peer.Source != topology.SourceWireguard {
		t.Fatalf("peer identity = %+v", peer)
	}
	// No host name fields: the endpoint host is the best identity available.
	if peer.Name != "10.0.0.9" || peer.Endpoint != "10.0.0.9:51820" {
		t.Fatalf("peer = %+v", peer)
	}
}

func TestDecodePeersKeepsPeerAddresses(t *testing.T) {
	got := decodePeers("node-a", topology.SourceTailscale, json.RawMessage(
		`[{"hostName":" peer-a ","ip":" 10.0.0.7 ","tailscaleIp":"100.64.0.7","ips":["10.0.0.8"],"tailscaleIps":["100.64.0.8"],"allowedIps":["10.0.0.9/32"]}]`,
	))
	if len(got) != 1 {
		t.Fatalf("peers = %+v, want 1", got)
	}
	if got[0].Name != "peer-a" {
		t.Fatalf("name = %q", got[0].Name)
	}
	want := []string{"10.0.0.7", "100.64.0.7", "10.0.0.8", "100.64.0.8", "10.0.0.9/32"}
	if !slices.Equal(got[0].IPs, want) {
		t.Fatalf("ips = %v, want %v", got[0].IPs, want)
	}
}

// TestDecodeCloudflareMeshPeersMergesShapes feeds one blob with both known
// shapes: the generic envelope first, then the plugin's api-nested payload.
func TestDecodeCloudflareMeshPeersMergesShapes(t *testing.T) {
	got := decodeCloudflareMeshPeers("node-a", json.RawMessage(
		`{"peers":[{"name":"envelope"}],"api":{"peers":[{"name":" api-peer "}]}}`,
	))
	if len(got) != 2 {
		t.Fatalf("peers = %+v, want 2", got)
	}
	if got[0].Name != "envelope" || got[1].Name != "api-peer" {
		t.Fatalf("peer names = %q / %q", got[0].Name, got[1].Name)
	}
	for _, peer := range got {
		if peer.NodeID != "node-a" || peer.Source != topology.SourceCloudflareMesh {
			t.Fatalf("peer identity = %+v", peer)
		}
	}
}

func TestDecodeListOrEnvelopeEmptyRaw(t *testing.T) {
	list, ok := decodeListOrEnvelope[peerEntry](nil, "peers")
	if ok || list != nil {
		t.Fatalf("decodeListOrEnvelope(nil) = %+v, %v, want nil, false", list, ok)
	}
	list, ok = decodeListOrEnvelope[peerEntry](json.RawMessage{}, "peers")
	if ok || list != nil {
		t.Fatalf("decodeListOrEnvelope(empty) = %+v, %v, want nil, false", list, ok)
	}
}

func TestSplitListStringFallback(t *testing.T) {
	if got := splitList(json.RawMessage(`"10.0.0.1, 10.0.0.2"`)); !slices.Equal(got, []string{"10.0.0.1", "10.0.0.2"}) {
		t.Fatalf("comma string = %v", got)
	}
	// One rune per separator arm: comma, space and tab.
	if got := splitList(json.RawMessage(`"a,b c\td"`)); !slices.Equal(got, []string{"a", "b", "c", "d"}) {
		t.Fatalf("mixed separators = %v", got)
	}
	if got := splitList(json.RawMessage(`123`)); got != nil {
		t.Fatalf("number = %v, want nil", got)
	}
}

func TestEndpointHostWithoutUsableColon(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"host", "host"},
		{":51820", ":51820"},
		{"  host  ", "host"},
	} {
		if got := endpointHost(tc.in); got != tc.want {
			t.Fatalf("endpointHost(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

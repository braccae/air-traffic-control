package nodeapi

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

// fabricatedSpecSentinels are values the old non-baseline normalizer invented
// for hardware nobody measured. They must never appear in a node list.
var fabricatedSpecSentinels = []string{
	"x86_64 Host Node",
	"Standard Server Platform",
	"UEFI",
	"N/A",
	"Standard",
	"Enabled",
}

func fetchNodes(t *testing.T, serverURL string) (string, []map[string]any) {
	t.Helper()
	resp, err := http.Get(serverURL + "/api/nodes")
	if err != nil {
		t.Fatalf("GET /api/nodes: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/nodes status = %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read /api/nodes body: %v", err)
	}
	var nodes []map[string]any
	if err := json.Unmarshal(body, &nodes); err != nil {
		t.Fatalf("decode /api/nodes: %v (%s)", err, body)
	}
	return string(body), nodes
}

func specsOf(t *testing.T, node map[string]any) map[string]any {
	t.Helper()
	specs, ok := node["specs"].(map[string]any)
	if !ok || specs == nil {
		t.Fatalf("node %v has no specs object", node["id"])
	}
	return specs
}

// TestGETNodesDoesNotFabricateSpecsForNonBaselineNode is the item 477
// regression: a stored non-baseline node with no specs must come back with the
// honest empty shape, never invented hardware.
func TestGETNodesDoesNotFabricateSpecsForNonBaselineNode(t *testing.T) {
	server, store, _, _ := setupTestServer(t, nil)

	legacyJSON := `{"id":"node-custom-legacy","name":"custom-server","ip":"192.168.1.90"}`
	if err := store.UpsertHost(hostcache.NodeRecord{
		ID:       "node-custom-legacy",
		Name:     "custom-server",
		IP:       "192.168.1.90",
		NodeJSON: json.RawMessage(legacyJSON),
	}); err != nil {
		t.Fatalf("UpsertHost: %v", err)
	}

	raw, nodes := fetchNodes(t, server.URL)
	if len(nodes) != 1 {
		t.Fatalf("expected 1 node, got %d", len(nodes))
	}

	specs := specsOf(t, nodes[0])
	for _, key := range []string{"cpu", "motherboard", "bios", "ipmi", "ecc", "secureBoot", "iommu"} {
		v, ok := specs[key]
		if !ok {
			t.Errorf("specs.%s missing", key)
			continue
		}
		if v != "" {
			t.Errorf("specs.%s = %v, want empty", key, v)
		}
	}
	for _, key := range []string{"vcpus", "ramGiB"} {
		v, ok := specs[key]
		if !ok {
			t.Errorf("specs.%s missing", key)
			continue
		}
		if v != float64(0) {
			t.Errorf("specs.%s = %v, want 0", key, v)
		}
	}

	for _, sentinel := range fabricatedSpecSentinels {
		if strings.Contains(raw, sentinel) {
			t.Errorf("response contains fabricated value %q: %s", sentinel, raw)
		}
	}
}

// TestGETNodesPreservesWindowsHardwareTestSpecs covers the hwtest-win shape: a
// failed probe leaves several fields empty or Unknown, and the node list must
// return them untouched instead of Standard/Enabled.
func TestGETNodesPreservesWindowsHardwareTestSpecs(t *testing.T) {
	server, store, _, _ := setupTestServer(t, nil)

	nodeJSON := `{"id":"hwtest-win","name":"hwtest-win","ip":"100.64.0.20","nodeType":"windows",` +
		`"specs":{"cpu":"AMD Ryzen 3 PRO 3200G","vcpus":2,"ramGiB":4,"motherboard":"",` +
		`"bios":"SeaBIOS rel-1.17.0","ipmi":"","ecc":"","secureBoot":"","iommu":"Unknown"}}`
	if err := store.UpsertHost(hostcache.NodeRecord{
		ID:       "hwtest-win",
		Name:     "hwtest-win",
		NodeJSON: json.RawMessage(nodeJSON),
	}); err != nil {
		t.Fatalf("UpsertHost: %v", err)
	}

	raw, nodes := fetchNodes(t, server.URL)
	if len(nodes) != 1 {
		t.Fatalf("expected 1 node, got %d", len(nodes))
	}
	specs := specsOf(t, nodes[0])

	wantStrings := map[string]string{
		"cpu":         "AMD Ryzen 3 PRO 3200G",
		"motherboard": "",
		"bios":        "SeaBIOS rel-1.17.0",
		"ipmi":        "",
		"ecc":         "",
		"secureBoot":  "",
		"iommu":       "Unknown",
	}
	for key, want := range wantStrings {
		if got, _ := specs[key].(string); got != want {
			t.Errorf("specs.%s = %q, want %q", key, got, want)
		}
	}
	if specs["vcpus"] != float64(2) || specs["ramGiB"] != float64(4) {
		t.Errorf("vcpus/ramGiB = %v/%v, want 2/4", specs["vcpus"], specs["ramGiB"])
	}
	if specs["iommu"] == "Enabled" {
		t.Errorf("specs.iommu = Enabled, want the probed Unknown")
	}
	if specs["secureBoot"] == "Enabled" {
		t.Errorf("specs.secureBoot = Enabled, want empty")
	}
	for _, sentinel := range fabricatedSpecSentinels {
		if strings.Contains(raw, sentinel) {
			t.Errorf("response contains fabricated value %q: %s", sentinel, raw)
		}
	}
}

// TestGETNodesNormalizesInvalidSpecCounts keeps the numeric contract: junk,
// zero or negative counts collapse to 0, positive counts survive verbatim.
func TestGETNodesNormalizesInvalidSpecCounts(t *testing.T) {
	server, store, _, _ := setupTestServer(t, nil)

	records := map[string]string{
		"node-counts-bad":   `{"id":"node-counts-bad","name":"counts-bad","specs":{"vcpus":"eight","ramGiB":-4}}`,
		"node-counts-zero":  `{"id":"node-counts-zero","name":"counts-zero","specs":{"vcpus":0,"ramGiB":0}}`,
		"node-counts-good":  `{"id":"node-counts-good","name":"counts-good","specs":{"vcpus":8,"ramGiB":16}}`,
		"node-counts-float": `{"id":"node-counts-float","name":"counts-float","specs":{"vcpus":2.5,"ramGiB":"3.5"}}`,
	}
	for id, nodeJSON := range records {
		if err := store.UpsertHost(hostcache.NodeRecord{
			ID:       id,
			Name:     id,
			NodeJSON: json.RawMessage(nodeJSON),
		}); err != nil {
			t.Fatalf("UpsertHost(%s): %v", id, err)
		}
	}

	_, nodes := fetchNodes(t, server.URL)
	byID := make(map[string]map[string]any, len(nodes))
	for _, n := range nodes {
		id, _ := n["id"].(string)
		byID[id] = n
	}

	for id, want := range map[string][2]any{
		"node-counts-bad":   {float64(0), float64(0)},
		"node-counts-zero":  {float64(0), float64(0)},
		"node-counts-good":  {float64(8), float64(16)},
		"node-counts-float": {float64(2.5), "3.5"},
	} {
		specs := specsOf(t, byID[id])
		got := [2]any{specs["vcpus"], specs["ramGiB"]}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s vcpus/ramGiB = %v, want %v", id, got, want)
		}
	}
}

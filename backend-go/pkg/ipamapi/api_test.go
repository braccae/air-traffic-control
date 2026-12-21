package ipamapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/ipam"
)

type ipamResponse struct {
	Success   bool            `json:"success"`
	Addresses []ipam.Address  `json:"addresses"`
	Conflicts []ipam.Conflict `json:"conflicts"`
	Subnets   []ipam.Subnet   `json:"subnets"`
	Summary   ipam.Summary    `json:"summary"`
	Error     string          `json:"error"`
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

func getIPAM(t *testing.T, api *API) (*httptest.ResponseRecorder, ipamResponse) {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodGet, "/api/ipam", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	var body ipamResponse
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

func TestIPAMMapAggregatesCachedSourcesAndConflicts(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha","shortName":"alpha","datacenter":"dc-1","ip":"10.0.0.5","tailscaleIp":"100.64.0.5"}`)
	seedHost(t, store, `{"id":"node-b","name":"beta","shortName":"beta","datacenter":"dc-2","ip":"10.0.0.5"}`)

	if err := store.UpsertHostSection("node-a", "interfaces", json.RawMessage(
		`{"interfaces":[{"name":"eth0","ip":"10.0.0.5/24","mac":"aa:bb:cc:dd:ee:01"},{"name":"eth1","ip":"10.0.1.5/24","mac":"aa:bb:cc:dd:ee:02"}]}`,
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

	rec, body := getIPAM(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ipam = %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content type = %q", ct)
	}
	if !body.Success {
		t.Fatalf("expected success, got %+v", body)
	}

	// 2 host claims + 1 tailscale + 2 interface claims.
	if len(body.Addresses) != 5 {
		t.Fatalf("addresses = %d, want 5: %+v", len(body.Addresses), body.Addresses)
	}
	if got := body.Summary.BySource; got["host"] != 2 || got["tailscale"] != 1 || got["interface"] != 2 {
		t.Fatalf("bySource = %+v", got)
	}
	if body.Summary.Total != 5 {
		t.Fatalf("summary total = %d", body.Summary.Total)
	}

	// 10.0.0.5 is claimed by alpha (host + eth0) and beta (host).
	if len(body.Conflicts) != 1 {
		t.Fatalf("conflicts = %+v, want one", body.Conflicts)
	}
	if c := body.Conflicts[0]; c.Kind != "ip" || c.Value != "10.0.0.5" || len(c.Owners) != 2 {
		t.Fatalf("conflict = %+v", c)
	}

	// The VM and container entries carry no address: counted, never invented.
	if body.Summary.Skipped != 2 {
		t.Fatalf("summary skipped = %d, want 2", body.Summary.Skipped)
	}
	if len(body.Summary.SkippedByReason) != 1 || body.Summary.SkippedByReason[0].Reason != ipam.SkipEmptyIP {
		t.Fatalf("skipped reasons = %+v", body.Summary.SkippedByReason)
	}

	// Both interface prefixes are served as subnets, deduplicated and counted.
	if len(body.Subnets) != 2 {
		t.Fatalf("subnets = %+v, want 10.0.0.0/24 and 10.0.1.0/24", body.Subnets)
	}
	if body.Subnets[0].CIDR != "10.0.0.0/24" || body.Subnets[1].CIDR != "10.0.1.0/24" {
		t.Fatalf("subnets = %+v", body.Subnets)
	}
	if body.Subnets[0].ObservedUsed != 3 { // host+interface 10.0.0.5, host beta 10.0.0.5
		t.Fatalf("10.0.0.0/24 = %+v", body.Subnets[0])
	}
	if body.Summary.SubnetCount != 2 || body.Summary.TruncatedSubnets != 0 {
		t.Fatalf("summary = %+v", body.Summary)
	}
}

func TestIPAMMapEmptyStore(t *testing.T) {
	api, _ := newTestAPI(t)

	rec, body := getIPAM(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ipam = %d: %s", rec.Code, rec.Body.String())
	}
	if !body.Success || len(body.Addresses) != 0 || len(body.Conflicts) != 0 || len(body.Subnets) != 0 {
		t.Fatalf("unexpected empty-store payload: %+v", body)
	}
	if body.Summary.Total != 0 || body.Summary.ConflictCount != 0 || body.Summary.Skipped != 0 {
		t.Fatalf("summary = %+v", body.Summary)
	}
	if body.Summary.SubnetCount != 0 || body.Summary.TruncatedSubnets != 0 {
		t.Fatalf("summary = %+v", body.Summary)
	}
}

func TestIPAMMapToleratesMalformedBlobRows(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha","ip":"10.0.0.5"}`)
	seedHost(t, store, `{"id":"node-b","name":"beta"}`)

	// Opaque blobs written by other components can be corrupt or the wrong
	// shape; they must be ignored, not fail the map.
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

	// A bare array is the legacy shape for the interfaces section.
	if err := store.UpsertHostSection("node-b", "interfaces", json.RawMessage(
		`[{"name":"eth9","ip":"10.9.9.9/24","mac":"aa:bb:cc:dd:ee:99"}]`,
	)); err != nil {
		t.Fatalf("seed bare interfaces: %v", err)
	}

	rec, body := getIPAM(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ipam = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Addresses) != 2 {
		t.Fatalf("addresses = %+v, want host + legacy interface", body.Addresses)
	}
	found := false
	for _, a := range body.Addresses {
		if a.IP == "10.9.9.9" && a.Source == ipam.SourceInterface && a.Interface == "eth9" {
			found = true
		}
	}
	if !found {
		t.Fatalf("legacy bare-array interface missing: %+v", body.Addresses)
	}
	// Only the legacy bare-array interface carries a prefix; the malformed
	// blobs contribute no subnet.
	if len(body.Subnets) != 1 || body.Subnets[0].CIDR != "10.9.9.0/24" {
		t.Fatalf("subnets = %+v, want only 10.9.9.0/24", body.Subnets)
	}
}

func TestIPAMMapMethodNotAllowed(t *testing.T) {
	api, _ := newTestAPI(t)

	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodPost, "/api/ipam", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/ipam = %d, want 405", rec.Code)
	}
}

func TestIPAMMapStoreErrorIsReported(t *testing.T) {
	api, store := newTestAPI(t)

	if err := store.SQLDB().Close(); err != nil {
		t.Fatalf("close store db: %v", err)
	}

	rec, _ := getIPAM(t, api)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET /api/ipam on closed store = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body["success"] != false || body["error"] == "" {
		t.Fatalf("error payload = %+v", body)
	}
}

func TestIPAMMapShowsCachedDHCPLeases(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	if err := store.UpsertHostSection("node-a", "dhcpdns", json.RawMessage(
		`{"leases":[{"ip":"192.168.1.50","mac":"aa:bb:cc:dd:ee:ff","hostname":"printer","expiresAt":"2999-01-01T00:00:00Z"}]}`,
	)); err != nil {
		t.Fatalf("seed dhcpdns: %v", err)
	}

	rec, body := getIPAM(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ipam = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Addresses) != 1 {
		t.Fatalf("addresses = %+v, want the cached lease", body.Addresses)
	}
	lease := body.Addresses[0]
	if lease.Source != ipam.SourceLease || lease.Owner != "printer" || lease.MAC != "aa:bb:cc:dd:ee:ff" || lease.NodeID != "node-a" {
		t.Fatalf("lease address = %+v", lease)
	}
	if body.Summary.BySource["lease"] != 1 {
		t.Fatalf("bySource = %+v, want one lease", body.Summary.BySource)
	}
}

func TestIPAMMapToleratesMalformedDHCPDNSSection(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	if err := store.UpsertHostSection("node-a", "dhcpdns", json.RawMessage(`{not json`)); err != nil {
		t.Fatalf("seed malformed dhcpdns: %v", err)
	}

	rec, body := getIPAM(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ipam = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Addresses) != 0 {
		t.Fatalf("addresses = %+v, want none from a malformed section", body.Addresses)
	}
}

func TestIPAMMapKeepsGoodLeaseWhenSiblingIsMalformed(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	// A bare array with one wrong-typed element: only that element is lost.
	if err := store.UpsertHostSection("node-a", "dhcpdns", json.RawMessage(
		`[{"ip":7,"hostname":"broken"},{"ip":"192.168.1.51","mac":"aa:bb:cc:dd:ee:01","hostname":"nas"}]`,
	)); err != nil {
		t.Fatalf("seed dhcpdns: %v", err)
	}

	rec, body := getIPAM(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ipam = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Addresses) != 1 || body.Addresses[0].IP != "192.168.1.51" || body.Addresses[0].Owner != "nas" {
		t.Fatalf("addresses = %+v, want only the valid lease", body.Addresses)
	}
}

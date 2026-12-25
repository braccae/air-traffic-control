package ipamapi

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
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
	Discovery ipam.Discovery  `json:"discovery"`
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

func TestIPAMMapReconcilesCachedNeighbors(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha","ip":"192.168.1.10"}`)
	if err := store.UpsertHostSection("node-a", "interfaces", json.RawMessage(
		`{"interfaces":[{"name":"eth0","ip":"192.168.1.10/24","mac":"aa:bb:cc:dd:ee:01"},{"name":"eth0.10","ip":"192.168.1.12/24","mac":"aa:bb:cc:dd:ee:02"}]}`,
	)); err != nil {
		t.Fatalf("seed interfaces: %v", err)
	}
	// The plugin envelope: neighbor rows plus an LLDP identity row.
	if err := store.UpsertHostSection("node-a", "neighbors", json.RawMessage(
		`{"neighbors":[{"ip":"192.168.1.10","mac":"aa:bb:cc:dd:ee:01","dev":"eth0","state":"reachable"},{"ip":"192.168.1.50","mac":"11:22:33:44:55:66","state":"stale"}],"lldp":[{"chassisId":"aa:bb:cc:dd:ee:99","mgmtIps":["192.168.1.90"]}]}`,
	)); err != nil {
		t.Fatalf("seed neighbors: %v", err)
	}

	rec, body := getIPAM(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ipam = %d: %s", rec.Code, rec.Body.String())
	}
	d := body.Discovery
	if d.Summary.NeighborCount != 2 || d.Summary.KnownCount != 1 || d.Summary.LLDPCount != 1 || d.Summary.UnknownCount != 2 {
		t.Fatalf("discovery summary = %+v", d.Summary)
	}
	if len(d.UnknownDevices) != 2 {
		t.Fatalf("unknown devices = %+v", d.UnknownDevices)
	}
	device := findDiscovered(d.UnknownDevices, "192.168.1.50")
	if device == nil || device.MAC != "11:22:33:44:55:66" || device.State != "stale" {
		t.Fatalf("unknown device = %+v", device)
	}
	if device.Segment != "192.168.1.0/24" || device.VLAN != 10 {
		t.Fatalf("unknown device segment = %q vlan = %d, want 192.168.1.0/24 vlan 10", device.Segment, device.VLAN)
	}
	if len(device.SeenBy) != 1 || device.SeenBy[0] != "alpha" {
		t.Fatalf("seenBy = %v, want [alpha]", device.SeenBy)
	}
	lldpDevice := findDiscovered(d.UnknownDevices, "192.168.1.90")
	if lldpDevice == nil || lldpDevice.MAC != "aa:bb:cc:dd:ee:99" || !reflect.DeepEqual(lldpDevice.SeenBy, []string{"alpha"}) {
		t.Fatalf("lldp device = %+v", lldpDevice)
	}
	if lldpDevice.Segment != "192.168.1.0/24" || lldpDevice.VLAN != 10 {
		t.Fatalf("lldp device segment = %q vlan = %d, want 192.168.1.0/24 vlan 10", lldpDevice.Segment, lldpDevice.VLAN)
	}
}

func findDiscovered(devices []ipam.DiscoveredDevice, ip string) *ipam.DiscoveredDevice {
	for i := range devices {
		if devices[i].IP == ip {
			return &devices[i]
		}
	}
	return nil
}

func TestIPAMMapToleratesMalformedNeighborRows(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	// A bare array with one wrong-typed element: only that element is lost.
	if err := store.UpsertHostSection("node-a", "neighbors", json.RawMessage(
		`[{"ip":7,"mac":"broken"},{"ip":"192.168.1.51","mac":"aa:bb:cc:dd:ee:03","state":"reachable"}]`,
	)); err != nil {
		t.Fatalf("seed neighbors: %v", err)
	}
	// A corrupt blob contributes nothing instead of failing the map.
	if err := store.UpsertHostSection("node-b", "neighbors", json.RawMessage(`{not json`)); err != nil {
		t.Fatalf("seed malformed neighbors: %v", err)
	}

	rec, body := getIPAM(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ipam = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Discovery.UnknownDevices) != 1 || body.Discovery.UnknownDevices[0].IP != "192.168.1.51" {
		t.Fatalf("unknown devices = %+v, want only the valid row", body.Discovery.UnknownDevices)
	}
}

func TestDecodeNeighborsEmptyBlob(t *testing.T) {
	if neighbors, lldp := decodeNeighbors("node-a", nil); neighbors != nil || lldp != nil {
		t.Fatalf("decodeNeighbors(nil) = %+v, %+v, want nil", neighbors, lldp)
	}
	if got := decodeLeases("node-a", nil); got != nil {
		t.Fatalf("decodeLeases(nil) = %+v, want nil", got)
	}
}

// TestSnapshotSectionReadErrorsForLeasesAndNeighbors injects a read fault for
// one section at a time (a view whose CASE raises on that section) so the
// dhcpdns and neighbors error paths return the wrapped error like the others.
func TestSnapshotSectionReadErrorsForLeasesAndNeighbors(t *testing.T) {
	for _, section := range []string{"dhcpdns", "neighbors"} {
		t.Run(section, func(t *testing.T) {
			api, store := newTestAPI(t)
			seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
			if err := store.UpsertHostSection("node-a", section, json.RawMessage(`{}`)); err != nil {
				t.Fatalf("seed %s: %v", section, err)
			}

			for _, stmt := range []string{
				`ALTER TABLE host_section_cache RENAME TO host_section_cache_real`,
				`CREATE VIEW host_section_cache AS
				   SELECT host_id, section,
				          CASE WHEN section = '` + section + `' THEN json('broken') ELSE data_json END AS data_json,
				          updated_at
				   FROM host_section_cache_real`,
			} {
				if _, err := store.SQLDB().Exec(stmt); err != nil {
					t.Fatalf("inject %s read fault: %v", section, err)
				}
			}

			rec, _ := getIPAM(t, api)
			requireErrorBody(t, rec, "read "+section+" section for node-a")
		})
	}
}

var ipamExportColumnsWant = []string{
	"ip", "mac", "hostname", "owner", "source",
	"node_id", "node", "datacenter", "subnet", "conflict",
}

func readExportCSV(t *testing.T, body string) [][]string {
	t.Helper()
	rows, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	if err != nil {
		t.Fatalf("parse export CSV %q: %v", body, err)
	}
	return rows
}

func getIPAMExport(t *testing.T, api *API) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodGet, "/api/ipam/export", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestIPAMExportServesSameSnapshotAsCSV(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha","shortName":"alpha","datacenter":"dc-1","ip":"10.0.0.5"}`)
	seedHost(t, store, `{"id":"node-b","name":"beta","shortName":"beta","datacenter":"dc-2","ip":"10.0.0.5","tailscaleIp":"100.64.0.2"}`)
	if err := store.UpsertHostSection("node-a", "interfaces", json.RawMessage(
		`{"interfaces":[{"name":"eth0","ip":"10.0.0.5/24","mac":"aa:bb:cc:dd:ee:01"},{"name":"eth1","ip":"10.0.1.5/24","mac":"aa:bb:cc:dd:ee:02"}]}`,
	)); err != nil {
		t.Fatalf("seed interfaces: %v", err)
	}

	_, mapBody := getIPAM(t, api)
	if len(mapBody.Addresses) != 5 {
		t.Fatalf("addresses = %d, want 5: %+v", len(mapBody.Addresses), mapBody.Addresses)
	}

	rec := getIPAMExport(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ipam/export = %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "text/csv; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want text/csv; charset=utf-8", got)
	}
	disposition := rec.Header().Get("Content-Disposition")
	if !regexp.MustCompile(`^attachment; filename="ipam-export-\d{8}T\d{6}Z\.csv"$`).MatchString(disposition) {
		t.Fatalf("Content-Disposition = %q, want ipam-export-<UTC stamp>.csv attachment", disposition)
	}

	rows := readExportCSV(t, rec.Body.String())
	if len(rows) != len(mapBody.Addresses)+1 {
		t.Fatalf("export has %d rows, want header + %d: %v", len(rows), len(mapBody.Addresses), rows)
	}
	if !slices.Equal(rows[0], ipamExportColumnsWant) {
		t.Fatalf("header = %v, want %v", rows[0], ipamExportColumnsWant)
	}

	subnetByIP := map[string]string{
		"10.0.0.5":   "10.0.0.0/24",
		"10.0.1.5":   "10.0.1.0/24",
		"100.64.0.2": "",
	}
	conflictTrue, conflictFalse, subnetFilled, subnetEmpty := 0, 0, 0, 0
	for i, address := range mapBody.Addresses {
		row := rows[i+1]
		wantConflict := address.IP == "10.0.0.5"
		want := []string{
			address.IP,
			address.MAC,
			"",
			address.Owner,
			string(address.Source),
			address.NodeID,
			address.NodeName,
			address.Datacenter,
			subnetByIP[address.IP],
			strconv.FormatBool(wantConflict),
		}
		if !slices.Equal(row, want) {
			t.Fatalf("row %d = %v, want %v (address %+v)", i, row, want, address)
		}
		if row[9] == "true" {
			conflictTrue++
		} else {
			conflictFalse++
		}
		if row[8] != "" {
			subnetFilled++
		} else {
			subnetEmpty++
		}
	}
	if conflictTrue != 3 || conflictFalse != 2 {
		t.Fatalf("conflict true/false = %d/%d, want 3/2", conflictTrue, conflictFalse)
	}
	if subnetFilled != 4 || subnetEmpty != 1 {
		t.Fatalf("subnet filled/empty = %d/%d, want 4/1", subnetFilled, subnetEmpty)
	}
}

func TestIPAMExportNeutralizesFormulaCells(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"=HYPERLINK(\"http://x\")","shortName":"alpha","datacenter":"+cmd","ip":"10.0.0.5"}`)
	if err := store.UpsertHostSection("node-a", "dhcpdns", json.RawMessage(
		`{"leases":[
			{"ip":"192.168.1.50","mac":"aa:bb:cc:dd:ee:01","hostname":"@SUM(A1)","expiresAt":"2999-01-01T00:00:00Z"},
			{"ip":"192.168.1.51","mac":"aa:bb:cc:dd:ee:02","hostname":"printer","expiresAt":"2999-01-01T00:00:00Z"}
		]}`,
	)); err != nil {
		t.Fatalf("seed dhcpdns: %v", err)
	}

	rec := getIPAMExport(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ipam/export = %d: %s", rec.Code, rec.Body.String())
	}
	rows := readExportCSV(t, rec.Body.String())
	if len(rows) != 4 {
		t.Fatalf("export has %d rows, want header + 3: %v", len(rows), rows)
	}
	byIP := make(map[string][]string, len(rows)-1)
	for _, row := range rows[1:] {
		byIP[row[0]] = row
	}

	hostRow := byIP["10.0.0.5"]
	wantHost := []string{
		"10.0.0.5", "", "", `'=HYPERLINK("http://x")`, "host", "node-a",
		`'=HYPERLINK("http://x")`, "'+cmd", "", "false",
	}
	if !slices.Equal(hostRow, wantHost) {
		t.Fatalf("host row = %v, want %v", hostRow, wantHost)
	}

	triggerLease := byIP["192.168.1.50"]
	wantTriggerLease := []string{
		"192.168.1.50", "aa:bb:cc:dd:ee:01", "", "'@SUM(A1)", "lease",
		"node-a", `'=HYPERLINK("http://x")`, "'+cmd", "", "false",
	}
	if !slices.Equal(triggerLease, wantTriggerLease) {
		t.Fatalf("triggering lease row = %v, want %v", triggerLease, wantTriggerLease)
	}

	normalLease := byIP["192.168.1.51"]
	wantNormalLease := []string{
		"192.168.1.51", "aa:bb:cc:dd:ee:02", "", "printer", "lease",
		"node-a", `'=HYPERLINK("http://x")`, "'+cmd", "", "false",
	}
	if !slices.Equal(normalLease, wantNormalLease) {
		t.Fatalf("normal lease row = %v, want %v", normalLease, wantNormalLease)
	}
}

func TestCsvSafeCell(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"node-a", "node-a"},
		{"10.0.0.1", "10.0.0.1"},
		{"'=already", "'=already"},
		{`=HYPERLINK("http://x")`, `'=HYPERLINK("http://x")`},
		{"+cmd", "'+cmd"},
		{"-1+1", "'-1+1"},
		{"@SUM(A1)", "'@SUM(A1)"},
		{"\tcmd", "'\tcmd"},
		{"\rcmd", "'\rcmd"},
	}
	for _, tc := range cases {
		if got := csvSafeCell(tc.in); got != tc.want {
			t.Fatalf("csvSafeCell(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestIPAMExportEmptyStoreIsHeaderOnly(t *testing.T) {
	api, _ := newTestAPI(t)

	rec := getIPAMExport(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ipam/export = %d: %s", rec.Code, rec.Body.String())
	}
	want := strings.Join(ipamExportColumnsWant, ",") + "\n"
	if rec.Body.String() != want {
		t.Fatalf("body = %q, want exactly %q", rec.Body.String(), want)
	}
}

func TestIPAMExportMethodNotAllowed(t *testing.T) {
	api, _ := newTestAPI(t)
	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodPost, "/api/ipam/export", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/ipam/export = %d, want 405", rec.Code)
	}
}

func TestIPAMExportStoreErrorIsReported(t *testing.T) {
	api, store := newTestAPI(t)
	if err := store.SQLDB().Close(); err != nil {
		t.Fatalf("close store db: %v", err)
	}

	rec := getIPAMExport(t, api)
	requireErrorBody(t, rec, "read hosts")
}

func TestMatchSubnet(t *testing.T) {
	subnets := []ipam.Subnet{
		{CIDR: "10.0.0.0/24", PrefixLen: 24},
		{CIDR: "10.0.0.0/16", PrefixLen: 16},
		{CIDR: "10.0.1.0/24", PrefixLen: 24},
		{CIDR: "2001:db8::/64", PrefixLen: 64},
		{CIDR: "not-a-cidr"},
	}
	cases := []struct {
		name string
		ip   string
		want string
	}{
		{"most specific", "10.0.0.5", "10.0.0.0/24"},
		{"second subnet", "10.0.1.5", "10.0.1.0/24"},
		{"broader match", "10.0.2.5", "10.0.0.0/16"},
		{"ipv6 match", "2001:db8::5", "2001:db8::/64"},
		{"no match", "192.168.1.5", ""},
		{"invalid ip", "not-an-ip", ""},
		{"empty subnets", "10.0.0.5", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			candidate := subnets
			if tc.name == "empty subnets" {
				candidate = nil
			}
			if got := matchSubnet(tc.ip, candidate); got != tc.want {
				t.Fatalf("matchSubnet(%q, %v) = %q, want %q", tc.ip, candidate, got, tc.want)
			}
		})
	}
}

type failingResponseWriter struct {
	header http.Header
	status int
}

func (w *failingResponseWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *failingResponseWriter) WriteHeader(status int) {
	w.status = status
}

func (w *failingResponseWriter) Write([]byte) (int, error) {
	return 0, errors.New("disk full")
}

func TestIPAMExportLogsCSVWriteError(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha","ip":"10.0.0.5"}`)

	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)

	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodGet, "/api/ipam/export", nil)
	writer := &failingResponseWriter{}
	mux.ServeHTTP(writer, req)

	if writer.status != http.StatusOK {
		t.Fatalf("status = %d, want 200 before the CSV write fails", writer.status)
	}
	if !strings.Contains(logs.String(), "ipam: export CSV: disk full") {
		t.Fatalf("log = %q, want the CSV write error", logs.String())
	}
}

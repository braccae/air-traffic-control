package mdraidapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

type mdraidResponse struct {
	Success  bool     `json:"success"`
	Hosts    []Host   `json:"hosts"`
	Totals   Totals   `json:"totals"`
	Warnings []string `json:"warnings"`
	Error    string   `json:"error"`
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

func getMDRAID(t *testing.T, api *API) (*httptest.ResponseRecorder, mdraidResponse) {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodGet, "/api/mdraid", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	var body mdraidResponse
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
	if err := store.UpsertHostSection(hostID, sectionName, json.RawMessage(raw)); err != nil {
		t.Fatalf("seed mdraid section for %s: %v", hostID, err)
	}
}

func TestNewAPIRequiresStore(t *testing.T) {
	if _, err := NewAPI(Options{}); err == nil {
		t.Fatal("expected an error for a nil store")
	}
}

func TestOverviewEmptyStore(t *testing.T) {
	api, _ := newTestAPI(t)

	rec, body := getMDRAID(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/mdraid = %d: %s", rec.Code, rec.Body.String())
	}
	if !body.Success || len(body.Hosts) != 0 || len(body.Warnings) != 0 || body.Totals != (Totals{}) {
		t.Fatalf("empty-store payload = %+v", body)
	}
	// An empty overview must encode slices as [] rather than null.
	if !strings.Contains(rec.Body.String(), `"hosts":[]`) || !strings.Contains(rec.Body.String(), `"warnings":[]`) {
		t.Fatalf("empty payload has null lists: %s", rec.Body.String())
	}
}

func TestOverviewAggregatesTwoHostsSorted(t *testing.T) {
	api, store := newTestAPI(t)

	// Seeded out of order: the response must sort hosts by hostname.
	seedHost(t, store, `{"id":"node-b","name":"beta","shortName":"beta","datacenter":"dc-2"}`)
	seedSection(t, store, "node-b", `{
		"source":"mdstat",
		"arrays":[{
			"name":"md1","level":"raid5","state":["active","resyncing"],
			"raidDevices":3,"workingDevices":3,"degraded":false,"sizeBlocks":2929893888,
			"rebuild":{"action":"resync","percent":7.9,"finishMinutes":123.4,"speed":"36448K/sec"},
			"devices":[{"device":"sde1","slot":2},{"device":"sdc1","slot":0},{"device":"sdd1","slot":1}]
		}],
		"summary":{"arrays":99,"degraded":99,"rebuilding":99,"failedDevices":99}
	}`)

	seedHost(t, store, `{"id":"node-a","name":"alpha","shortName":"alpha","datacenter":"dc-1"}`)
	seedSection(t, store, "node-a", `{
		"source":"mdstat",
		"arrays":[
			{"name":"md2","level":"raid1","state":["active"],"raidDevices":2,"workingDevices":2,
			 "spareDevices":1,"sizeBlocks":100,
			 "devices":[{"device":"sda1","slot":0},{"device":"sdb1","slot":1,"spare":true}]},
			{"name":"md0","level":"raid1","state":["active"],"raidDevices":2,"workingDevices":1,
			 "failedDevices":1,"degraded":false,"sizeBlocks":200,
			 "devices":[{"device":"sdc1","slot":1,"failed":true},{"device":"sdd1","slot":0}]}
		],
		"warnings":["mdstat line 7: ignored"]
	}`)

	rec, body := getMDRAID(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/mdraid = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Hosts) != 2 || body.Hosts[0].Hostname != "alpha" || body.Hosts[1].Hostname != "beta" {
		t.Fatalf("host order = %+v, want alpha then beta", body.Hosts)
	}
	if body.Hosts[0].Datacenter != "dc-1" || body.Hosts[1].Datacenter != "dc-2" {
		t.Fatalf("datacenters = %q, %q", body.Hosts[0].Datacenter, body.Hosts[1].Datacenter)
	}

	alpha := body.Hosts[0]
	if len(alpha.Arrays) != 2 || alpha.Arrays[0].Name != "md0" || alpha.Arrays[1].Name != "md2" {
		t.Fatalf("alpha arrays = %+v, want md0 then md2", alpha.Arrays)
	}
	md0 := alpha.Arrays[0]
	if !md0.Degraded {
		t.Fatalf("md0 = %+v, want derived degraded even though the payload said false", md0)
	}
	if len(md0.Devices) != 2 || md0.Devices[0].Device != "sdd1" || md0.Devices[1].Device != "sdc1" {
		t.Fatalf("md0 members = %+v, want slot order sdd1, sdc1", md0.Devices)
	}
	if !md0.Devices[1].Failed {
		t.Fatalf("md0 failed member flag lost: %+v", md0.Devices)
	}

	beta := body.Hosts[1]
	if len(beta.Arrays) != 1 || beta.Arrays[0].Rebuild == nil || beta.Arrays[0].Rebuild.Percent != 7.9 {
		t.Fatalf("beta arrays = %+v, want the resync progress", beta.Arrays)
	}
	if beta.Arrays[0].Devices[0].Device != "sdc1" || beta.Arrays[0].Devices[2].Device != "sde1" {
		t.Fatalf("beta members = %+v, want slot order", beta.Arrays[0].Devices)
	}

	// Totals are recomputed from the arrays, not copied from the summary block.
	want := Totals{Hosts: 2, HostsWithArrays: 2, Arrays: 3, Degraded: 1, Rebuilding: 1, FailedDevices: 1, Healthy: 2}
	if body.Totals != want {
		t.Fatalf("totals = %+v, want %+v", body.Totals, want)
	}

	if len(alpha.Warnings) != 1 || !strings.Contains(alpha.Warnings[0], "mdstat line 7") {
		t.Fatalf("alpha warnings = %+v", alpha.Warnings)
	}
	if len(body.Warnings) != 1 || !strings.HasPrefix(body.Warnings[0], "alpha: ") {
		t.Fatalf("summary warnings = %+v", body.Warnings)
	}
}

func TestOverviewSkipsHostWithoutSectionAndListsEmptyArrays(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedSection(t, store, "node-b", `{"arrays":[]}`)

	rec, body := getMDRAID(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/mdraid = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Hosts) != 1 || body.Hosts[0].HostID != "node-b" {
		t.Fatalf("hosts = %+v, want only node-b", body.Hosts)
	}
	if body.Hosts[0].Arrays == nil {
		t.Fatal("empty array list must be [] on the wire, not null")
	}
	if body.Totals.Hosts != 1 || body.Totals.HostsWithArrays != 0 || body.Totals.Arrays != 0 {
		t.Fatalf("totals = %+v", body.Totals)
	}
	if !strings.Contains(rec.Body.String(), `"arrays":[]`) || !strings.Contains(rec.Body.String(), `"warnings":[]`) {
		t.Fatalf("payload has null lists: %s", rec.Body.String())
	}
}

func TestOverviewMalformedSectionIsPerHostWarning(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `"not json"`)

	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedSection(t, store, "node-b", `{"arrays":"nope"}`)

	seedHost(t, store, `{"id":"node-c","name":"gamma"}`)
	seedSection(t, store, "node-c", `{"arrays":[{"name":""}, 42, {"name":"md1","raidDevices":2,"workingDevices":1}]}`)

	rec, body := getMDRAID(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/mdraid = %d, want 200 even with malformed sections: %s", rec.Code, rec.Body.String())
	}
	if len(body.Hosts) != 3 {
		t.Fatalf("hosts = %+v, want all three hosts listed", body.Hosts)
	}

	alpha, beta, gamma := body.Hosts[0], body.Hosts[1], body.Hosts[2]
	if len(alpha.Arrays) != 0 || !strings.Contains(strings.Join(alpha.Warnings, " "), "not a JSON object") {
		t.Fatalf("alpha = %+v, want no arrays and a not-an-object warning", alpha)
	}
	if len(beta.Arrays) != 0 || !strings.Contains(strings.Join(beta.Warnings, " "), "arrays field is not a list") {
		t.Fatalf("beta = %+v, want the arrays container warning", beta)
	}
	if len(gamma.Arrays) != 1 || gamma.Arrays[0].Name != "md1" || !gamma.Arrays[0].Degraded {
		t.Fatalf("gamma arrays = %+v, want md1 kept and degraded", gamma.Arrays)
	}
	joined := strings.Join(gamma.Warnings, " ")
	if !strings.Contains(joined, "missing name") || !strings.Contains(joined, "array 1") {
		t.Fatalf("gamma warnings = %+v, want the dropped entries named", gamma.Warnings)
	}
	if body.Totals.Hosts != 3 || body.Totals.Arrays != 1 || body.Totals.Degraded != 1 {
		t.Fatalf("totals = %+v", body.Totals)
	}
}

func TestOverviewToleratesShapes(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{not json`)

	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedSection(t, store, "node-b", ``)

	seedHost(t, store, `{"id":"node-c","name":"gamma"}`)
	seedSection(t, store, "node-c", `null`)

	seedHost(t, store, `{"id":"node-d","name":"delta"}`)
	seedSection(t, store, "node-d", `{"source":"mdstat"}`)

	seedHost(t, store, `{"id":"node-e","name":"epsilon"}`)
	seedSection(t, store, "node-e", `{"arrays":[
		{"name":"md0","level":"raid1","state":"active resyncing","raidDevices":"2","workingDevices":"1",
		 "failedDevices":"1","sizeBlocks":"100","rebuild":{"action":"resync","percent":"7.9"},
		 "devices":[{"device":"sda1","slot":"0"},{"device":"","slot":1},{"device":"sdb1","slot":1,"failed":true},42]},
		{"name":"md1","state":42,"devices":"nope","rebuild":"nope"},
		{"name":"md2","degraded":"true","rebuild":{"action":"","percent":"NaN"}},
		{"name":"md3","degraded":{}}
	],"warnings":["w1","",42]}`)

	_, body := getMDRAID(t, api)
	if len(body.Hosts) != 5 {
		t.Fatalf("hosts = %+v, want every host with a section listed", body.Hosts)
	}
	byID := map[string]Host{}
	for _, host := range body.Hosts {
		byID[host.HostID] = host
	}

	if got := strings.Join(byID["node-a"].Warnings, " "); !strings.Contains(got, "mdraid section:") {
		t.Fatalf("alpha warnings = %+v, want the invalid-JSON reason", byID["node-a"].Warnings)
	}
	if !strings.Contains(strings.Join(byID["node-b"].Warnings, " "), "not a JSON object") {
		t.Fatalf("beta warnings = %+v, want the non-object warning", byID["node-b"].Warnings)
	}
	if !strings.Contains(strings.Join(byID["node-c"].Warnings, " "), "section is empty") {
		t.Fatalf("gamma warnings = %+v, want the empty-section warning", byID["node-c"].Warnings)
	}
	if !strings.Contains(strings.Join(byID["node-d"].Warnings, " "), "no arrays list") {
		t.Fatalf("delta warnings = %+v", byID["node-d"].Warnings)
	}

	epsilon := byID["node-e"]
	if len(epsilon.Arrays) != 4 {
		t.Fatalf("epsilon arrays = %+v, want md0..md3", epsilon.Arrays)
	}
	md0 := epsilon.Arrays[0]
	if md0.RaidDevices != 2 || md0.WorkingDevices != 1 || !md0.Degraded || md0.SizeBlocks != 100 {
		t.Fatalf("md0 = %+v, want numeric strings decoded and derived degraded", md0)
	}
	if len(md0.State) != 2 || md0.State[1] != "resyncing" {
		t.Fatalf("md0 state = %+v, want the string split into words", md0.State)
	}
	if md0.Rebuild == nil || md0.Rebuild.Percent != 7.9 {
		t.Fatalf("md0 rebuild = %+v", md0.Rebuild)
	}
	if len(md0.Devices) != 2 || md0.Devices[0].Device != "sda1" || md0.Devices[1].Device != "sdb1" {
		t.Fatalf("md0 members = %+v, want the unusable entries dropped", md0.Devices)
	}
	if md0.Devices == nil || md0.State == nil {
		t.Fatal("md0 slices must stay non-nil")
	}

	md1 := epsilon.Arrays[1]
	if md1.Rebuild != nil || len(md1.Devices) != 0 || len(md1.State) != 0 {
		t.Fatalf("md1 = %+v, want empty normalized fields", md1)
	}
	if md2 := epsilon.Arrays[2]; !md2.Degraded || md2.Rebuild != nil {
		t.Fatalf("md2 = %+v, want the quoted flag decoded and an empty rebuild dropped", md2)
	}
	if md3 := epsilon.Arrays[3]; md3.Degraded {
		t.Fatalf("md3 = %+v, want a wrong-typed flag to be false", md3)
	}
	joined := strings.Join(epsilon.Warnings, " ")
	if !strings.Contains(joined, "md1: rebuild field is not an object") || !strings.Contains(joined, "warnings field is not a list") {
		t.Fatalf("epsilon warnings = %+v", epsilon.Warnings)
	}
}

func TestOverviewDerivesDegradedAndTotals(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{"arrays":[
		{"name":"md0","raidDevices":2,"workingDevices":2,"degraded":true},
		{"name":"md1","raidDevices":3,"workingDevices":2,"degraded":false}
	],"summary":{"arrays":0,"degraded":0,"rebuilding":0,"failedDevices":0}}`)

	_, body := getMDRAID(t, api)
	if len(body.Hosts[0].Arrays) != 2 {
		t.Fatalf("arrays = %+v", body.Hosts[0].Arrays)
	}
	if !body.Hosts[0].Arrays[0].Degraded || !body.Hosts[0].Arrays[1].Degraded {
		t.Fatalf("arrays = %+v, want both degraded: flag true and missing member", body.Hosts[0].Arrays)
	}
	want := Totals{Hosts: 1, HostsWithArrays: 1, Arrays: 2, Degraded: 2, Healthy: 0}
	if body.Totals != want {
		t.Fatalf("totals = %+v, want %+v", body.Totals, want)
	}
}

func TestOverviewMethodNotAllowed(t *testing.T) {
	api, _ := newTestAPI(t)

	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodPost, "/api/mdraid", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/mdraid = %d, want 405", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode 405 body: %v", err)
	}
	if body["success"] != false || body["error"] != "Method not allowed" {
		t.Fatalf("405 payload = %+v", body)
	}
}

func TestOverviewStoreErrorIsReported(t *testing.T) {
	api, store := newTestAPI(t)
	if err := store.SQLDB().Close(); err != nil {
		t.Fatalf("close store db: %v", err)
	}

	rec, _ := getMDRAID(t, api)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET /api/mdraid on closed store = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body["success"] != false || body["error"] == "" {
		t.Fatalf("error payload = %+v", body)
	}
}

func TestOverviewSectionReadErrorIsReported(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	// Hosts still read, the section table does not: covers the per-host error.
	if _, err := store.SQLDB().Exec(`DROP TABLE host_section_cache`); err != nil {
		t.Fatalf("drop section table: %v", err)
	}

	rec, _ := getMDRAID(t, api)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET /api/mdraid = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "read mdraid section") {
		t.Fatalf("error body = %s, want the section read named", rec.Body.String())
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

func TestOverviewDeterministicAcrossRuns(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedSection(t, store, "node-b", `{"arrays":[{"name":"md-z"},{"name":"md-a"}],"warnings":["w2","w1"]}`)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{"arrays":[{"name":"md-m","devices":[{"device":"sdB","slot":1},{"device":"sdA","slot":1}]}]}`)
	// Same hostname as node-a: the host id breaks the tie deterministically.
	seedHost(t, store, `{"id":"node-c","name":"alpha"}`)
	seedSection(t, store, "node-c", `{"arrays":[]}`)

	first, err := api.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("first snapshot: %v", err)
	}
	second, err := api.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("second snapshot: %v", err)
	}
	firstJSON, _ := json.Marshal(first)
	secondJSON, _ := json.Marshal(second)
	if string(firstJSON) != string(secondJSON) {
		t.Fatalf("snapshots differ:\n%s\n%s", firstJSON, secondJSON)
	}

	// And through the wire twice.
	mux := http.NewServeMux()
	api.Register(mux)
	do := func() string {
		req := httptest.NewRequest(http.MethodGet, "/api/mdraid", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Body.String()
	}
	if a, b := do(), do(); a != b {
		t.Fatalf("wire responses differ:\n%s\n%s", a, b)
	}
}

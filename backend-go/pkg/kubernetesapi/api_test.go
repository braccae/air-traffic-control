package kubernetesapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

type overviewResponse struct {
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

func seedHost(t *testing.T, store *hostcache.Store, nodeJSON string) {
	t.Helper()
	if err := store.UpsertHost(hostcache.NodeRecord{NodeJSON: json.RawMessage(nodeJSON)}); err != nil {
		t.Fatalf("seed host: %v", err)
	}
}

func seedSection(t *testing.T, store *hostcache.Store, hostID, payload string) {
	t.Helper()
	if err := store.UpsertHostSection(hostID, Section, json.RawMessage(payload)); err != nil {
		t.Fatalf("seed kubernetes section: %v", err)
	}
}

func getOverview(t *testing.T, api *API) (*httptest.ResponseRecorder, overviewResponse) {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodGet, "/api/kubernetes", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	var body overviewResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode response %q: %v", rec.Body.String(), err)
		}
	}
	return rec, body
}

func TestNewAPIRequiresStore(t *testing.T) {
	if _, err := NewAPI(Options{}); err == nil {
		t.Fatal("expected an error for a nil store")
	}
}

func TestOverviewEmptyStore(t *testing.T) {
	api, _ := newTestAPI(t)

	rec, body := getOverview(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/kubernetes = %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content type = %q", ct)
	}
	if !body.Success {
		t.Fatalf("expected success, got %+v", body)
	}
	if len(body.Hosts) != 0 || len(body.Warnings) != 0 {
		t.Fatalf("unexpected empty-store payload: %+v", body)
	}
	if body.Totals != (Totals{}) {
		t.Fatalf("totals = %+v, want zero", body.Totals)
	}
}

func TestOverviewAggregatesAndSortsHosts(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-z","name":"zeta","shortName":"zeta","datacenter":"dc-2"}`)
	seedHost(t, store, `{"id":"node-a","name":"Alpha","shortName":"alpha","datacenter":"dc-1"}`)

	seedSection(t, store, "node-z", `{
		"serverVersion":"v1.30.1+k3s1",
		"context":"ctx-z",
		"nodes":[
			{"name":"worker-b","ready":true,"roles":["worker"],"kubeletVersion":"v1.30.1","internalIP":"192.0.2.12"},
			{"name":"worker-a","ready":false,"roles":["worker"],"conditions":["MemoryPressure"]}
		],
		"workloads":[
			{"kind":"Deployment","namespace":"ns-b","name":"web","desired":2,"ready":2,"available":2},
			{"kind":"DaemonSet","namespace":"ns-a","name":"agent","desired":3,"ready":2,"available":1}
		]
	}`)
	seedSection(t, store, "node-a", `{
		"serverVersion":"v1.29.4+k3s1",
		"nodes":[{"name":"server-1","ready":true,"roles":["control-plane","master"]}],
		"workloads":[{"kind":"Deployment","namespace":"apps","name":"api","desired":1,"ready":1,"available":1}]
	}`)

	rec, body := getOverview(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/kubernetes = %d: %s", rec.Code, rec.Body.String())
	}

	if len(body.Hosts) != 2 {
		t.Fatalf("hosts = %+v, want 2", body.Hosts)
	}
	// Sorted by hostname, case-insensitively, not by insertion order.
	if body.Hosts[0].Hostname != "Alpha" || body.Hosts[0].HostID != "node-a" {
		t.Fatalf("first host = %+v, want Alpha/node-a", body.Hosts[0])
	}
	if body.Hosts[1].Hostname != "zeta" || body.Hosts[1].Datacenter != "dc-2" {
		t.Fatalf("second host = %+v, want zeta/dc-2", body.Hosts[1])
	}

	zeta := body.Hosts[1]
	if zeta.ServerVersion != "v1.30.1+k3s1" || zeta.Context != "ctx-z" {
		t.Fatalf("zeta version/context = %q/%q", zeta.ServerVersion, zeta.Context)
	}
	if len(zeta.Nodes) != 2 || zeta.Nodes[0].Name != "worker-a" || zeta.Nodes[1].Name != "worker-b" {
		t.Fatalf("zeta nodes not sorted: %+v", zeta.Nodes)
	}
	if zeta.Nodes[0].Ready || !zeta.Nodes[1].Ready {
		t.Fatalf("zeta node readiness = %+v", zeta.Nodes)
	}
	if len(zeta.Workloads) != 2 || zeta.Workloads[0].Kind != "DaemonSet" || zeta.Workloads[1].Kind != "Deployment" {
		t.Fatalf("zeta workloads not sorted: %+v", zeta.Workloads)
	}

	want := Totals{
		Hosts:                2,
		HostsWithCluster:     2,
		Nodes:                3,
		NodesReady:           2,
		NodesOutdated:        2, // worker-a and server-1 have no kubeletVersion
		Workloads:            3,
		WorkloadsReady:       2,
		WorkloadsUnavailable: 2, // agent is short two available replicas
	}
	if body.Totals != want {
		t.Fatalf("totals = %+v, want %+v", body.Totals, want)
	}
}

func TestOverviewMalformedSectionIsPerHostWarning(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-bad","name":"broken"}`)
	seedHost(t, store, `{"id":"node-ok","name":"healthy"}`)
	seedSection(t, store, "node-bad", `{not json`)
	seedSection(t, store, "node-ok", `{"serverVersion":"v1.29.4"}`)

	rec, body := getOverview(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/kubernetes = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if len(body.Hosts) != 2 {
		t.Fatalf("hosts = %+v, want both hosts", body.Hosts)
	}

	broken := body.Hosts[0]
	if broken.HostID != "node-bad" {
		t.Fatalf("first host = %+v", broken)
	}
	if len(broken.Warnings) != 1 || broken.ServerVersion != "" {
		t.Fatalf("malformed host = %+v, want one warning and no data", broken)
	}
	if body.Totals.Hosts != 2 || body.Totals.HostsWithCluster != 1 {
		t.Fatalf("totals = %+v", body.Totals)
	}
}

func TestOverviewPartialSectionKeepsGoodFields(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{
		"serverVersion":"v1.29.4",
		"nodes":[{"name":"n1","ready":true}],
		"workloads":"nope"
	}`)

	rec, body := getOverview(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/kubernetes = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Hosts) != 1 {
		t.Fatalf("hosts = %+v", body.Hosts)
	}
	host := body.Hosts[0]
	if host.ServerVersion != "v1.29.4" || len(host.Nodes) != 1 || len(host.Workloads) != 0 {
		t.Fatalf("partial host = %+v", host)
	}
	if len(host.Warnings) != 1 || !strings.HasPrefix(host.Warnings[0], "workloads:") {
		t.Fatalf("warnings = %+v", host.Warnings)
	}
}

func TestOverviewHostWithoutSectionIsSkipped(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedSection(t, store, "node-b", `{"serverVersion":"v1.29.4"}`)

	_, body := getOverview(t, api)
	if len(body.Hosts) != 1 || body.Hosts[0].HostID != "node-b" {
		t.Fatalf("hosts = %+v, want only node-b", body.Hosts)
	}
}

func TestOverviewMethodNotAllowed(t *testing.T) {
	api, _ := newTestAPI(t)

	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodPost, "/api/kubernetes", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/kubernetes = %d, want 405", rec.Code)
	}
}

func TestOverviewStoreErrorIsReported(t *testing.T) {
	api, store := newTestAPI(t)

	if err := store.SQLDB().Close(); err != nil {
		t.Fatalf("close store db: %v", err)
	}

	rec, _ := getOverview(t, api)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET /api/kubernetes on closed store = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body["success"] != false || body["error"] == "" {
		t.Fatalf("error payload = %+v", body)
	}
}

func TestOverviewIsDeterministic(t *testing.T) {
	api, store := newTestAPI(t)

	// Insert in an order that differs from the sorted output.
	seedHost(t, store, `{"id":"node-3","name":"charlie"}`)
	seedHost(t, store, `{"id":"node-1","name":"alpha"}`)
	seedHost(t, store, `{"id":"node-2","name":"bravo"}`)
	for _, id := range []string{"node-3", "node-1", "node-2"} {
		seedSection(t, store, id, `{
			"serverVersion":"v1.29.4",
			"nodes":[{"name":"worker-b","ready":true},{"name":"worker-a","ready":false}],
			"workloads":[
				{"kind":"Deployment","namespace":"b","name":"two","desired":2,"ready":2,"available":2},
				{"kind":"Deployment","namespace":"a","name":"one","desired":1,"ready":0,"available":0}
			]
		}`)
	}

	mux := http.NewServeMux()
	api.Register(mux)
	do := func() string {
		req := httptest.NewRequest(http.MethodGet, "/api/kubernetes", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/kubernetes = %d: %s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	first := do()
	for i := 0; i < 3; i++ {
		if got := do(); got != first {
			t.Fatalf("run %d differs:\n%s\n%s", i, first, got)
		}
	}
}

func TestOverviewUpgradeState(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{
		"serverVersion":"v1.29.3+k3s1",
		"nodes":[
			{"name":"worker-c","ready":true,"roles":["worker"],"kubeletVersion":"garbage"},
			{"name":"worker-b","ready":true,"roles":["worker"],"kubeletVersion":"v1.30.0"},
			{"name":"cp-1","ready":true,"roles":["control-plane","master"],"kubeletVersion":"v1.29.1"},
			{"name":"worker-a","ready":false,"roles":["worker"],"kubeletVersion":"v1.29.1"}
		]
	}`)

	rec, body := getOverview(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/kubernetes = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Hosts) != 1 {
		t.Fatalf("hosts = %+v, want 1", body.Hosts)
	}

	want := UpgradeState{
		TargetVersion: "v1.30.0",
		TargetSource:  "observed",
		NodesTotal:    4,
		NodesCurrent:  1,
		NodesBehind:   2,
		NodesUnknown:  1,
		Outdated:      true,
		Plan: []UpgradeStep{
			testStep(1, "cp-1", "control-plane", "v1.29.1", "v1.30.0", true),
			testStep(2, "worker-a", "worker", "v1.29.1", "v1.30.0", false),
			testStep(3, "worker-c", "worker", "garbage", "v1.30.0", true),
		},
	}
	if got := body.Hosts[0].Upgrade; !reflect.DeepEqual(got, want) {
		t.Fatalf("upgrade = %+v, want %+v", got, want)
	}
	if body.Totals.NodesOutdated != 3 {
		t.Fatalf("totals.nodesOutdated = %d, want 3", body.Totals.NodesOutdated)
	}
}

// TestOverviewUpgradeTargetFromPlan wires the cached Plans into the assessment:
// the Plan's intended version wins over the newer observed nodes, which are
// counted ahead and excluded from the outdated total and the advisory plan.
func TestOverviewUpgradeTargetFromPlan(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{
		"serverVersion":"v1.30.2",
		"nodes":[
			{"name":"worker-a","ready":true,"roles":["worker"],"kubeletVersion":"v1.30.2+k3s1"},
			{"name":"cp-1","ready":true,"roles":["control-plane"],"kubeletVersion":"v1.29.0"}
		],
		"upgradePlans":[
			{"name":"k3s-server","namespace":"system-upgrade","concurrency":1,"version":"v1.29.4+k3s1"}
		]
	}`)

	rec, body := getOverview(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/kubernetes = %d: %s", rec.Code, rec.Body.String())
	}

	want := UpgradeState{
		TargetVersion: "v1.29.4+k3s1",
		TargetSource:  "plan",
		NodesTotal:    2,
		NodesAhead:    1,
		NodesBehind:   1,
		Outdated:      true,
		Plan: []UpgradeStep{
			testStep(1, "cp-1", "control-plane", "v1.29.0", "v1.29.4+k3s1", true),
		},
	}
	if got := body.Hosts[0].Upgrade; !reflect.DeepEqual(got, want) {
		t.Fatalf("upgrade = %+v, want %+v", got, want)
	}
	// Only the behind node is outdated; the ahead node is a skew note.
	if body.Totals.NodesOutdated != 1 {
		t.Fatalf("totals.nodesOutdated = %d, want 1", body.Totals.NodesOutdated)
	}
	if body.Totals.UpgradePlans != 1 {
		t.Fatalf("totals.upgradePlans = %d, want 1", body.Totals.UpgradePlans)
	}
}

func TestOverviewMalformedSectionHasZeroUpgrade(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-bad","name":"broken"}`)
	seedSection(t, store, "node-bad", `{not json`)

	rec, body := getOverview(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/kubernetes = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if len(body.Hosts) != 1 {
		t.Fatalf("hosts = %+v, want 1", body.Hosts)
	}

	want := UpgradeState{Plan: []UpgradeStep{}}
	if got := body.Hosts[0].Upgrade; !reflect.DeepEqual(got, want) {
		t.Fatalf("upgrade = %+v, want zero state %+v", got, want)
	}
	if body.Totals.NodesOutdated != 0 {
		t.Fatalf("totals.nodesOutdated = %d, want 0", body.Totals.NodesOutdated)
	}
}

// errAfterContext returns context.Canceled once its Err budget is spent, so
// each context check around a store call can be exercised deterministically.
type errAfterContext struct {
	context.Context
	remaining int
}

func (c *errAfterContext) Err() error {
	if c.remaining <= 0 {
		return context.Canceled
	}
	c.remaining--
	return nil
}

func TestSnapshotStopsOnCanceledContext(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{"serverVersion":"v1.29.4"}`)

	// The Err checks run before the hosts read (0), after it (1), at the top of
	// the host loop (2) and after the section read (3).
	for _, remaining := range []int{0, 1, 2, 3} {
		ctx := &errAfterContext{Context: context.Background(), remaining: remaining}
		if _, err := api.Snapshot(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("remaining=%d: Snapshot() error = %v, want context.Canceled", remaining, err)
		}
	}
}

func TestHelperEdgeCases(t *testing.T) {
	if got := hostnameOf(hostcache.NodeRecord{ShortName: "short"}); got != "short" {
		t.Fatalf("hostnameOf(shortName) = %q", got)
	}
	if got := hostnameOf(hostcache.NodeRecord{ID: "node-id"}); got != "node-id" {
		t.Fatalf("hostnameOf(id) = %q", got)
	}
	if got := datacenterOf(nil); got != "" {
		t.Fatalf("datacenterOf(nil) = %q", got)
	}
	if got := datacenterOf(json.RawMessage(`{not json`)); got != "" {
		t.Fatalf("datacenterOf(malformed) = %q", got)
	}
	upper, lower := Host{Hostname: "Alpha", HostID: "a"}, Host{Hostname: "alpha", HostID: "b"}
	if !hostLess(upper, lower) || hostLess(lower, upper) {
		t.Fatal("hostLess must order by exact name when lowercase names tie")
	}
	if same := (Host{Hostname: "alpha", HostID: "a"}); !hostLess(same, lower) || hostLess(lower, same) {
		t.Fatal("hostLess must fall back to host id")
	}
}

func TestDecodeSectionWarnsPerField(t *testing.T) {
	out, warnings := decodeSection(json.RawMessage(`{"serverVersion":42,"context":[],"nodes":"nope","workloads":[{"name":"  "},{"name":"web","desired":-1,"ready":-2,"available":-3}]}`))
	if len(warnings) != 3 || out.ServerVersion != "" || out.Context != "" || len(out.Nodes) != 0 {
		t.Fatalf("out = %+v, warnings = %+v", out, warnings)
	}
	if w := out.Workloads; len(w) != 1 || w[0].Desired != 0 || w[0].Ready != 0 || w[0].Available != 0 {
		t.Fatalf("workloads = %+v, want one clamped entry", w)
	}

	out, warnings = decodeSection(json.RawMessage(`{"nodes":[{"name":"  "}],"workloads":[{"name":""}]}`))
	if len(warnings) != 0 || len(out.Nodes) != 0 || len(out.Workloads) != 0 {
		t.Fatalf("out = %+v, warnings = %+v", out, warnings)
	}
}

func TestCleanListAndNonNegative(t *testing.T) {
	if got := cleanList(nil); got != nil {
		t.Fatalf("cleanList(nil) = %+v", got)
	}
	if got := cleanList([]string{" b ", "", "a", "b"}); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("cleanList = %+v", got)
	}
	if nonNegative(-5) != 0 || nonNegative(5) != 5 {
		t.Fatal("nonNegative did not clamp")
	}
}

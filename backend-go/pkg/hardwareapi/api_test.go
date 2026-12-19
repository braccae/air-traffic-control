package hardwareapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

type inventoryResponse struct {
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
	// Freeze the clock so repeated requests are byte-identical.
	api.now = func() time.Time { return time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC) }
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
		t.Fatalf("seed hardware section: %v", err)
	}
}

func getInventory(t *testing.T, api *API) (*httptest.ResponseRecorder, inventoryResponse) {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodGet, "/api/hardware", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	var body inventoryResponse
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

func TestInventoryEmptyStore(t *testing.T) {
	api, _ := newTestAPI(t)

	rec, body := getInventory(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/hardware = %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content type = %q", ct)
	}
	if !body.Success {
		t.Fatalf("expected success, got %+v", body)
	}
	if body.GeneratedAt != "2026-12-19T12:00:00Z" {
		t.Fatalf("generatedAt = %q", body.GeneratedAt)
	}
	if !body.ReadOnly {
		t.Fatal("readOnly = false, want true")
	}
	if len(body.Hosts) != 0 || len(body.Warnings) != 0 {
		t.Fatalf("unexpected empty-store payload: %+v", body)
	}
	if body.Summary != (Summary{}) {
		t.Fatalf("summary = %+v, want zero", body.Summary)
	}
	// Arrays must encode as [] rather than null.
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw body: %v", err)
	}
	if string(raw["hosts"]) != "[]" || string(raw["warnings"]) != "[]" {
		t.Fatalf("empty lists = %s / %s, want []", raw["hosts"], raw["warnings"])
	}
}

func TestInventoryAggregatesAndSortsHosts(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-z","name":"zeta","shortName":"zeta"}`)
	seedHost(t, store, `{"id":"node-a","name":"Alpha","shortName":"alpha"}`)

	seedSection(t, store, "node-z", `{
		"components":[
			{"kind":"disk","name":"/dev/sdb","detail":"Samsung","serial":"S2","size":"500G","extra":"solid-state (SSD)"},
			{"kind":"disk","name":"/dev/sda","detail":"WDC","serial":"S1","size":"1.8T","extra":"rotational (HDD)"},
			{"kind":"gpu","name":"NVIDIA RTX 3080","detail":"nvidia-smi","serial":"GPU1","size":"10240 MiB"},
			{"kind":"memory","name":"System memory","size":"8 GiB"},
			{"kind":"cpu","name":"AMD EPYC","detail":"1 socket(s), 8 core(s)","extra":"x86_64"},
			{"kind":"system","name":"PowerEdge R740","detail":"Dell Inc.","serial":"7XKQ"}
		],
		"source":"procfs + sysfs + lsblk + lspci",
		"collectedAt":"2026-12-19T12:00:00Z",
		"readOnly":true,
		"warnings":["gpu: no data"]
	}`)
	seedSection(t, store, "node-a", `{
		"components":[
			{"kind":"memory","name":"System memory","size":"16 GiB"},
			{"kind":"cpu","name":"Intel Xeon"},
			{"kind":"gpu","name":"Intel HD Graphics"}
		],
		"source":"procfs",
		"collectedAt":"2026-12-19T11:00:00Z"
	}`)

	rec, body := getInventory(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/hardware = %d: %s", rec.Code, rec.Body.String())
	}

	if len(body.Hosts) != 2 {
		t.Fatalf("hosts = %+v, want 2", body.Hosts)
	}
	// Sorted by hostname, case-insensitively, not by insertion order.
	if body.Hosts[0].Hostname != "Alpha" || body.Hosts[0].HostID != "node-a" {
		t.Fatalf("first host = %+v, want Alpha/node-a", body.Hosts[0])
	}
	if body.Hosts[1].Hostname != "zeta" || body.Hosts[1].HostID != "node-z" {
		t.Fatalf("second host = %+v, want zeta/node-z", body.Hosts[1])
	}

	zeta := body.Hosts[1]
	if zeta.Source != "procfs + sysfs + lsblk + lspci" || zeta.CollectedAt != "2026-12-19T12:00:00Z" {
		t.Fatalf("zeta source/collectedAt = %q/%q", zeta.Source, zeta.CollectedAt)
	}
	if !zeta.ReadOnly {
		t.Fatal("zeta readOnly = false")
	}
	// Disks arrived reversed and are sorted by name.
	if len(zeta.Components.Disk) != 2 || zeta.Components.Disk[0].Name != "/dev/sda" || zeta.Components.Disk[1].Name != "/dev/sdb" {
		t.Fatalf("zeta disks not sorted: %+v", zeta.Components.Disk)
	}
	if zeta.Components.Disk[1].Serial != "S2" || zeta.Components.Disk[1].Size != "500G" {
		t.Fatalf("zeta disk fields = %+v", zeta.Components.Disk[1])
	}
	if len(zeta.Components.CPU) != 1 || zeta.Components.CPU[0].Extra != "x86_64" {
		t.Fatalf("zeta cpu = %+v", zeta.Components.CPU)
	}
	if len(zeta.Components.System) != 1 || zeta.Components.System[0].Serial != "7XKQ" {
		t.Fatalf("zeta system = %+v", zeta.Components.System)
	}

	want := Summary{
		Hosts:       2,
		Components:  9,
		CPU:         2,
		Memory:      2,
		GPU:         2,
		Disk:        2,
		System:      1,
		MemoryTotal: "24 GiB",
	}
	if body.Summary != want {
		t.Fatalf("summary = %+v, want %+v", body.Summary, want)
	}

	if len(body.Warnings) != 1 || body.Warnings[0] != "zeta: gpu: no data" {
		t.Fatalf("warnings = %+v", body.Warnings)
	}
}

func TestInventoryAcceptsEnvelopePayloads(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-envelope","name":"envelope"}`)
	seedHost(t, store, `{"id":"node-data","name":"data"}`)
	seedHost(t, store, `{"id":"node-array","name":"array"}`)
	seedSection(t, store, "node-envelope", `{"hardware":{"components":[{"kind":"cpu","name":"CPU from envelope"}],"source":"env"}}`)
	seedSection(t, store, "node-data", `{"data":{"components":[{"kind":"gpu","name":"GPU from data"}]}}`)
	seedSection(t, store, "node-array", `[{"kind":"disk","name":"/dev/sda"}]`)

	_, body := getInventory(t, api)
	if len(body.Hosts) != 3 {
		t.Fatalf("hosts = %+v, want 3", body.Hosts)
	}
	byID := map[string]Host{}
	for _, host := range body.Hosts {
		byID[host.HostID] = host
	}
	if got := byID["node-envelope"].Components.CPU; len(got) != 1 || got[0].Name != "CPU from envelope" {
		t.Fatalf("envelope cpu = %+v", got)
	}
	if got := byID["node-data"].Components.GPU; len(got) != 1 || got[0].Name != "GPU from data" {
		t.Fatalf("data gpu = %+v", got)
	}
	if got := byID["node-array"].Components.Disk; len(got) != 1 || got[0].Name != "/dev/sda" {
		t.Fatalf("array disk = %+v", got)
	}
	if len(body.Warnings) != 0 {
		t.Fatalf("warnings = %+v, want none", body.Warnings)
	}
}

func TestInventoryMalformedSectionIsPerHostWarning(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-bad","name":"broken"}`)
	seedHost(t, store, `{"id":"node-ok","name":"healthy"}`)
	seedSection(t, store, "node-bad", `{not json`)
	seedSection(t, store, "node-ok", `{"components":[{"kind":"cpu","name":"CPU"}]}`)

	rec, body := getInventory(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/hardware = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if len(body.Hosts) != 2 {
		t.Fatalf("hosts = %+v, want both hosts", body.Hosts)
	}

	broken := body.Hosts[0]
	if broken.HostID != "node-bad" {
		t.Fatalf("first host = %+v", broken)
	}
	if len(broken.Warnings) != 1 || !strings.HasPrefix(broken.Warnings[0], "malformed hardware section:") {
		t.Fatalf("malformed host warnings = %+v", broken.Warnings)
	}
	if broken.Components.CPU == nil || len(broken.Components.CPU) != 0 {
		t.Fatalf("malformed host components = %+v, want empty non-nil groups", broken.Components)
	}
	if len(body.Warnings) != 1 || !strings.HasPrefix(body.Warnings[0], "broken: malformed hardware section:") {
		t.Fatalf("top-level warnings = %+v", body.Warnings)
	}
}

func TestInventoryPartialSectionKeepsGoodFields(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{
		"components":[
			{"kind":"cpu","name":"CPU A"},
			{"kind":"bogus","name":"Mystery card"},
			{"kind":"gpu"},
			42
		],
		"source":42,
		"collectedAt":"2026-12-19T12:00:00Z",
		"warnings":"nope"
	}`)

	rec, body := getInventory(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/hardware = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Hosts) != 1 {
		t.Fatalf("hosts = %+v", body.Hosts)
	}
	host := body.Hosts[0]
	if len(host.Components.CPU) != 1 || host.Components.CPU[0].Name != "CPU A" {
		t.Fatalf("partial host cpu = %+v", host.Components.CPU)
	}
	if host.Source != "" || host.CollectedAt != "2026-12-19T12:00:00Z" {
		t.Fatalf("partial host source/collectedAt = %q/%q", host.Source, host.CollectedAt)
	}
	joined := strings.Join(host.Warnings, "\n")
	for _, want := range []string{"source:", "warnings:", "unknown kind", "missing name", "component 3:"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("warnings %q missing %q", joined, want)
		}
	}
}

func TestInventoryHostWithoutSectionIsSkipped(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedSection(t, store, "node-b", `{"components":[{"kind":"cpu","name":"CPU"}]}`)

	_, body := getInventory(t, api)
	if len(body.Hosts) != 1 || body.Hosts[0].HostID != "node-b" {
		t.Fatalf("hosts = %+v, want only node-b", body.Hosts)
	}
}

func TestInventoryHostWithNoComponentsIsValidEntry(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{"components":[]}`)

	rec, body := getInventory(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/hardware = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Hosts) != 1 {
		t.Fatalf("hosts = %+v", body.Hosts)
	}
	host := body.Hosts[0]
	for kind, list := range map[string][]Component{
		"cpu": host.Components.CPU, "memory": host.Components.Memory, "gpu": host.Components.GPU,
		"disk": host.Components.Disk, "system": host.Components.System,
	} {
		if list == nil || len(list) != 0 {
			t.Fatalf("%s = %+v, want empty non-nil", kind, list)
		}
	}
	if body.Summary.Hosts != 1 || body.Summary.Components != 0 {
		t.Fatalf("summary = %+v", body.Summary)
	}
}

func TestInventoryMethodNotAllowed(t *testing.T) {
	api, _ := newTestAPI(t)

	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodPost, "/api/hardware", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/hardware = %d, want 405", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body["success"] != false || body["error"] != "Method not allowed" {
		t.Fatalf("error payload = %+v", body)
	}
}

func TestInventoryStoreErrorIsReported(t *testing.T) {
	api, store := newTestAPI(t)

	if err := store.SQLDB().Close(); err != nil {
		t.Fatalf("close store db: %v", err)
	}

	rec, _ := getInventory(t, api)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET /api/hardware on closed store = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body["success"] != false || body["error"] == "" {
		t.Fatalf("error payload = %+v", body)
	}
}

func TestInventoryHonorsContextCancellation(t *testing.T) {
	api, _ := newTestAPI(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := api.Snapshot(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Snapshot(canceled) error = %v, want context.Canceled", err)
	}
}

func TestInventoryIsDeterministic(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-3","name":"charlie"}`)
	seedHost(t, store, `{"id":"node-1","name":"alpha"}`)
	seedHost(t, store, `{"id":"node-2","name":"bravo"}`)
	for _, id := range []string{"node-3", "node-1", "node-2"} {
		seedSection(t, store, id, `{
			"components":[
				{"kind":"gpu","name":"GPU B"},
				{"kind":"gpu","name":"GPU A"},
				{"kind":"disk","name":"/dev/sdb"},
				{"kind":"disk","name":"/dev/sda"},
				{"kind":"memory","name":"System memory","size":"16 GiB"}
			],
			"warnings":["two", "one"]
		}`)
	}

	mux := http.NewServeMux()
	api.Register(mux)
	do := func() string {
		req := httptest.NewRequest(http.MethodGet, "/api/hardware", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/hardware = %d: %s", rec.Code, rec.Body.String())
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

func TestInventoryWarningsAreSortedAndPrefixed(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-b", `{"components":[],"warnings":["zeta warning","alpha warning"]}`)
	seedSection(t, store, "node-a", `{"components":[],"warnings":["middle warning"]}`)

	_, body := getInventory(t, api)
	want := []string{
		"alpha: middle warning",
		"beta: alpha warning",
		"beta: zeta warning",
	}
	if strings.Join(body.Warnings, "|") != strings.Join(want, "|") {
		t.Fatalf("warnings = %+v, want %+v", body.Warnings, want)
	}
}

func TestInventoryNeverProbesHosts(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for _, forbidden := range []string{`"os/exec"`, `"net"`, `"golang.org/x/crypto/ssh"`} {
			if strings.Contains(string(source), forbidden) {
				t.Fatalf("%s imports %s; the aggregation API must never probe a host", name, forbidden)
			}
		}
	}
}

func TestParseSize(t *testing.T) {
	cases := []struct {
		in   string
		want int64
		ok   bool
	}{
		{"16 GiB", 16 << 30, true},
		{"1024 MiB", 1024 << 20, true},
		{"931.5G", 931_500_000_000, true},
		{"0 B", 0, true},
		{"", 0, false},
		{"many GiB", 0, false},
		{"-1 GiB", 0, false},
	}
	for _, tc := range cases {
		got, ok := parseSize(tc.in)
		if ok != tc.ok || (ok && got != tc.want) {
			t.Errorf("parseSize(%q) = %d, %v; want %d, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

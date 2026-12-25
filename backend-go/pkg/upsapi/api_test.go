package upsapi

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

type upsResponse struct {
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

func getUPS(t *testing.T, api *API) (*httptest.ResponseRecorder, upsResponse) {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodGet, "/api/ups", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	var body upsResponse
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

func seedUPSSection(t *testing.T, store *hostcache.Store, hostID, raw string) {
	t.Helper()
	if err := store.UpsertHostSection(hostID, sectionName, json.RawMessage(raw)); err != nil {
		t.Fatalf("seed ups section for %s: %v", hostID, err)
	}
}

func TestNewAPIRequiresStore(t *testing.T) {
	if _, err := NewAPI(Options{}); err == nil {
		t.Fatal("expected an error for a nil store")
	}
}

func TestOverviewEmptyStore(t *testing.T) {
	api, _ := newTestAPI(t)

	rec, body := getUPS(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ups = %d: %s", rec.Code, rec.Body.String())
	}
	if !body.Success {
		t.Fatalf("expected success, got %+v", body)
	}
	if len(body.Hosts) != 0 || len(body.Warnings) != 0 || body.Totals != (Totals{}) {
		t.Fatalf("empty-store payload = %+v", body)
	}
	// An empty overview must encode slices as [] rather than null.
	if !strings.Contains(rec.Body.String(), `"hosts":[]`) || !strings.Contains(rec.Body.String(), `"warnings":[]`) {
		t.Fatalf("empty payload has null lists: %s", rec.Body.String())
	}
}

func TestOverviewAggregatesTwoHostsSorted(t *testing.T) {
	api, store := newTestAPI(t)

	// Seeded out of order: the response must sort by hostname.
	seedHost(t, store, `{"id":"node-b","name":"beta","shortName":"beta","datacenter":"dc-2"}`)
	seedUPSSection(t, store, "node-b", `{"devices":[{"name":"ups-b","status":["OL"],"batteryCharge":100,"load":10}],"source":"upsc"}`)

	seedHost(t, store, `{"id":"node-a","name":"alpha","shortName":"alpha","datacenter":"dc-1"}`)
	seedUPSSection(t, store, "node-a", `{"devices":[
		{"name":"ups-z","status":["OL","CHRG"],"batteryCharge":99,"batteryRuntime":3600,"load":22.5,"inputVoltage":230,"outputVoltage":229.8,"batteryVoltage":27.1,"temperatureC":31},
		{"name":"ups-a","status":["OB","LB","OVER"],"onBattery":true,"lowBattery":true,"overloaded":true,"batteryCharge":12.5,"batteryRuntime":300,"load":88}
	],"source":"upsc","warnings":["upsc usb failed: timeout"]}`)

	rec, body := getUPS(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ups = %d: %s", rec.Code, rec.Body.String())
	}

	if len(body.Hosts) != 2 {
		t.Fatalf("hosts = %+v, want 2", body.Hosts)
	}
	if body.Hosts[0].Hostname != "alpha" || body.Hosts[1].Hostname != "beta" {
		t.Fatalf("host order = %q, %q", body.Hosts[0].Hostname, body.Hosts[1].Hostname)
	}
	if body.Hosts[0].Datacenter != "dc-1" || body.Hosts[1].Datacenter != "dc-2" {
		t.Fatalf("datacenters = %q, %q", body.Hosts[0].Datacenter, body.Hosts[1].Datacenter)
	}

	alpha := body.Hosts[0]
	if len(alpha.Devices) != 2 || alpha.Devices[0].Name != "ups-a" || alpha.Devices[1].Name != "ups-z" {
		t.Fatalf("alpha devices = %+v, want sorted ups-a, ups-z", alpha.Devices)
	}
	z := alpha.Devices[1]
	if z.BatteryCharge != 99 || z.BatteryRuntime != 3600 || z.Load != 22.5 || z.InputVoltage != 230 || z.TemperatureC != 31 {
		t.Fatalf("ups-z fields = %+v", z)
	}
	if len(z.Status) != 2 || z.Status[0] != "OL" || z.Status[1] != "CHRG" {
		t.Fatalf("ups-z status = %+v", z.Status)
	}

	want := Totals{Hosts: 2, HostsWithDevices: 2, Devices: 3, OnBattery: 1, LowBattery: 1, Overloaded: 1}
	if body.Totals != want {
		t.Fatalf("totals = %+v, want %+v", body.Totals, want)
	}

	// The plugin's own warning is surfaced per host and in the summary list.
	if len(alpha.Warnings) != 1 || !strings.Contains(alpha.Warnings[0], "upsc usb failed") {
		t.Fatalf("alpha warnings = %+v", alpha.Warnings)
	}
	if len(body.Warnings) != 1 || !strings.HasPrefix(body.Warnings[0], "alpha: ") {
		t.Fatalf("summary warnings = %+v", body.Warnings)
	}
}

func TestOverviewSkipsHostWithoutSection(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedUPSSection(t, store, "node-b", `{"devices":[{"name":"ups-b","status":["OL"]}]}`)

	_, body := getUPS(t, api)
	if len(body.Hosts) != 1 || body.Hosts[0].HostID != "node-b" {
		t.Fatalf("hosts = %+v, want only node-b", body.Hosts)
	}
	if body.Totals.Hosts != 1 || body.Totals.HostsWithDevices != 1 || body.Totals.Devices != 1 {
		t.Fatalf("totals = %+v", body.Totals)
	}
}

func TestOverviewMalformedSectionIsPerHostWarning(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedUPSSection(t, store, "node-a", `{not json`)

	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedUPSSection(t, store, "node-b", `{"devices":[
		{"name":"ups-1","batteryCharge":"oops"},
		{"batteryCharge":42},
		{"name":"ups-2","status":"OL, CHRG","batteryCharge":"88.5","batteryRuntime":"1800"}
	]}`)

	rec, body := getUPS(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ups = %d, want 200 even with malformed sections: %s", rec.Code, rec.Body.String())
	}
	if len(body.Hosts) != 2 {
		t.Fatalf("hosts = %+v, want both hosts", body.Hosts)
	}

	alpha := body.Hosts[0]
	if len(alpha.Devices) != 0 || len(alpha.Warnings) == 0 {
		t.Fatalf("alpha = %+v, want no devices and a warning", alpha)
	}
	if !strings.Contains(strings.Join(alpha.Warnings, " "), "not a JSON object or device list") {
		t.Fatalf("alpha warnings = %+v", alpha.Warnings)
	}

	beta := body.Hosts[1]
	if len(beta.Devices) != 2 {
		t.Fatalf("beta devices = %+v, want the two named devices", beta.Devices)
	}
	// Numeric strings decode and the status string is split into words.
	if beta.Devices[1].Name != "ups-2" || beta.Devices[1].BatteryCharge != 88.5 || beta.Devices[1].BatteryRuntime != 1800 {
		t.Fatalf("ups-2 = %+v", beta.Devices[1])
	}
	if len(beta.Devices[1].Status) != 2 || beta.Devices[1].Status[0] != "OL" || beta.Devices[1].Status[1] != "CHRG" {
		t.Fatalf("ups-2 status = %+v", beta.Devices[1].Status)
	}
	joined := strings.Join(beta.Warnings, " ")
	if !strings.Contains(joined, "non-numeric batteryCharge") || !strings.Contains(joined, "missing name") {
		t.Fatalf("beta warnings = %+v", beta.Warnings)
	}
	// The malformed host is still counted; it just has no devices.
	if body.Totals.Hosts != 2 || body.Totals.HostsWithDevices != 1 {
		t.Fatalf("totals = %+v", body.Totals)
	}
}

func TestOverviewAcceptsEnvelopeAndLegacyShapes(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedUPSSection(t, store, "node-a", `{"ups":{"devices":[{"name":"ups-a","status":["OL"]}]}}`)

	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedUPSSection(t, store, "node-b", `[{"name":"ups-b","status":["OB"],"onBattery":true}]`)

	seedHost(t, store, `{"id":"node-c","name":"gamma"}`)
	seedUPSSection(t, store, "node-c", `{"pluginId":"system/ups","data":{"devices":[{"name":"ups-c","status":["OL"]}]}}`)

	_, body := getUPS(t, api)
	if len(body.Hosts) != 3 {
		t.Fatalf("hosts = %+v, want 3", body.Hosts)
	}
	for _, host := range body.Hosts {
		if len(host.Devices) != 1 {
			t.Fatalf("%s devices = %+v, want one", host.Hostname, host.Devices)
		}
	}
	if body.Totals.OnBattery != 1 {
		t.Fatalf("totals = %+v", body.Totals)
	}
}

func TestOverviewMethodNotAllowed(t *testing.T) {
	api, _ := newTestAPI(t)

	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodPost, "/api/ups", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/ups = %d, want 405", rec.Code)
	}
}

func TestOverviewStoreErrorIsReported(t *testing.T) {
	api, store := newTestAPI(t)

	if err := store.SQLDB().Close(); err != nil {
		t.Fatalf("close store db: %v", err)
	}

	rec, _ := getUPS(t, api)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET /api/ups on closed store = %d, want 500: %s", rec.Code, rec.Body.String())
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

	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedUPSSection(t, store, "node-b", `{"devices":[{"name":"ups-z"},{"name":"ups-a"}],"warnings":["w2","w1"]}`)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedUPSSection(t, store, "node-a", `{"devices":[{"name":"ups-m"}]}`)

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
		req := httptest.NewRequest(http.MethodGet, "/api/ups", nil)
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

func TestOverviewInstantCommands(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedUPSSection(t, store, "node-a", `{"devices":[
		{"name":"ups-a","commands":[
			{"name":"shutdown.return","description":" Return after shutdown "},
			{"name":"load.off"},
			{"name":"  "},
			{"name":""},
			{"name":"load.off","description":"duplicate"},
			{"description":"no name"},
			"beeper.disable",
			{"name":5},
			null
		]},
		{"name":"ups-b","commands":null}
	]}`)

	_, body := getUPS(t, api)
	if len(body.Hosts) != 1 || len(body.Hosts[0].Devices) != 2 {
		t.Fatalf("hosts = %+v, want one host with two devices", body.Hosts)
	}

	commands := body.Hosts[0].Devices[0].Commands
	want := []Command{
		{Name: "shutdown.return", Description: "Return after shutdown"},
		{Name: "load.off"},
	}
	if len(commands) != len(want) {
		t.Fatalf("commands = %+v, want %+v", commands, want)
	}
	for i := range want {
		if commands[i] != want[i] {
			t.Errorf("commands[%d] = %+v, want %+v", i, commands[i], want[i])
		}
	}
	if len(body.Hosts[0].Devices[1].Commands) != 0 {
		t.Errorf("ups-b commands = %+v, want none for a null field", body.Hosts[0].Devices[1].Commands)
	}
}

func TestOverviewCommandsNotAListWarns(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedUPSSection(t, store, "node-a", `{"devices":[{"name":"ups-a","commands":"load.off"}]}`)

	_, body := getUPS(t, api)
	if len(body.Hosts) != 1 {
		t.Fatalf("hosts = %+v, want one", body.Hosts)
	}
	host := body.Hosts[0]
	if len(host.Devices) != 1 || host.Devices[0].Name != "ups-a" {
		t.Fatalf("devices = %+v, want ups-a to survive", host.Devices)
	}
	if len(host.Warnings) != 1 || !strings.Contains(host.Warnings[0], "ignoring commands: not a list") {
		t.Fatalf("warnings = %+v, want the commands type warning", host.Warnings)
	}
}

func TestOverviewShutdownCapabilities(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-with","name":"alpha"}`)
	seedUPSSection(t, store, "node-with", `{"devices":[{"name":"ups-1","status":["OL"]}]}`)

	seedHost(t, store, `{"id":"node-empty","name":"beta"}`)
	seedUPSSection(t, store, "node-empty", `{"devices":[],"warnings":["no UPS devices reported by upsc"]}`)

	seedHost(t, store, `{"id":"node-bad","name":"gamma"}`)
	seedUPSSection(t, store, "node-bad", `{not json`)

	rec, body := getUPS(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ups = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Hosts) != 3 {
		t.Fatalf("hosts = %+v, want 3", body.Hosts)
	}

	alpha := body.Hosts[0]
	if !alpha.ShutdownCapable {
		t.Errorf("alpha.ShutdownCapable = false, want true")
	}
	wantActions := []string{"configure_shutdown", "graceful_shutdown"}
	if len(alpha.ShutdownActions) != len(wantActions) ||
		alpha.ShutdownActions[0] != wantActions[0] ||
		alpha.ShutdownActions[1] != wantActions[1] {
		t.Errorf("alpha.ShutdownActions = %v, want %v", alpha.ShutdownActions, wantActions)
	}

	for _, host := range body.Hosts[1:] {
		if host.ShutdownCapable {
			t.Errorf("%s.ShutdownCapable = true, want false", host.Hostname)
		}
		if len(host.ShutdownActions) != 0 {
			t.Errorf("%s.ShutdownActions = %v, want empty", host.Hostname, host.ShutdownActions)
		}
	}

	// Verify wire JSON includes shutdownCapable for all hosts and omits
	// shutdownActions when shutdownCapable is false.
	var wire struct {
		Hosts []map[string]any `json:"hosts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &wire); err != nil {
		t.Fatalf("unmarshal wire hosts: %v", err)
	}
	if wire.Hosts[0]["shutdownCapable"] != true {
		t.Errorf("wire alpha shutdownCapable = %v, want true", wire.Hosts[0]["shutdownCapable"])
	}
	if _, ok := wire.Hosts[0]["shutdownActions"]; !ok {
		t.Error("wire alpha missing shutdownActions")
	}
	for i := 1; i < len(wire.Hosts); i++ {
		if wire.Hosts[i]["shutdownCapable"] != false {
			t.Errorf("wire host[%d] shutdownCapable = %v, want false", i, wire.Hosts[i]["shutdownCapable"])
		}
		if _, exists := wire.Hosts[i]["shutdownActions"]; exists {
			t.Errorf("wire host[%d] must omit shutdownActions when shutdownCapable is false", i)
		}
	}
}

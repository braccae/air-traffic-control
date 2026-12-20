package bmcapi

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

type bmcResponse struct {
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

func seedSection(t *testing.T, store *hostcache.Store, hostID, raw string) {
	t.Helper()
	if err := store.UpsertHostSection(hostID, sectionName, json.RawMessage(raw)); err != nil {
		t.Fatalf("seed bmc section for %s: %v", hostID, err)
	}
}

func getBMC(t *testing.T, api *API) (*httptest.ResponseRecorder, bmcResponse) {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodGet, "/api/bmc", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	var body bmcResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode response %q: %v", rec.Body.String(), err)
		}
	}
	return rec, body
}

func hostByName(t *testing.T, hosts []Host, name string) Host {
	t.Helper()
	for _, host := range hosts {
		if host.Hostname == name {
			return host
		}
	}
	t.Fatalf("host %q not found in %+v", name, hosts)
	return Host{}
}

func TestNewAPIRequiresStore(t *testing.T) {
	if _, err := NewAPI(Options{}); err == nil {
		t.Fatal("expected an error for a nil store")
	}
}

func TestOverviewEmptyStore(t *testing.T) {
	api, _ := newTestAPI(t)

	rec, body := getBMC(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/bmc = %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content type = %q", ct)
	}
	if !body.Success || len(body.Hosts) != 0 || len(body.Warnings) != 0 || body.Totals != (Totals{}) {
		t.Fatalf("empty-store payload = %+v", body)
	}
	if !strings.Contains(rec.Body.String(), `"hosts":[]`) || !strings.Contains(rec.Body.String(), `"warnings":[]`) {
		t.Fatalf("empty payload has null lists: %s", rec.Body.String())
	}
}

func TestOverviewSkipsHostWithoutSection(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-none","name":"none"}`)
	seedHost(t, store, `{"id":"node-short","shortName":"shorty"}`)
	seedHost(t, store, `{"id":"node-id"}`)
	seedSection(t, store, "node-short", `{"power":{"state":"off"}}`)
	seedSection(t, store, "node-id", `{"power":{"state":"on"}}`)

	_, body := getBMC(t, api)
	if len(body.Hosts) != 2 {
		t.Fatalf("hosts = %+v, want 2", body.Hosts)
	}
	// Hostname falls back to shortName and finally id; order follows hostname.
	if body.Hosts[0].Hostname != "node-id" || body.Hosts[1].Hostname != "shorty" {
		t.Fatalf("hostnames = %q, %q", body.Hosts[0].Hostname, body.Hosts[1].Hostname)
	}
	if body.Totals.Hosts != 2 || body.Totals.PowerOn != 1 || body.Totals.PowerOff != 1 {
		t.Fatalf("totals = %+v", body.Totals)
	}
}

func TestOverviewDirectPayload(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha","shortName":"a","datacenter":"dc-1"}`)
	seedSection(t, store, "node-a", `{
		"tool":"ipmitool",
		"power":{"state":" On ","raw":"Chassis Power is on"},
		"controller":{"firmwareRevision":"4.10","manufacturer":"Super Micro Computer Inc.","product":"X12 AST2600 BMC","ipmiVersion":"2.0","deviceId":"32","deviceRevision":"1","manufacturerId":"ignored"},
		"sensors":[
			{"name":"FAN1","reading":"na","status":"na","available":false},
			{"name":"CPU Temp","reading":"38.000","unit":"degrees C","status":"ok","available":true,"value":38}
		],
		"fru":{"chassisType":"Rack Mount Chassis","productManufacturer":"Supermicro","productName":"SYS-1029P-WTR","productPartNumber":"P1","productSerial":"S123","boardManufacturer":"SMCI","boardProduct":"X11DPH-T","boardSerial":"B456"},
		"warnings":["mc info: timeout"],
		"collectedAt":"2026-12-19T12:00:00Z",
		"readOnly":true
	}`)

	rec, body := getBMC(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/bmc = %d: %s", rec.Code, rec.Body.String())
	}
	host := body.Hosts[0]
	if host.HostID != "node-a" || host.Hostname != "alpha" || host.Datacenter != "dc-1" {
		t.Fatalf("host metadata = %+v", host)
	}
	if host.Power.State != "on" || host.Power.Raw != "Chassis Power is on" {
		t.Fatalf("power = %+v", host.Power)
	}
	wantController := Controller{FirmwareRevision: "4.10", Manufacturer: "Super Micro Computer Inc.", Product: "X12 AST2600 BMC", IPMIVersion: "2.0", DeviceID: "32", DeviceRevision: "1"}
	if host.Controller != wantController {
		t.Fatalf("controller = %+v, want %+v", host.Controller, wantController)
	}
	if len(host.Sensors) != 2 || host.Sensors[0].Name != "CPU Temp" || host.Sensors[1].Name != "FAN1" {
		t.Fatalf("sensors = %+v, want sorted CPU Temp, FAN1", host.Sensors)
	}
	if value := host.Sensors[0].Value; value == nil || *value != 38 || !host.Sensors[0].Available {
		t.Fatalf("CPU Temp = %+v", host.Sensors[0])
	}
	if host.Sensors[1].Value != nil || host.Sensors[1].Available {
		t.Fatalf("FAN1 = %+v", host.Sensors[1])
	}
	if host.FRU == nil || host.FRU.ProductName != "SYS-1029P-WTR" || host.FRU.BoardSerial != "B456" {
		t.Fatalf("fru = %+v", host.FRU)
	}
	if strings.Join(host.Warnings, "|") != "mc info: timeout" {
		t.Fatalf("warnings = %+v", host.Warnings)
	}
	if body.Totals != (Totals{Hosts: 1, HostsWithSensors: 1, Sensors: 2, SensorsAvailable: 1, PowerOn: 1}) {
		t.Fatalf("totals = %+v", body.Totals)
	}
}

func TestOverviewAcceptsEnvelopesAndSurvivesJunk(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-env","name":"envelope"}`)
	seedSection(t, store, "node-env", `{"bmc":{"power":{"state":"off"},"sensors":[{"name":"S1","value":1}]}}`)
	seedHost(t, store, `{"id":"node-data","name":"data"}`)
	seedSection(t, store, "node-data", `{"data":{"controller":{"product":"P"},"fru":{"productName":"N"}}}`)
	seedHost(t, store, `{"id":"node-junk","name":"junk"}`)
	seedSection(t, store, "node-junk", `[1,2,3]`)
	seedHost(t, store, `{"id":"node-bad-env","name":"bad-envelope"}`)
	seedSection(t, store, "node-bad-env", `{"bmc":42}`)

	_, body := getBMC(t, api)
	if len(body.Hosts) != 4 {
		t.Fatalf("hosts = %+v, want 4", body.Hosts)
	}
	if env := hostByName(t, body.Hosts, "envelope"); env.Power.State != "off" || len(env.Sensors) != 1 {
		t.Fatalf("envelope host = %+v", env)
	}
	if data := hostByName(t, body.Hosts, "data"); data.Controller.Product != "P" || data.FRU == nil || data.FRU.ProductName != "N" {
		t.Fatalf("data host = %+v", data)
	}
	junk := hostByName(t, body.Hosts, "junk")
	if junk.Power.State != "unknown" || len(junk.Warnings) != 1 || !strings.Contains(junk.Warnings[0], "malformed bmc section") {
		t.Fatalf("junk host = %+v", junk)
	}
	badEnv := hostByName(t, body.Hosts, "bad-envelope")
	if len(badEnv.Warnings) != 1 || !strings.Contains(badEnv.Warnings[0], "envelope is not an object") {
		t.Fatalf("bad-envelope host = %+v", badEnv)
	}
	if body.Totals.PowerOff != 1 || body.Totals.PowerUnknown != 3 {
		t.Fatalf("totals = %+v", body.Totals)
	}
}

func TestOverviewMalformedSensorsAreSkippedIndividually(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{"sensors":[
		42,
		{"reading":"1"},
		{"name":"good-1","reading":"10","value":10},
		{"name":"bad-value","value":"hot"},
		{"name":"null-value","value":null},
		{"name":"good-2","value":"12.5","available":"not-a-bool"}
	]}`)
	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedSection(t, store, "node-b", `{"sensors":"nope"}`)

	_, body := getBMC(t, api)
	alpha := hostByName(t, body.Hosts, "alpha")
	if len(alpha.Sensors) != 3 || alpha.Sensors[0].Name != "good-1" || alpha.Sensors[1].Name != "good-2" || alpha.Sensors[2].Name != "null-value" {
		t.Fatalf("alpha sensors = %+v, want good-1, good-2, null-value", alpha.Sensors)
	}
	if v := alpha.Sensors[0].Value; v == nil || *v != 10 {
		t.Fatalf("good-1 value = %v", alpha.Sensors[0].Value)
	}
	if v := alpha.Sensors[1].Value; v == nil || *v != 12.5 || alpha.Sensors[1].Available {
		t.Fatalf("good-2 = %+v", alpha.Sensors[1])
	}
	if alpha.Sensors[2].Value != nil {
		t.Fatalf("null-value = %+v, want nil Value", alpha.Sensors[2])
	}
	joined := strings.Join(alpha.Warnings, "\n")
	for _, want := range []string{"not an object", "missing name", "non-numeric"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("alpha warnings %q missing %q", joined, want)
		}
	}
	if beta := hostByName(t, body.Hosts, "beta"); len(beta.Warnings) != 1 || !strings.Contains(beta.Warnings[0], "not a list") {
		t.Fatalf("beta = %+v", beta)
	}
}

func TestOverviewPowerNormalization(t *testing.T) {
	api, store := newTestAPI(t)

	cases := []struct{ id, name, raw string }{
		{"node-1", "spacey", `{"power":{"state":"On "}}`},
		{"node-2", "standby", `{"power":{"state":"standby"}}`},
		{"node-3", "numeric", `{"power":{"state":1}}`},
		{"node-4", "not-object", `{"power":[]}`},
		{"node-5", "off", `{"power":{"state":"off","raw":"Chassis Power is off"}}`},
	}
	for _, tc := range cases {
		seedHost(t, store, `{"id":"`+tc.id+`","name":"`+tc.name+`"}`)
		seedSection(t, store, tc.id, tc.raw)
	}

	_, body := getBMC(t, api)
	if got := hostByName(t, body.Hosts, "spacey").Power.State; got != "on" {
		t.Fatalf("spacey power = %q, want on", got)
	}
	standby := hostByName(t, body.Hosts, "standby")
	if standby.Power.State != "unknown" || !strings.Contains(strings.Join(standby.Warnings, " "), `"standby"`) {
		t.Fatalf("standby = %+v", standby)
	}
	if numeric := hostByName(t, body.Hosts, "numeric"); !strings.Contains(strings.Join(numeric.Warnings, " "), "is not a string") {
		t.Fatalf("numeric = %+v", numeric)
	}
	if notObject := hostByName(t, body.Hosts, "not-object"); !strings.Contains(strings.Join(notObject.Warnings, " "), "not an object") {
		t.Fatalf("not-object = %+v", notObject)
	}
	if off := hostByName(t, body.Hosts, "off"); off.Power.State != "off" || off.Power.Raw != "Chassis Power is off" {
		t.Fatalf("off = %+v", off)
	}
	want := Totals{Hosts: 5, PowerOn: 1, PowerOff: 1, PowerUnknown: 3}
	if body.Totals != want {
		t.Fatalf("totals = %+v, want %+v", body.Totals, want)
	}
}

func TestOverviewDeterministicAndTotals(t *testing.T) {
	api, store := newTestAPI(t)

	// Seeded out of order: the response must sort hosts and sensors.
	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedSection(t, store, "node-b", `{"power":{"state":"off"},"sensors":[{"name":"zeta","available":true},{"name":"alpha"},{"name":"mike","available":true}],"warnings":["w2","w1"]}`)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{"power":{"state":"on"},"sensors":[{"name":"fan-b","available":true},{"name":"fan-a"}]}`)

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

	if first.Hosts[0].Hostname != "alpha" || first.Hosts[1].Hostname != "beta" {
		t.Fatalf("host order = %q, %q", first.Hosts[0].Hostname, first.Hosts[1].Hostname)
	}
	beta := first.Hosts[1]
	if names := []string{beta.Sensors[0].Name, beta.Sensors[1].Name, beta.Sensors[2].Name}; strings.Join(names, ",") != "alpha,mike,zeta" {
		t.Fatalf("beta sensors = %v, want sorted alpha,mike,zeta", names)
	}
	want := Totals{Hosts: 2, HostsWithSensors: 2, Sensors: 5, SensorsAvailable: 3, PowerOn: 1, PowerOff: 1}
	if first.Totals != want {
		t.Fatalf("totals = %+v, want %+v", first.Totals, want)
	}
	if got := strings.Join(first.Warnings, "|"); got != "beta: w1|beta: w2" {
		t.Fatalf("warnings = %q", got)
	}
}

func TestOverviewMethodNotAllowed(t *testing.T) {
	api, _ := newTestAPI(t)

	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(http.MethodPost, "/api/bmc", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/bmc = %d, want 405", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body["success"] != false || body["error"] != "Method not allowed" {
		t.Fatalf("error payload = %+v", body)
	}
}

func TestOverviewStoreErrorIsReported(t *testing.T) {
	api, store := newTestAPI(t)

	if err := store.SQLDB().Close(); err != nil {
		t.Fatalf("close store db: %v", err)
	}
	rec, _ := getBMC(t, api)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET /api/bmc on closed store = %d, want 500: %s", rec.Code, rec.Body.String())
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
	if _, err := store.SQLDB().Exec(`DROP TABLE host_section_cache`); err != nil {
		t.Fatalf("drop section table: %v", err)
	}
	rec, _ := getBMC(t, api)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "read bmc section") {
		t.Fatalf("GET /api/bmc with a broken section table = %d: %s", rec.Code, rec.Body.String())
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

// stepContext fails its Err check on a chosen call so the context checks
// between the synchronous store reads can be exercised.
type stepContext struct {
	context.Context
	errs []error
	call int
}

func (c *stepContext) Err() error {
	if c.call >= len(c.errs) {
		return nil
	}
	err := c.errs[c.call]
	c.call++
	return err
}

func TestSnapshotStopsBetweenStoreReads(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{"power":{"state":"on"}}`)

	// One host makes four Err checks: before and after GetAllHosts, then
	// before and after GetHostSection.
	for _, cancelAt := range []int{1, 2, 3, 4} {
		errs := make([]error, cancelAt)
		errs[cancelAt-1] = context.Canceled
		ctx := &stepContext{Context: context.Background(), errs: errs}
		if _, err := api.Snapshot(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel at check %d: err = %v, want context.Canceled", cancelAt, err)
		}
	}
}

func TestOverviewEmptySectionWarns(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-empty","name":"empty"}`)
	if _, err := store.SQLDB().Exec(
		`INSERT INTO host_section_cache (host_id, section, data_json, updated_at) VALUES (?, ?, ?, ?)`,
		"node-empty", sectionName, "", 0,
	); err != nil {
		t.Fatalf("seed empty section: %v", err)
	}
	seedHost(t, store, `{"id":"node-null","name":"null"}`)
	seedSection(t, store, "node-null", `null`)

	_, body := getBMC(t, api)
	if len(body.Hosts) != 2 {
		t.Fatalf("hosts = %+v, want 2", body.Hosts)
	}
	for _, host := range body.Hosts {
		if len(host.Warnings) != 1 || host.Warnings[0] != "bmc section is empty" {
			t.Fatalf("%s warnings = %+v", host.Hostname, host.Warnings)
		}
		if host.Power.State != "unknown" {
			t.Fatalf("%s power = %+v", host.Hostname, host.Power)
		}
	}
	if body.Totals.PowerUnknown != 2 {
		t.Fatalf("totals = %+v", body.Totals)
	}
}

func TestOverviewPartTolerance(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{"controller":[1,2],"fru":"nope","warnings":"nope"}`)
	seedHost(t, store, `{"id":"node-b","name":"beta"}`)
	seedSection(t, store, "node-b", `{"controller":{"product":42},"fru":{"productName":42}}`)

	_, body := getBMC(t, api)
	alpha := hostByName(t, body.Hosts, "alpha")
	if alpha.Controller != (Controller{}) || alpha.FRU != nil {
		t.Fatalf("alpha = %+v, want dropped controller/fru", alpha)
	}
	joined := strings.Join(alpha.Warnings, "\n")
	for _, want := range []string{"controller is not an object", "fru is not an object", "warnings field is not a list of strings"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("alpha warnings %q missing %q", joined, want)
		}
	}
	beta := hostByName(t, body.Hosts, "beta")
	joined = strings.Join(beta.Warnings, "\n")
	for _, want := range []string{"controller:", "fru:"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("beta warnings %q missing %q", joined, want)
		}
	}
}

func TestPackageNeverProbesHosts(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	forbiddenImports := map[string]bool{"os/exec": true, "net": true, "golang.org/x/crypto/ssh": true, "unsafe": true}
	clientCalls := []string{"http.Client", "http.Get(", "http.Post(", "http.DefaultClient", "http.NewRequest"}

	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, source, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range file.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if forbiddenImports[path] {
				t.Fatalf("%s imports %s; the aggregation API must never probe a host", name, path)
			}
		}
		for _, call := range clientCalls {
			if strings.Contains(string(source), call) {
				t.Fatalf("%s uses %s; only the server handler may use net/http", name, call)
			}
		}
		assertOnlyCommentsAndStrings(t, fset, file, source, "ipmitool")
	}
}

// assertOnlyCommentsAndStrings fails when needle appears in executable code.
func assertOnlyCommentsAndStrings(t *testing.T, fset *token.FileSet, file *ast.File, source []byte, needle string) {
	t.Helper()
	var spans [][2]int
	for _, group := range file.Comments {
		for _, comment := range group.List {
			start := fset.Position(comment.Slash).Offset
			spans = append(spans, [2]int{start, start + len(comment.Text)})
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		if lit, ok := node.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			start := fset.Position(lit.ValuePos).Offset
			spans = append(spans, [2]int{start, start + len(lit.Value)})
		}
		return true
	})

	for offset := 0; ; {
		index := strings.Index(string(source[offset:]), needle)
		if index < 0 {
			return
		}
		at := offset + index
		allowed := false
		for _, span := range spans {
			if at >= span[0] && at+len(needle) <= span[1] {
				allowed = true
				break
			}
		}
		if !allowed {
			t.Fatalf("%s: %q appears in executable code at byte %d", fset.Position(file.Pos()).Filename, needle, at)
		}
		offset = at + len(needle)
	}
}

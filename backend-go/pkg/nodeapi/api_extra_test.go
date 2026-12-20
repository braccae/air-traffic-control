package nodeapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestIsTailscaleCGNAT(t *testing.T) {
	cases := map[string]bool{
		"100.64.0.1":     true,
		"100.127.255.1":  true,
		"100.63.0.1":     false,
		"100.128.0.1":    false,
		"100.64.0":       false,
		"100.abc.0.1":    false,
		"10.0.0.1":       false,
		"192.168.100.64": false,
	}
	for ip, want := range cases {
		if got := isTailscaleCGNAT(ip); got != want {
			t.Errorf("isTailscaleCGNAT(%q) = %v, want %v", ip, got, want)
		}
	}
}

func TestHandleListWithoutStoreServesBaseline(t *testing.T) {
	api := &API{}
	rec := httptest.NewRecorder()
	api.HandleList(rec, httptest.NewRequest(http.MethodGet, "/api/nodes", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var nodes []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &nodes); err != nil {
		t.Fatalf("decode baseline: %v", err)
	}
	if len(nodes) != len(LiveTailnetNodes) {
		t.Errorf("baseline nodes = %d, want %d", len(nodes), len(LiveTailnetNodes))
	}

	rec = httptest.NewRecorder()
	api.HandleList(rec, httptest.NewRequest(http.MethodPost, "/api/nodes", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("non-GET status = %d, want 404", rec.Code)
	}
}

func TestHandleNodesSubtreeDispatch(t *testing.T) {
	server, _, _, _ := setupTestServer(t, nil)

	cases := []struct {
		method string
		path   string
		want   int
	}{
		{http.MethodPatch, "/api/nodes/", http.StatusNotFound},
		{http.MethodGet, "/api/nodes/probe-host", http.StatusNotFound},
		{http.MethodPost, "/api/nodes/node-missing/probe-host", http.StatusNotFound},
		{http.MethodPost, "/api/nodes/node-1/not-a-route", http.StatusNotFound},
		{http.MethodPost, "/api/nodes/node-1", http.StatusNotFound},
	}
	for _, tc := range cases {
		req, _ := http.NewRequest(tc.method, server.URL+tc.path, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("%s %s = %d, want %d", tc.method, tc.path, resp.StatusCode, tc.want)
		}
	}

	// An unbound probe without a runner fails loudly instead of pretending.
	resp, err := http.Post(server.URL+"/api/nodes/probe-host", "application/json", strings.NewReader(`{"host":"192.0.2.5"}`))
	if err != nil {
		t.Fatalf("probe-host: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("probe-host without runner = %d, want 502", resp.StatusCode)
	}
}

func TestHandleNodesSubtreeFallsBackToConfiguredHandler(t *testing.T) {
	store := openRefreshStore(t)
	fallback := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte("fallback"))
	})
	api, err := New(Options{Store: store, Fallback: fallback})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	rec := httptest.NewRecorder()
	api.handleNodesSubtree(rec, httptest.NewRequest(http.MethodGet, "/api/nodes/anything/unhandled", nil))
	if rec.Code != http.StatusTeapot || rec.Body.String() != "fallback" {
		t.Fatalf("fallback = %d %q", rec.Code, rec.Body.String())
	}
}

func TestHandleCreateFullPayload(t *testing.T) {
	server, store, _, _ := setupTestServer(t, nil)
	payload := `{
		"id": "node-full", "name": "Full Host", "shortName": "full", "group": "tag:worker",
		"datacenter": "dc-1", "nodeType": "windows", "badge": "WIN", "badgeColor": "text-red",
		"ip": "10.1.2.3", "port": "2222", "sshUser": "admin", "authMethod": "password",
		"tags": ["tag:worker"], "tailscaleIp": "100.64.9.9", "tailscaleHost": "full.example.ts.net",
		"osDescription": "Windows Server", "status": "maintenance", "uptime": "9d",
		"hasGlances": false, "hasCockpit": true, "hasPodman": false, "hasRestic": true,
		"cpu": "Ryzen", "vcpus": 12, "ramGiB": 32, "ipmi": "iDRAC",
		"connectionProtocol": "ssh", "vaultSecretId": "my-secret", "folder": "Folder A",
		"isDynamicTagMember": true, "followedTag": "tag:worker"
	}`
	resp, err := http.Post(server.URL+"/api/nodes", "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}

	rec, found, err := store.GetHostByID("node-full")
	if err != nil || !found {
		t.Fatalf("node-full missing: found=%v err=%v", found, err)
	}
	obj, err := ParseObject(rec.NodeJSON)
	if err != nil {
		t.Fatalf("ParseObject: %v", err)
	}
	strFields := map[string]string{
		"shortName": "full", "group": "tag:worker", "datacenter": "dc-1", "nodeType": "windows",
		"badge": "WIN", "badgeColor": "text-red", "ip": "10.1.2.3", "sshUser": "admin",
		"authMethod": "password", "tailscaleIp": "100.64.9.9", "tailscaleHost": "full.example.ts.net",
		"osDescription": "Windows Server", "status": "maintenance", "uptime": "9d",
		"connectionProtocol": "ssh", "vaultSecretId": "my-secret", "folder": "Folder A",
		"followedTag": "tag:worker",
	}
	for field, want := range strFields {
		if got, _ := obj.GetString(field); got != want {
			t.Errorf("%s = %q, want %q", field, got, want)
		}
	}
	if raw, ok := obj.Get("port"); !ok || parsePositiveInt(raw) != 2222 {
		t.Errorf("port = %s, want 2222", raw)
	}
	if raw, _ := obj.Get("tags"); string(raw) != `["tag:worker"]` {
		t.Errorf("tags = %s", raw)
	}
	if raw, _ := obj.Get("hasGlances"); string(raw) != "false" {
		t.Errorf("hasGlances = %s", raw)
	}
	if raw, _ := obj.Get("isDynamicTagMember"); string(raw) != "true" {
		t.Errorf("isDynamicTagMember = %s", raw)
	}
	specsRaw, _ := obj.Get("specs")
	specs, _ := ParseObject(specsRaw)
	if cpu, _ := specs.GetString("cpu"); cpu != "Ryzen" {
		t.Errorf("specs.cpu = %q", cpu)
	}
	if raw, _ := specs.Get("vcpus"); parsePositiveInt(raw) != 12 {
		t.Errorf("specs.vcpus = %s", raw)
	}
	if raw, _ := specs.Get("ramGiB"); parsePositiveInt(raw) != 32 {
		t.Errorf("specs.ramGiB = %s", raw)
	}
	if ipmi, _ := specs.GetString("ipmi"); ipmi != "iDRAC" {
		t.Errorf("specs.ipmi = %q", ipmi)
	}
}

func TestHandleCreateDerivesTailscaleIPFromCGNATAddress(t *testing.T) {
	server, _, _, _ := setupTestServer(t, nil)
	resp, err := http.Post(server.URL+"/api/nodes", "application/json", strings.NewReader(`{"id":"node-cgnat","name":"CGNAT Host","ip":"100.70.5.6"}`))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	var out struct {
		Node struct {
			TailscaleIP string `json:"tailscaleIp"`
		} `json:"node"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Node.TailscaleIP != "100.70.5.6" {
		t.Errorf("tailscaleIp = %q, want the CGNAT address", out.Node.TailscaleIP)
	}
}

func TestHandleCreateReportsStoreFailures(t *testing.T) {
	store := openRefreshStore(t)
	api := &API{
		store: &failingHostStore{Store: store, upsertHostErr: errors.New("disk full")},
		now:   time.Now,
	}
	rec := httptest.NewRecorder()
	api.HandleCreate(rec, httptest.NewRequest(http.MethodPost, "/api/nodes", strings.NewReader(`{"id":"node-fail","name":"Failing Host"}`)))
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "disk full") {
		t.Fatalf("create with failing store = %d %s", rec.Code, rec.Body.String())
	}
}

func TestHandleUpdateExtraBranches(t *testing.T) {
	var runErr error
	runner := &stubRunner{runFn: func(ctx context.Context, node *Object, command string, timeout time.Duration) (string, error) {
		if runErr != nil {
			return "", runErr
		}
		return "host-a\nup 5 days, 2 hours\n", nil
	}}
	server, store, _, _ := setupTestServer(t, runner)

	seed := NewObject()
	seed.SetString("id", "node-up-01")
	seed.SetString("name", "Initial Host")
	seed.SetString("shortName", "Initial")
	_ = seed.SetJSON("specs", map[string]any{"cpu": "Old CPU"})
	seedRec, err := nodeRecordFromObject(seed)
	if err != nil {
		t.Fatalf("nodeRecordFromObject: %v", err)
	}
	if err := store.UpsertHost(seedRec); err != nil {
		t.Fatalf("UpsertHost: %v", err)
	}

	// A blank name keeps the previous one; shortName and specs are overridden;
	// a successful testSsh records uptime.
	putJSON(t, server.URL+"/api/nodes/node-up-01", `{"name":"   ","shortName":"shorty","specs":{"ramGiB":64},"testSsh":true}`)
	rec, _, _ := store.GetHostByID("node-up-01")
	obj, _ := ParseObject(rec.NodeJSON)
	if name, _ := obj.GetString("name"); name != "Initial Host" {
		t.Errorf("name = %q, want the previous name", name)
	}
	if short, _ := obj.GetString("shortName"); short != "shorty" {
		t.Errorf("shortName = %q", short)
	}
	if uptime, _ := obj.GetString("uptime"); uptime != "5 days, 2 hours" {
		t.Errorf("uptime = %q, want the parsed uptime", uptime)
	}
	specsRaw, _ := obj.Get("specs")
	specs, _ := ParseObject(specsRaw)
	if cpu, _ := specs.GetString("cpu"); cpu != "Old CPU" {
		t.Errorf("specs merge lost the existing cpu: %q", cpu)
	}
	if raw, _ := specs.Get("ramGiB"); parsePositiveInt(raw) != 64 {
		t.Errorf("specs.ramGiB = %s", raw)
	}

	// A failing testSsh marks the node disconnected.
	runErr = errors.New("connection refused")
	putJSON(t, server.URL+"/api/nodes/node-up-01", `{"testSsh":true}`)
	rec, _, _ = store.GetHostByID("node-up-01")
	obj, _ = ParseObject(rec.NodeJSON)
	if raw, _ := obj.Get("sshConnected"); string(raw) != "false" {
		t.Errorf("sshConnected = %s, want false", raw)
	}

	// Malformed body and unknown node are rejected.
	resp := putRaw(server.URL+"/api/nodes/node-up-01", "{")
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("malformed update = %d, want 400", resp.StatusCode)
	}
	resp = putRaw(server.URL+"/api/nodes/node-missing", `{}`)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("missing update = %d, want 404", resp.StatusCode)
	}

}

func TestHandleUpdateWithoutRunner(t *testing.T) {
	server, store, _, _ := setupTestServer(t, nil)
	seed := NewObject()
	seed.SetString("id", "node-no-runner")
	seedRec, _ := nodeRecordFromObject(seed)
	if err := store.UpsertHost(seedRec); err != nil {
		t.Fatalf("UpsertHost: %v", err)
	}
	putJSON(t, server.URL+"/api/nodes/node-no-runner", `{"testSsh":true}`)
	rec, _, _ := store.GetHostByID("node-no-runner")
	obj, _ := ParseObject(rec.NodeJSON)
	if raw, _ := obj.Get("sshConnected"); string(raw) != "false" {
		t.Errorf("sshConnected = %s, want false", raw)
	}
}

func TestHandleUpdateStoreErrors(t *testing.T) {
	store := openRefreshStore(t)
	seed := NewObject()
	seed.SetString("id", "node-err")
	seedRec, _ := nodeRecordFromObject(seed)
	if err := store.UpsertHost(seedRec); err != nil {
		t.Fatalf("UpsertHost: %v", err)
	}

	api := &API{store: &failingHostStore{Store: store, getHostErr: errors.New("db down")}}
	rec := httptest.NewRecorder()
	api.handleUpdate(rec, httptest.NewRequest(http.MethodPut, "/api/nodes/node-err", strings.NewReader(`{}`)), "node-err")
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "db down") {
		t.Errorf("get error = %d %s", rec.Code, rec.Body.String())
	}

	api = &API{store: &failingHostStore{Store: store, upsertHostErr: errors.New("disk full")}}
	rec = httptest.NewRecorder()
	api.handleUpdate(rec, httptest.NewRequest(http.MethodPut, "/api/nodes/node-err", strings.NewReader(`{}`)), "node-err")
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "disk full") {
		t.Errorf("upsert error = %d %s", rec.Code, rec.Body.String())
	}
}

func TestHandleDeleteErrorBranches(t *testing.T) {
	store := openRefreshStore(t)
	seed := NewObject()
	seed.SetString("id", "node-del-err")
	seedRec, _ := nodeRecordFromObject(seed)
	if err := store.UpsertHost(seedRec); err != nil {
		t.Fatalf("UpsertHost: %v", err)
	}

	notDeleted := false
	cases := []struct {
		name  string
		store Store
		want  int
	}{
		{"lookup error", &failingHostStore{Store: store, getHostErr: errors.New("db down")}, http.StatusInternalServerError},
		{"delete error", &failingHostStore{Store: store, deleteErr: errors.New("locked")}, http.StatusInternalServerError},
		{"delete miss", &failingHostStore{Store: store, deleteResult: &notDeleted}, http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := &API{store: tc.store}
			rec := httptest.NewRecorder()
			api.handleDelete(rec, httptest.NewRequest(http.MethodDelete, "/api/nodes/node-del-err", nil), "node-del-err")
			if rec.Code != tc.want {
				t.Errorf("status = %d, want %d (%s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

func putJSON(t *testing.T, url, body string) {
	t.Helper()
	resp := putRaw(url, body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT %s = %d", url, resp.StatusCode)
	}
}

func putRaw(url, body string) *http.Response {
	req, _ := http.NewRequest(http.MethodPut, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return &http.Response{StatusCode: 0}
	}
	return resp
}

var _ Store = (*failingHostStore)(nil)

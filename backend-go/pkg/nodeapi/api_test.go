package nodeapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/tailscale"
)

type stubRunner struct {
	runFn func(ctx context.Context, node *Object, command string, timeout time.Duration) (string, error)
}

func (s *stubRunner) RunNodeCommand(ctx context.Context, node *Object, command string, timeout time.Duration) (string, error) {
	if s.runFn != nil {
		return s.runFn(ctx, node, command, timeout)
	}
	return "", errors.New("stubRunner: not implemented")
}

func setupTestServer(t *testing.T, runner CommandRunner) (*httptest.Server, *hostcache.Store, *API, *[]map[string]any) {
	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	store, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	events := &[]map[string]any{}
	broadcast := func(ev map[string]any) {
		*events = append(*events, ev)
	}

	api, err := New(Options{
		Store:     store,
		Runner:    runner,
		Broadcast: broadcast,
		Now: func() time.Time {
			return time.UnixMilli(1700000000000)
		},
	})
	if err != nil {
		t.Fatalf("New API: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/nodes", api.HandleNodes)
	api.Register(mux)

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	return server, store, api, events
}

func TestAPICreate(t *testing.T) {
	server, store, _, events := setupTestServer(t, nil)

	payload := `{
		"id": "node-custom-01",
		"name": "Custom Server Host",
		"port": "not-numeric",
		"hasGlances": false,
		"specs": {
			"customCpu": "Custom Silicon 1",
			"vcpus": 12
		},
		"folder": "Core Infrastructure",
		"unknownField": "should-not-persist"
	}`

	resp, err := http.Post(server.URL+"/api/nodes", "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatalf("POST /api/nodes failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected status 200, got %d", resp.StatusCode)
	}

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}

	respObj, err := ParseObject(bodyBytes)
	if err != nil {
		t.Fatalf("parse response json: %v", err)
	}

	successRaw, ok := respObj.Get("success")
	if !ok || string(successRaw) != "true" {
		t.Errorf("expected success: true, got %s", string(successRaw))
	}

	nodeRaw, ok := respObj.Get("node")
	if !ok {
		t.Fatalf("expected node object in response")
	}

	nodeObj, err := ParseObject(nodeRaw)
	if err != nil {
		t.Fatalf("parse node json: %v", err)
	}

	// 1. Verify coerced values and that nothing unprobed is invented
	if s, _ := nodeObj.GetString("id"); s != "node-custom-01" {
		t.Errorf("expected id node-custom-01, got %q", s)
	}
	if s, _ := nodeObj.GetString("name"); s != "Custom Server Host" {
		t.Errorf("expected name Custom Server Host, got %q", s)
	}
	if s, _ := nodeObj.GetString("shortName"); s != "Custom" {
		t.Errorf("expected shortName Custom, got %q", s)
	}
	for _, field := range []string{"group", "datacenter", "ip", "sshUser", "authMethod", "osDescription", "rttMs", "uptime"} {
		if s, _ := nodeObj.GetString(field); s != "" {
			t.Errorf("expected %s to stay empty, got %q", field, s)
		}
	}
	if s, _ := nodeObj.GetString("nodeType"); s != "linux" {
		t.Errorf("expected nodeType linux, got %q", s)
	}
	if s, _ := nodeObj.GetString("status"); s != "unmonitored" {
		t.Errorf("expected status unmonitored, got %q", s)
	}
	if string(nodeObj.vals["sshConnected"]) != "false" {
		t.Errorf("expected sshConnected false before any connection, got %s", string(nodeObj.vals["sshConnected"]))
	}
	if n := parsePositiveInt(nodeObj.vals["port"]); n != 22 {
		t.Errorf("expected port coerced to 22, got %d", n)
	}

	// 2. Explicit false on hasGlances preserved; the other capabilities stay
	// false because nothing probed them.
	if string(nodeObj.vals["hasGlances"]) != "false" {
		t.Errorf("expected explicit false on hasGlances, got %s", string(nodeObj.vals["hasGlances"]))
	}
	if string(nodeObj.vals["hasCockpit"]) != "false" || string(nodeObj.vals["hasPodman"]) != "false" || string(nodeObj.vals["hasRestic"]) != "false" {
		t.Errorf("expected false defaults on cockpit/podman/restic")
	}

	// 3. Body specs honoured verbatim
	specsRaw, _ := nodeObj.Get("specs")
	specsObj, err := ParseObject(specsRaw)
	if err != nil {
		t.Fatalf("parse specs: %v", err)
	}
	if s, _ := specsObj.GetString("customCpu"); s != "Custom Silicon 1" {
		t.Errorf("expected customCpu 'Custom Silicon 1', got %q", s)
	}
	if n := parsePositiveInt(specsObj.vals["vcpus"]); n != 12 {
		t.Errorf("expected vcpus 12, got %d", n)
	}

	// 4. Unknown body key NOT persisted
	if nodeObj.Has("unknownField") {
		t.Errorf("unknownField should not be persisted on node")
	}

	// 5. Response key order matches Express order
	expectedOrder := []string{
		"id", "name", "shortName", "group", "datacenter", "nodeType", "badge", "badgeColor", "ip", "port",
		"sshUser", "authMethod", "tags", "sshConnected", "rttMs", "tailscaleIp", "tailscaleHost",
		"osDescription", "status", "uptime", "hasGlances", "hasCockpit", "hasPodman", "hasRestic",
		"specs", "folder",
	}
	if !reflect.DeepEqual(nodeObj.Keys(), expectedOrder) {
		t.Errorf("expected key order %v, got %v", expectedOrder, nodeObj.Keys())
	}

	// 6. Verify row in SQLite store
	rec, found, err := store.GetHostByID("node-custom-01")
	if err != nil || !found {
		t.Fatalf("expected host persisted in store, found: %v, err: %v", found, err)
	}
	if rec.Name != "Custom Server Host" || rec.Port != 22 {
		t.Errorf("store record mismatch: %+v", rec)
	}

	// 7. Verify WebSocket broadcast
	if len(*events) != 1 {
		t.Fatalf("expected 1 websocket event, got %d", len(*events))
	}
	if (*events)[0]["type"] != "node_added" {
		t.Errorf("expected event type node_added, got %v", (*events)[0]["type"])
	}
}

func TestAPIPutUpdate(t *testing.T) {
	var runnerCmd string
	runner := &stubRunner{
		runFn: func(ctx context.Context, node *Object, command string, timeout time.Duration) (string, error) {
			runnerCmd = command
			if strings.Contains(command, "uptime") {
				return "dev-node\nup 4 days, 2 hours\n", nil
			}
			return "", nil
		},
	}

	server, store, _, events := setupTestServer(t, runner)

	// Seed an existing host
	initialNode := `{
		"id": "node-target-01",
		"name": "Target Initial",
		"shortName": "Target",
		"group": "tag:worker",
		"ip": "192.168.1.50",
		"port": 22,
		"specs": {
			"cpu": "Intel Xeon",
			"vcpus": 4,
			"ramGiB": 16
		},
		"status": "offline",
		"sshConnected": false
	}`
	parsedInitial, _ := ParseObject([]byte(initialNode))
	rec, _ := nodeRecordFromObject(parsedInitial)
	if err := store.UpsertHost(rec); err != nil {
		t.Fatalf("seed host failed: %v", err)
	}

	t.Run("404 on unknown node ID", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodPut, server.URL+"/api/nodes/non-existent-id", strings.NewReader(`{"name":"New"}`))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("PUT failed: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("expected 404, got %d", resp.StatusCode)
		}

		body, _ := io.ReadAll(resp.Body)
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		if m["error"] != "Node not found" {
			t.Errorf("expected error 'Node not found', got %v", m["error"])
		}
		if _, hasSuccess := m["success"]; hasSuccess {
			t.Errorf("PUT 404 response must not have success key")
		}
	})

	t.Run("partial update with empty name keeps name and shallow-merges specs and runs testSsh", func(t *testing.T) {
		updatePayload := `{
			"name": "",
			"specs": {
				"vcpus": 32,
				"customTag": "accelerated"
			},
			"testSsh": true,
			"extraField": "carriedOver"
		}`

		req, _ := http.NewRequest(http.MethodPut, server.URL+"/api/nodes/node-target-01", strings.NewReader(updatePayload))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("PUT failed: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200, got %d", resp.StatusCode)
		}

		bodyBytes, _ := io.ReadAll(resp.Body)
		respObj, _ := ParseObject(bodyBytes)
		nodeRaw, _ := respObj.Get("node")
		nodeObj, _ := ParseObject(nodeRaw)

		// Name kept untouched because update.name was empty
		if s, _ := nodeObj.GetString("name"); s != "Target Initial" {
			t.Errorf("expected name 'Target Initial', got %q", s)
		}
		if s, _ := nodeObj.GetString("shortName"); s != "Target" {
			t.Errorf("expected shortName 'Target', got %q", s)
		}

		// Specs shallow merged: cpu and ramGiB kept from initial, vcpus updated, customTag added
		specsRaw, _ := nodeObj.Get("specs")
		specsObj, _ := ParseObject(specsRaw)
		if s, _ := specsObj.GetString("cpu"); s != "Intel Xeon" {
			t.Errorf("expected cpu 'Intel Xeon', got %q", s)
		}
		if n := parsePositiveInt(specsObj.vals["vcpus"]); n != 32 {
			t.Errorf("expected vcpus 32, got %d", n)
		}
		if n := parsePositiveInt(specsObj.vals["ramGiB"]); n != 16 {
			t.Errorf("expected ramGiB 16, got %d", n)
		}
		if s, _ := specsObj.GetString("customTag"); s != "accelerated" {
			t.Errorf("expected customTag 'accelerated', got %q", s)
		}

		// testSsh ran and updated sshConnected, status, and uptime from second line
		if string(nodeObj.vals["sshConnected"]) != "true" {
			t.Errorf("expected sshConnected true")
		}
		if s, _ := nodeObj.GetString("status"); s != "online" {
			t.Errorf("expected status online, got %q", s)
		}
		if s, _ := nodeObj.GetString("uptime"); s != "4 days, 2 hours" {
			t.Errorf("expected uptime '4 days, 2 hours', got %q", s)
		}

		// Unknown/extra fields spread into object
		if s, _ := nodeObj.GetString("extraField"); s != "carriedOver" {
			t.Errorf("expected extraField 'carriedOver', got %q", s)
		}

		// Broadcast emitted
		if len(*events) == 0 || (*events)[len(*events)-1]["type"] != "node_updated" {
			t.Errorf("expected node_updated event broadcast")
		}
	})

	t.Run("testSsh failure sets sshConnected false only", func(t *testing.T) {
		runner.runFn = func(ctx context.Context, node *Object, command string, timeout time.Duration) (string, error) {
			return "", errors.New("ssh connection refused")
		}

		req, _ := http.NewRequest(http.MethodPut, server.URL+"/api/nodes/node-target-01", strings.NewReader(`{"testSsh":true}`))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("PUT failed: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 on testSsh failure, got %d", resp.StatusCode)
		}

		bodyBytes, _ := io.ReadAll(resp.Body)
		respObj, _ := ParseObject(bodyBytes)
		nodeRaw, _ := respObj.Get("node")
		nodeObj, _ := ParseObject(nodeRaw)

		if string(nodeObj.vals["sshConnected"]) != "false" {
			t.Errorf("expected sshConnected false on failed probe")
		}
		if s, _ := nodeObj.GetString("status"); s != "online" {
			t.Errorf("status must remain untouched on probe failure, got %q", s)
		}
	})
	_ = runnerCmd
}

func TestAPIDelete(t *testing.T) {
	server, store, _, events := setupTestServer(t, nil)

	initialNode := `{
		"id": "node-del-01",
		"name": "To Be Deleted",
		"shortName": "DeleteMe",
		"ip": "192.168.1.99"
	}`
	parsed, _ := ParseObject([]byte(initialNode))
	rec, _ := nodeRecordFromObject(parsed)
	if err := store.UpsertHost(rec); err != nil {
		t.Fatalf("seed host failed: %v", err)
	}

	// Insert rows in dependent cache tables
	if err := store.UpsertHostTelemetry("node-del-01", json.RawMessage(`{"load": 0.5}`)); err != nil {
		t.Fatalf("upsert telemetry failed: %v", err)
	}
	if err := store.UpsertHostContainers("node-del-01", hostcache.ContainersUpdate{ProbedUsersJSON: json.RawMessage(`[{"id":"c1"}]`)}); err != nil {
		t.Fatalf("upsert containers failed: %v", err)
	}
	if err := store.UpsertHostSection("node-del-01", "disk", json.RawMessage(`{"free": 100}`)); err != nil {
		t.Fatalf("upsert section failed: %v", err)
	}

	// Verify rows exist before delete
	if _, found, _ := store.GetHostTelemetry("node-del-01"); !found {
		t.Fatalf("expected telemetry row present")
	}
	if _, found, _ := store.GetHostContainers("node-del-01"); !found {
		t.Fatalf("expected containers row present")
	}
	if _, found, _ := store.GetHostSection("node-del-01", "disk"); !found {
		t.Fatalf("expected section row present")
	}

	// 1. DELETE returns 200 and removed node object
	req, _ := http.NewRequest(http.MethodDelete, server.URL+"/api/nodes/node-del-01", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("DELETE failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	bodyBytes, _ := io.ReadAll(resp.Body)
	respObj, _ := ParseObject(bodyBytes)
	if string(respObj.vals["success"]) != "true" {
		t.Errorf("expected success: true")
	}
	removedRaw, ok := respObj.Get("removed")
	if !ok {
		t.Fatalf("missing removed object in response")
	}
	removedObj, _ := ParseObject(removedRaw)
	if s, _ := removedObj.GetString("id"); s != "node-del-01" {
		t.Errorf("expected removed.id node-del-01, got %q", s)
	}

	// 2. Assert hosts row and all 3 cache tables are cascaded
	if _, found, _ := store.GetHostByID("node-del-01"); found {
		t.Errorf("expected host row deleted")
	}
	if _, found, _ := store.GetHostTelemetry("node-del-01"); found {
		t.Errorf("expected telemetry row deleted in cascade")
	}
	if _, found, _ := store.GetHostContainers("node-del-01"); found {
		t.Errorf("expected containers row deleted in cascade")
	}
	if _, found, _ := store.GetHostSection("node-del-01", "disk"); found {
		t.Errorf("expected section row deleted in cascade")
	}

	// 3. Broadcast emitted
	if len(*events) == 0 || (*events)[len(*events)-1]["type"] != "node_deleted" {
		t.Errorf("expected node_deleted event broadcast")
	}

	// 4. Second DELETE returns 404
	req2, _ := http.NewRequest(http.MethodDelete, server.URL+"/api/nodes/node-del-01", nil)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("second DELETE failed: %v", err)
	}
	defer resp2.Body.Close()

	if resp2.StatusCode != http.StatusNotFound {
		t.Errorf("expected 404 for second delete, got %d", resp2.StatusCode)
	}
	b2, _ := io.ReadAll(resp2.Body)
	var m2 map[string]any
	_ = json.Unmarshal(b2, &m2)
	if m2["error"] != "Node not found" {
		t.Errorf("expected 'Node not found', got %v", m2["error"])
	}
	if _, hasSuccess := m2["success"]; hasSuccess {
		t.Errorf("DELETE 404 response must not have success key")
	}
}

func TestAPIProbeHostUnbound(t *testing.T) {
	cannedOutput := `
===ARCH===
x86_64
===OS_RELEASE===
PRETTY_NAME="AlmaLinux 10.2"
===CPUINFO===
processor	: 0
model name	: AMD Ryzen 9 7950X
===MEMINFO===
MemTotal:       32724484 kB
===DMI===
ASUSTeK
---
PRIME X670
---
---
AMI
---
0805
---
2023-01-01
===EFI===
efi
===IOMMU===
iommu_group
`

	var capturedTimeout time.Duration
	runner := &stubRunner{
		runFn: func(ctx context.Context, node *Object, command string, timeout time.Duration) (string, error) {
			capturedTimeout = timeout
			return cannedOutput, nil
		},
	}

	server, store, _, _ := setupTestServer(t, runner)

	t.Run("400 when host is empty", func(t *testing.T) {
		resp, err := http.Post(server.URL+"/api/nodes/probe-host", "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatalf("POST failed: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("expected 400, got %d", resp.StatusCode)
		}
		b, _ := io.ReadAll(resp.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		if m["error"] != "host is required" || m["success"] != false {
			t.Errorf("unexpected 400 response: %s", string(b))
		}
	})

	t.Run("200 on successful probe with parsed hardware and rawOutput, no DB row written", func(t *testing.T) {
		resp, err := http.Post(server.URL+"/api/nodes/probe-host", "application/json", strings.NewReader(`{"host":"192.168.1.120"}`))
		if err != nil {
			t.Fatalf("POST failed: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200, got %d", resp.StatusCode)
		}
		if capturedTimeout != 8*time.Second {
			t.Errorf("expected 8s timeout, got %v", capturedTimeout)
		}

		bodyBytes, _ := io.ReadAll(resp.Body)
		var respData probeHostResponse
		if err := json.Unmarshal(bodyBytes, &respData); err != nil {
			t.Fatalf("decode probeHostResponse: %v", err)
		}

		if !respData.Success {
			t.Errorf("expected success: true")
		}
		if respData.Hardware.CPU != "AMD Ryzen 9 7950X" {
			t.Errorf("expected cpu 'AMD Ryzen 9 7950X', got %q", respData.Hardware.CPU)
		}
		if respData.Hardware.RamGiB != 31 {
			t.Errorf("expected ramGiB 31, got %d", respData.Hardware.RamGiB)
		}
		if respData.RawOutput != cannedOutput {
			t.Errorf("rawOutput mismatch")
		}

		// Assert no row written to store
		hosts, _ := store.GetAllHosts()
		if len(hosts) != 0 {
			t.Errorf("unbound probe must not write to SQLite store, found %d hosts", len(hosts))
		}
	})

	t.Run("502 on runner error", func(t *testing.T) {
		runner.runFn = func(ctx context.Context, node *Object, command string, timeout time.Duration) (string, error) {
			return "", errors.New("SSH connection to 192.168.1.120:22 refused")
		}

		resp, err := http.Post(server.URL+"/api/nodes/probe-host", "application/json", strings.NewReader(`{"host":"192.168.1.120"}`))
		if err != nil {
			t.Fatalf("POST failed: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusBadGateway {
			t.Errorf("expected 502, got %d", resp.StatusCode)
		}

		b, _ := io.ReadAll(resp.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		if m["success"] != false || !strings.Contains(m["error"].(string), "refused") {
			t.Errorf("unexpected error payload: %s", string(b))
		}
	})
}

func TestAPIProbeHostBound(t *testing.T) {
	cannedOutput := `
===ARCH===
x86_64
===OS_RELEASE===
PRETTY_NAME="Proxmox VE 8.2"
===CPUINFO===
processor	: 0
model name	: AMD EPYC 7002
processor	: 1
model name	: AMD EPYC 7002
===MEMINFO===
MemTotal:       65792000 kB
===DMI===
Supermicro
---
H11SSL-i
---
---
Supermicro
---
2.5b
---
2023-11-01
===EFI===
efi
===IOMMU===
iommu_group
`

	runner := &stubRunner{
		runFn: func(ctx context.Context, node *Object, command string, timeout time.Duration) (string, error) {
			return cannedOutput, nil
		},
	}

	server, store, _, events := setupTestServer(t, runner)

	t.Run("404 on unknown node ID", func(t *testing.T) {
		resp, err := http.Post(server.URL+"/api/nodes/non-existent-id/probe-host", "application/json", nil)
		if err != nil {
			t.Fatalf("POST failed: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("expected 404, got %d", resp.StatusCode)
		}

		b, _ := io.ReadAll(resp.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		if m["success"] != false || m["error"] != "Node non-existent-id not found" {
			t.Errorf("unexpected 404 error payload: %s", string(b))
		}
	})

	t.Run("200 on bound probe updates node and store and broadcasts node_updated", func(t *testing.T) {
		// Seed host
		initialNode := `{
			"id": "node-pve-02",
			"name": "Proxmox Two",
			"osDescription": "Debian 12",
			"specs": {
				"cpu": "Generic",
				"vcpus": 1,
				"ramGiB": 2,
				"ipmi": "192.168.1.200",
				"ecc": "Registered ECC"
			}
		}`
		parsed, _ := ParseObject([]byte(initialNode))
		rec, _ := nodeRecordFromObject(parsed)
		if err := store.UpsertHost(rec); err != nil {
			t.Fatalf("seed host failed: %v", err)
		}

		resp, err := http.Post(server.URL+"/api/nodes/node-pve-02/probe-host", "application/json", nil)
		if err != nil {
			t.Fatalf("POST failed: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200, got %d", resp.StatusCode)
		}

		bodyBytes, _ := io.ReadAll(resp.Body)
		respObj, err := ParseObject(bodyBytes)
		if err != nil {
			t.Fatalf("parse response json: %v", err)
		}

		if string(respObj.vals["success"]) != "true" {
			t.Errorf("expected success: true")
		}

		nodeRaw, ok := respObj.Get("node")
		if !ok {
			t.Fatalf("missing node in response")
		}
		nodeObj, _ := ParseObject(nodeRaw)

		// Assert updated specs
		if s, _ := nodeObj.GetString("osDescription"); s != "Proxmox VE 8.2" {
			t.Errorf("expected osDescription 'Proxmox VE 8.2', got %q", s)
		}
		specsRaw, _ := nodeObj.Get("specs")
		specsObj, _ := ParseObject(specsRaw)
		if s, _ := specsObj.GetString("cpu"); s != "AMD EPYC 7002" {
			t.Errorf("expected cpu 'AMD EPYC 7002', got %q", s)
		}
		if n := parsePositiveInt(specsObj.vals["vcpus"]); n != 2 {
			t.Errorf("expected vcpus 2, got %d", n)
		}
		if n := parsePositiveInt(specsObj.vals["ramGiB"]); n != 63 {
			t.Errorf("expected ramGiB 63, got %d", n)
		}
		if s, _ := specsObj.GetString("motherboard"); s != "Supermicro H11SSL-i" {
			t.Errorf("expected motherboard 'Supermicro H11SSL-i', got %q", s)
		}
		if s, _ := specsObj.GetString("ipmi"); s != "192.168.1.200" {
			t.Errorf("ipmi should be preserved: %q", s)
		}
		if s, _ := specsObj.GetString("ecc"); s != "Registered ECC" {
			t.Errorf("ecc should be preserved: %q", s)
		}

		// Verify stored in DB
		storedRec, found, _ := store.GetHostByID("node-pve-02")
		if !found {
			t.Fatalf("host not found in store")
		}
		storedNode, _ := ParseObject(storedRec.NodeJSON)
		storedSpecsRaw, _ := storedNode.Get("specs")
		storedSpecs, _ := ParseObject(storedSpecsRaw)
		if s, _ := storedSpecs.GetString("cpu"); s != "AMD EPYC 7002" {
			t.Errorf("expected stored cpu 'AMD EPYC 7002', got %q", s)
		}

		// Verify broadcast
		if len(*events) == 0 || (*events)[len(*events)-1]["type"] != "node_updated" {
			t.Errorf("expected node_updated event broadcast")
		}
	})

	t.Run("502 on runner error", func(t *testing.T) {
		runner.runFn = func(ctx context.Context, node *Object, command string, timeout time.Duration) (string, error) {
			return "", errors.New("timeout connecting to node")
		}

		resp, err := http.Post(server.URL+"/api/nodes/node-pve-02/probe-host", "application/json", nil)
		if err != nil {
			t.Fatalf("POST failed: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusBadGateway {
			t.Errorf("expected 502, got %d", resp.StatusCode)
		}
		b, _ := io.ReadAll(resp.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		if m["success"] != false || !strings.Contains(m["error"].(string), "timeout") {
			t.Errorf("unexpected 502 payload: %s", string(b))
		}
	})
}

// TestAPICreatePreservesWhitespace locks in Express' `req.body.x || default`
// semantics: a truthy (even whitespace-padded) string is stored verbatim, and
// only an empty string falls back. Trimming here would silently rewrite a node
// name the operator typed.
func TestAPICreatePreservesWhitespace(t *testing.T) {
	server, store, _, _ := setupTestServer(t, nil)

	payload := `{"id":"node-padded","name":"  Padded Host  ","group":"  tag:worker  ","sshUser":"  core  "}`
	resp, err := http.Post(server.URL+"/api/nodes", "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatalf("POST /api/nodes failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	rec, found, err := store.GetHostByID("node-padded")
	if err != nil || !found {
		t.Fatalf("expected persisted host, found=%v err=%v", found, err)
	}
	obj, err := ParseObject(rec.NodeJSON)
	if err != nil {
		t.Fatalf("parse node json: %v", err)
	}
	if s, _ := obj.GetString("name"); s != "  Padded Host  " {
		t.Errorf("name must be stored verbatim like Express, got %q", s)
	}
	// shortName still splits on the first space, matching
	// namedNode.split(' ')[0] on the untrimmed name.
	if s, _ := obj.GetString("shortName"); s != "" {
		t.Errorf("expected empty leading token from the untrimmed name, got %q", s)
	}
	if s, _ := obj.GetString("group"); s != "  tag:worker  " {
		t.Errorf("group must be stored verbatim, got %q", s)
	}
}

// TestAPICreateRejectsEmptyPayload: a node needs a name, and an empty body is
// not silently turned into a placeholder full of invented hardware facts.
func TestAPICreateRejectsEmptyPayload(t *testing.T) {
	server, store, _, _ := setupTestServer(t, nil)

	for _, payload := range []string{`{}`, `{"name":""}`, `{"name":"   "}`, `{"name":"","ip":""}`} {
		resp, err := http.Post(server.URL+"/api/nodes", "application/json", strings.NewReader(payload))
		if err != nil {
			t.Fatalf("POST /api/nodes failed: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("POST %s = %d (%s), want 400", payload, resp.StatusCode, body)
		}
	}

	hosts, err := store.GetAllHosts()
	if err != nil {
		t.Fatalf("GetAllHosts: %v", err)
	}
	if len(hosts) != 0 {
		t.Errorf("expected no persisted hosts, got %d", len(hosts))
	}
}

// TestAPICreateKeepsUnknownFieldsEmpty locks the zero-mock contract: an
// unprobed node carries no hardware, capability or reachability claims.
func TestAPICreateKeepsUnknownFieldsEmpty(t *testing.T) {
	server, _, _, _ := setupTestServer(t, nil)

	resp, err := http.Post(server.URL+"/api/nodes", "application/json", strings.NewReader(`{"name":"Bare Host"}`))
	if err != nil {
		t.Fatalf("POST /api/nodes failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}

	var out struct {
		Node map[string]any `json:"node"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	node := out.Node
	for _, field := range []string{"ip", "sshUser", "authMethod", "osDescription", "rttMs", "uptime", "group", "datacenter"} {
		if node[field] != "" {
			t.Errorf("%s = %v, want empty", field, node[field])
		}
	}
	if node["sshConnected"] != false {
		t.Errorf("sshConnected = %v, want false", node["sshConnected"])
	}
	if node["status"] != "unmonitored" {
		t.Errorf("status = %v, want unmonitored", node["status"])
	}
	for _, flag := range []string{"hasGlances", "hasCockpit", "hasPodman", "hasRestic"} {
		if node[flag] != false {
			t.Errorf("%s = %v, want false", flag, node[flag])
		}
	}
	specs, ok := node["specs"].(map[string]any)
	if !ok {
		t.Fatalf("specs = %#v", node["specs"])
	}
	for _, field := range []string{"cpu", "motherboard", "bios", "ipmi", "ecc", "secureBoot", "iommu"} {
		if specs[field] != "" {
			t.Errorf("specs.%s = %v, want empty", field, specs[field])
		}
	}
	if specs["vcpus"] != float64(0) || specs["ramGiB"] != float64(0) {
		t.Errorf("specs = %#v, want zero vcpus/ramGiB", specs)
	}
}

// TestAPICreateMalformedJSON: express.json() rejects a malformed body with 400
// before the route runs, so the Go handler must not fall back to defaults.
func TestAPICreateMalformedJSON(t *testing.T) {
	server, store, _, _ := setupTestServer(t, nil)

	resp, err := http.Post(server.URL+"/api/nodes", "application/json", strings.NewReader(`{"name":`))
	if err != nil {
		t.Fatalf("POST /api/nodes failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", resp.StatusCode)
	}
	hosts, err := store.GetAllHosts()
	if err != nil {
		t.Fatalf("GetAllHosts: %v", err)
	}
	if len(hosts) != 0 {
		t.Errorf("malformed body must not create a node, got %d hosts", len(hosts))
	}
}

// TestAPIBodySizeLimits verifies that every handler reading a JSON body caps
// it with http.MaxBytesReader: oversized payloads get 413 and are never
// processed.
func TestAPIBodySizeLimits(t *testing.T) {
	oversized := func(field string) string {
		return `{"` + field + `":"` + strings.Repeat("x", maxJSONBodyBytes+1) + `"}`
	}

	t.Run("create", func(t *testing.T) {
		_, store, api, _ := setupTestServer(t, nil)

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/nodes", strings.NewReader(oversized("name")))
		api.HandleCreate(rec, req)

		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413: %s", rec.Code, rec.Body.String())
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode 413 body: %v", err)
		}
		if payload["success"] != false {
			t.Errorf("success = %v, want false", payload["success"])
		}
		hosts, err := store.GetAllHosts()
		if err != nil {
			t.Fatalf("GetAllHosts: %v", err)
		}
		if len(hosts) != 0 {
			t.Errorf("oversized body must not create a node, got %d hosts", len(hosts))
		}
	})

	t.Run("update", func(t *testing.T) {
		_, store, api, _ := setupTestServer(t, nil)

		parsed, err := ParseObject([]byte(`{"id":"node-target-01","name":"Target Initial"}`))
		if err != nil {
			t.Fatalf("ParseObject: %v", err)
		}
		rec, err := nodeRecordFromObject(parsed)
		if err != nil {
			t.Fatalf("nodeRecordFromObject: %v", err)
		}
		if err := store.UpsertHost(rec); err != nil {
			t.Fatalf("seed host: %v", err)
		}

		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/api/nodes/node-target-01", strings.NewReader(oversized("name")))
		api.handleUpdate(recorder, req, "node-target-01")

		if recorder.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413: %s", recorder.Code, recorder.Body.String())
		}
		stored, found, err := store.GetHostByID("node-target-01")
		if err != nil || !found {
			t.Fatalf("GetHostByID: found=%v err=%v", found, err)
		}
		obj, err := ParseObject(stored.NodeJSON)
		if err != nil {
			t.Fatalf("ParseObject stored: %v", err)
		}
		if name, _ := obj.GetString("name"); name != "Target Initial" {
			t.Errorf("oversized update changed name to %q", name)
		}
	})

	t.Run("probe-host", func(t *testing.T) {
		probed := false
		runner := &stubRunner{
			runFn: func(ctx context.Context, node *Object, command string, timeout time.Duration) (string, error) {
				probed = true
				return "", nil
			},
		}
		_, store, api, _ := setupTestServer(t, runner)

		recorder := httptest.NewRecorder()
		body := `{"host":"192.168.1.120","padding":"` + strings.Repeat("x", maxJSONBodyBytes+1) + `"}`
		req := httptest.NewRequest(http.MethodPost, "/api/nodes/probe-host", strings.NewReader(body))
		api.handleProbeHostUnbound(recorder, req)

		if recorder.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413: %s", recorder.Code, recorder.Body.String())
		}
		if probed {
			t.Error("oversized probe body must not reach the runner")
		}
		hosts, _ := store.GetAllHosts()
		if len(hosts) != 0 {
			t.Errorf("oversized probe must not create a node, got %d hosts", len(hosts))
		}
	})
}

func TestGETNodesSeedsBaselineAndPopulatesSpecs(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	store, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	defer store.Close()

	api, err := New(Options{
		Store:        store,
		SeedBaseline: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/nodes", api.HandleNodes)
	api.Register(mux)

	server := httptest.NewServer(mux)
	defer server.Close()

	resp, err := http.Get(server.URL + "/api/nodes")
	if err != nil {
		t.Fatalf("GET /api/nodes: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected status 200, got %d", resp.StatusCode)
	}

	var nodes []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&nodes); err != nil {
		t.Fatalf("decode nodes: %v", err)
	}

	if len(nodes) != 8 {
		t.Fatalf("expected 8 baseline nodes, got %d", len(nodes))
	}

	for _, n := range nodes {
		id, _ := n["id"].(string)
		shortName, _ := n["shortName"].(string)
		badge, _ := n["badge"].(string)
		badgeColor, _ := n["badgeColor"].(string)
		sshUser, _ := n["sshUser"].(string)
		tags, _ := n["tags"].([]any)

		if shortName == "" || badge == "" || badgeColor == "" || sshUser == "" || len(tags) == 0 {
			t.Errorf("node %s missing metadata fields: %+v", id, n)
		}

		specs, ok := n["specs"].(map[string]any)
		if !ok || specs == nil {
			t.Fatalf("node %s has nil/missing specs", id)
		}

		checkNonEmpty := func(field string) {
			val, _ := specs[field].(string)
			if strings.TrimSpace(val) == "" {
				t.Errorf("node %s missing specs.%s", id, field)
			}
		}

		checkPositive := func(field string) {
			val, _ := specs[field].(float64)
			if val <= 0 {
				t.Errorf("node %s invalid specs.%s: %v", id, field, specs[field])
			}
		}

		checkNonEmpty("motherboard")
		checkNonEmpty("bios")
		checkNonEmpty("cpu")
		checkPositive("vcpus")
		checkPositive("ramGiB")
		checkNonEmpty("ipmi")
		checkNonEmpty("ecc")
		checkNonEmpty("secureBoot")
		checkNonEmpty("iommu")
	}
}

func TestGETNodesRepairsMissingSpecsOnCustomNode(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	store, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	defer store.Close()

	// Insert legacy record without specs; the stored cpu must survive verbatim.
	legacyJSON := `{"id":"node-custom-legacy","name":"custom-server","ip":"192.168.1.90","specs":{"cpu":"AMD Ryzen 3 PRO 3200G"}}`
	err = store.UpsertHost(hostcache.NodeRecord{
		ID:       "node-custom-legacy",
		Name:     "custom-server",
		IP:       "192.168.1.90",
		NodeJSON: json.RawMessage(legacyJSON),
	})
	if err != nil {
		t.Fatalf("UpsertHost: %v", err)
	}

	api, err := New(Options{
		Store:        store,
		SeedBaseline: false,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/nodes", api.HandleNodes)
	api.Register(mux)

	server := httptest.NewServer(mux)
	defer server.Close()

	resp, err := http.Get(server.URL + "/api/nodes")
	if err != nil {
		t.Fatalf("GET /api/nodes: %v", err)
	}
	defer resp.Body.Close()

	var nodes []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&nodes); err != nil {
		t.Fatalf("decode nodes: %v", err)
	}

	if len(nodes) != 1 {
		t.Fatalf("expected 1 node, got %d", len(nodes))
	}

	n := nodes[0]
	if ip, _ := n["ip"].(string); ip != "192.168.1.90" {
		t.Errorf("stored ip = %q, want 192.168.1.90", ip)
	}
	specs, ok := n["specs"].(map[string]any)
	if !ok || specs == nil {
		t.Fatalf("expected specs to be populated on legacy node, got %+v", n)
	}

	// All nine keys exist with honest placeholders; nothing is invented.
	for _, field := range []string{"motherboard", "bios", "ipmi", "ecc", "secureBoot", "iommu"} {
		if val, ok := specs[field]; !ok || val != "" {
			t.Errorf("specs.%s = %v (present %v), want empty placeholder", field, val, ok)
		}
	}
	for _, field := range []string{"vcpus", "ramGiB"} {
		if val, ok := specs[field]; !ok || val != float64(0) {
			t.Errorf("specs.%s = %v (present %v), want 0 placeholder", field, val, ok)
		}
	}
	if cpu, _ := specs["cpu"].(string); cpu != "AMD Ryzen 3 PRO 3200G" {
		t.Errorf("stored cpu = %q, want AMD Ryzen 3 PRO 3200G", cpu)
	}
}

func TestGETNodesRefreshPreservesSpecs(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	store, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	defer store.Close()

	fakeStatus := func() (*tailscale.Status, error) {
		st := &tailscale.Status{}
		st.Self.HostName = "dev-pc"
		st.Self.DNSName = "dev-pc.leo-banjo.ts.net."
		st.Self.TailscaleIPs = []string{"100.97.159.101"}
		st.Self.Online = true

		st.Peer = map[string]tailscale.PeerStatus{
			"likes-it-cold": {
				ID:           "node-likes-it-cold",
				HostName:     "likes-it-cold",
				DNSName:      "likes-it-cold.leo-banjo.ts.net.",
				TailscaleIPs: []string{"100.105.71.49"},
				Addrs:        []string{"192.168.8.249:41641"},
				Online:       true,
			},
			"ping": {
				ID:           "node-ping",
				HostName:     "ping",
				DNSName:      "ping.leo-banjo.ts.net.",
				TailscaleIPs: []string{"100.73.87.87"},
				Addrs:        []string{"10.0.0.88:41641"},
				Online:       false,
			},
		}
		return st, nil
	}

	api, err := New(Options{
		Store:           store,
		SeedBaseline:    true,
		TailscaleStatus: fakeStatus,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/nodes", api.HandleNodes)
	api.Register(mux)

	server := httptest.NewServer(mux)
	defer server.Close()

	resp, err := http.Get(server.URL + "/api/nodes?refresh=true")
	if err != nil {
		t.Fatalf("GET /api/nodes?refresh=true: %v", err)
	}
	defer resp.Body.Close()

	var nodes []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&nodes); err != nil {
		t.Fatalf("decode nodes: %v", err)
	}

	var pingNode map[string]any
	for _, n := range nodes {
		if id, _ := n["id"].(string); id == "node-ping" {
			pingNode = n
			break
		}
	}

	if pingNode == nil {
		t.Fatalf("node-ping not found in refreshed nodes")
	}

	if st, _ := pingNode["status"].(string); st != "stopped" {
		t.Errorf("expected ping status to be updated to stopped, got %q", st)
	}
	if ip, _ := pingNode["ip"].(string); ip != "10.0.0.88" {
		t.Errorf("expected ping ip to be updated to 10.0.0.88 from Addrs, got %q", ip)
	}

	specs, ok := pingNode["specs"].(map[string]any)
	if !ok || specs == nil {
		t.Fatalf("node-ping lost specs during refresh!")
	}
	if mb, _ := specs["motherboard"].(string); mb != "Dell 0Y7WYT (OptiPlex 7040)" {
		t.Errorf("expected Dell motherboard specs preserved, got %q", mb)
	}
	if cpu, _ := specs["cpu"].(string); cpu != "Intel(R) Core(TM) i5-6500 CPU @ 3.20GHz" {
		t.Errorf("expected Intel CPU specs preserved, got %q", cpu)
	}
}

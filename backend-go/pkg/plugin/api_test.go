package plugin_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
	atcingress "air-traffic-control/backend/pkg/ingress"
	"air-traffic-control/backend/pkg/plugin"
	_ "air-traffic-control/backend/plugins/all"
	"air-traffic-control/backend/plugins/network/ingress"
	"air-traffic-control/backend/plugins/storage/mdraid"
	"air-traffic-control/backend/plugins/storage/zfs"
	"air-traffic-control/backend/plugins/system/kernel"
	"air-traffic-control/backend/plugins/system/sensors"
)

type dummyRunner struct {
	responses map[string]string
}

func (d *dummyRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	for k, v := range d.responses {
		if strings.Contains(cmd, k) {
			return v, nil
		}
	}
	return "", nil
}

type memoryNodeResolver struct {
	mu    sync.RWMutex
	nodes map[string]plugin.HostFacts
}

func newMemoryNodeResolver() *memoryNodeResolver {
	return &memoryNodeResolver{
		nodes: map[string]plugin.HostFacts{
			"node-test-1": {
				NodeID:           "node-test-1",
				OSFamily:         "linux",
				HostRoute:        "127.0.0.1",
				ActiveConnection: "connection/local",
				ActiveElevation:  "elevation/none",
				ActivePackage:    "package/dnf",
			},
		},
	}
}

func (m *memoryNodeResolver) ResolveNode(nodeID string) (plugin.HostFacts, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	facts, ok := m.nodes[nodeID]
	return facts, ok, nil
}

type staticRunnerResolver struct {
	runner plugin.Runner
}

func (s *staticRunnerResolver) ResolveRunner(ctx context.Context, facts plugin.HostFacts) (plugin.Runner, error) {
	if s.runner != nil {
		return s.runner, nil
	}
	return &dummyRunner{}, nil
}

type failingRunnerResolver struct{ err error }

func (f *failingRunnerResolver) ResolveRunner(ctx context.Context, facts plugin.HostFacts) (plugin.Runner, error) {
	return nil, f.err
}

// An unreachable node exists; only its transport failed. Reporting that as 404
// "not found" hides the real cause (dial timeout / SSH refused) from the UI.
func TestAPI_NodeResolveStatusDistinguishesNotFoundFromUnreachable(t *testing.T) {
	mux := http.NewServeMux()
	plugin.NewAPI(plugin.APIOptions{
		NodeResolver:   newMemoryNodeResolver(),
		RunnerResolver: &failingRunnerResolver{err: fmt.Errorf("dial tcp 100.73.87.87:22: i/o timeout")},
	}).RegisterRoutes(mux)

	t.Run("unreachable node is 502", func(t *testing.T) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/nodes/node-test-1/plugins", nil))
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "i/o timeout") {
			t.Fatalf("body lost the transport error: %s", rec.Body.String())
		}
	})

	t.Run("unknown node is 404", func(t *testing.T) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/nodes/node-missing/plugins", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestAPI_ListPlugins(t *testing.T) {
	api := plugin.NewAPI(plugin.APIOptions{
		Registry:       nil, // uses defaultRegistry
		NodeResolver:   newMemoryNodeResolver(),
		RunnerResolver: &staticRunnerResolver{},
	})

	mux := http.NewServeMux()
	api.RegisterRoutes(mux)

	req := httptest.NewRequest(http.MethodGet, "/api/plugins", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}

	var plugins []plugin.PluginSummary
	if err := json.NewDecoder(rec.Body).Decode(&plugins); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if len(plugins) == 0 {
		t.Fatalf("expected registered plugins, got none")
	}

	// Verify we have plugins from connection, elevation, storage, etc.
	foundZFS := false
	for _, p := range plugins {
		if p.ID == "storage/zfs" {
			foundZFS = true
			if len(p.Actions) == 0 {
				t.Errorf("expected zfs to have actions in summary")
			}
			break
		}
	}
	if !foundZFS {
		t.Errorf("expected storage/zfs in plugin list")
	}
}

func TestAPI_NodePluginsAndModules(t *testing.T) {
	nodeResolver := newMemoryNodeResolver()
	runner := &dummyRunner{
		responses: map[string]string{
			"command -v zpool":      "/usr/sbin/zpool",
			"command -v zfs":        "/usr/sbin/zfs",
			"zpool list -H -o name": "tank\n",
		},
	}

	api := plugin.NewAPI(plugin.APIOptions{
		NodeResolver:   nodeResolver,
		RunnerResolver: &staticRunnerResolver{runner: runner},
	})

	mux := http.NewServeMux()
	api.RegisterRoutes(mux)

	// 1. GET /api/nodes/:id/plugins
	t.Run("NodePlugins", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/nodes/node-test-1/plugins", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var detected []plugin.NodePluginItem
		if err := json.NewDecoder(rec.Body).Decode(&detected); err != nil {
			t.Fatalf("failed to decode response: %v", err)
		}

		foundZfs := false
		for _, item := range detected {
			if item.ID == "storage/zfs" {
				foundZfs = true
				if !item.Detection.Detected {
					t.Errorf("expected zfs to be detected")
				}
				if !strings.Contains(item.Detection.Status, "pool") {
					t.Errorf("expected zfs status to contain pool, got %s", item.Detection.Status)
				}
			}
		}
		if !foundZfs {
			t.Errorf("expected storage/zfs in detected node plugins list")
		}
	})

	// 2. GET /api/nodes/:id/modules
	t.Run("NodeModules", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/nodes/node-test-1/modules", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var modules []plugin.NodeModuleItem
		if err := json.NewDecoder(rec.Body).Decode(&modules); err != nil {
			t.Fatalf("failed to decode response: %v", err)
		}

		foundActive := false
		for _, m := range modules {
			if m.ID == "storage/zfs" {
				if m.Status != "active" {
					t.Errorf("expected zfs status active, got %s", m.Status)
				}
				foundActive = true
			}
		}
		if !foundActive {
			t.Errorf("expected zfs module in active status")
		}
	})
}

func TestAPI_ReadAndActionEndpoints(t *testing.T) {
	nodeResolver := newMemoryNodeResolver()
	runner := &dummyRunner{
		responses: map[string]string{
			"findmnt": "{\"filesystems\": []}\n===ZFS===\ntank/data 10G 5G 5G /tank/data\n===ZPOOL===\npool: tank state: ONLINE\n===ZPOOL_LIST===\ntank 100G 20G 80G ONLINE",
		},
	}

	api := plugin.NewAPI(plugin.APIOptions{
		NodeResolver:   nodeResolver,
		RunnerResolver: &staticRunnerResolver{runner: runner},
	})

	mux := http.NewServeMux()
	api.RegisterRoutes(mux)

	// 1. GET /api/nodes/:id/plugins/:kind/:name (Read)
	t.Run("PluginRead", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/nodes/node-test-1/plugins/storage/zfs", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var res map[string]any
		if err := json.NewDecoder(rec.Body).Decode(&res); err != nil {
			t.Fatalf("failed to decode read response: %v", err)
		}

		if res["zpoolList"] == nil {
			t.Errorf("expected zpoolList in read response, got: %v", res)
		}
	})

	// 2. POST /api/nodes/:id/plugins/:kind/:name/actions/:action (Action Compile)
	t.Run("PluginActionCompile", func(t *testing.T) {
		payload := map[string]any{
			"options": map[string]any{
				"pool": "tank",
			},
		}
		bodyBytes, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/nodes/node-test-1/plugins/storage/zfs/actions/scrub", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var task plugin.TaskSpec
		if err := json.NewDecoder(rec.Body).Decode(&task); err != nil {
			t.Fatalf("failed to decode task response: %v", err)
		}

		if len(task.Steps) == 0 {
			t.Fatalf("expected compiled task steps, got 0")
		}
		if task.Steps[0].Module != "community.general.zpool" {
			t.Errorf("expected module community.general.zpool, got %s", task.Steps[0].Module)
		}
	})
}

// TestAPI_ActionBodySizeLimit verifies the action compile endpoint caps the
// request body and rejects oversized payloads with 413 before processing.
func TestAPI_ActionBodySizeLimit(t *testing.T) {
	api := plugin.NewAPI(plugin.APIOptions{
		NodeResolver:   newMemoryNodeResolver(),
		RunnerResolver: &staticRunnerResolver{runner: &dummyRunner{}},
	})
	mux := http.NewServeMux()
	api.RegisterRoutes(mux)

	payload := `{"options":{"pool":"` + strings.Repeat("x", (1<<20)+1) + `"}}`
	req := httptest.NewRequest(http.MethodPost, "/api/nodes/node-test-1/plugins/storage/zfs/actions/scrub", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "request body too large") {
		t.Errorf("body = %q, want it to mention the oversized body", rec.Body.String())
	}
}

func TestAPI_PluginQueryEndpoint(t *testing.T) {
	api := plugin.NewAPI(plugin.APIOptions{
		NodeResolver:   newMemoryNodeResolver(),
		RunnerResolver: &staticRunnerResolver{runner: &dummyRunner{}},
	})
	mux := http.NewServeMux()
	api.RegisterRoutes(mux)

	t.Run("DriverFallback", func(t *testing.T) {
		body, _ := json.Marshal(plugin.QueryRequest{Engine: "rocksdb", Query: "scan"})
		req := httptest.NewRequest(http.MethodPost, "/api/nodes/node-test-1/plugins/database/unified/query", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var res plugin.QueryResult
		if err := json.NewDecoder(rec.Body).Decode(&res); err != nil {
			t.Fatalf("failed to decode query response: %v", err)
		}
		if res.Fallback != "cli" {
			t.Errorf("expected cli fallback for rocksdb, got %+v", res)
		}
		if res.Driver != "go" {
			t.Errorf("expected driver=go, got %q", res.Driver)
		}
		if res.Error == "" {
			t.Error("expected an explanatory driver error")
		}
	})

	t.Run("EmptyQueryRejected", func(t *testing.T) {
		body, _ := json.Marshal(plugin.QueryRequest{Engine: "postgres"})
		req := httptest.NewRequest(http.MethodPost, "/api/nodes/node-test-1/plugins/database/unified/query", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("expected 400 for empty query, got %d", rec.Code)
		}
	})

	t.Run("UnknownPlugin", func(t *testing.T) {
		body, _ := json.Marshal(plugin.QueryRequest{Engine: "postgres", Query: "SELECT 1"})
		req := httptest.NewRequest(http.MethodPost, "/api/nodes/node-test-1/plugins/database/missing/query", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("expected 404 for unknown plugin, got %d", rec.Code)
		}
	})
}

func TestAPI_CachingAndRefresh(t *testing.T) {
	nodeResolver := newMemoryNodeResolver()
	runner := &dummyRunner{
		responses: map[string]string{
			"command -v zpool":      "/usr/sbin/zpool",
			"command -v zfs":        "/usr/sbin/zfs",
			"zpool list -H -o name": "tank\n",
		},
	}

	api := plugin.NewAPI(plugin.APIOptions{
		NodeResolver:   nodeResolver,
		RunnerResolver: &staticRunnerResolver{runner: runner},
	})

	mux := http.NewServeMux()
	api.RegisterRoutes(mux)

	// First call - populates cache
	req1 := httptest.NewRequest(http.MethodGet, "/api/nodes/node-test-1/plugins", nil)
	rec1 := httptest.NewRecorder()
	mux.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("call 1 failed: %d", rec1.Code)
	}

	// Second call - should hit cache
	req2 := httptest.NewRequest(http.MethodGet, "/api/nodes/node-test-1/plugins", nil)
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("call 2 failed: %d", rec2.Code)
	}

	// POST /api/nodes/:id/plugins/refresh
	refreshReq := httptest.NewRequest(http.MethodPost, "/api/nodes/node-test-1/plugins/refresh", nil)
	refreshRec := httptest.NewRecorder()
	mux.ServeHTTP(refreshRec, refreshReq)
	if refreshRec.Code != http.StatusOK {
		t.Fatalf("refresh call failed: %d", refreshRec.Code)
	}
}

func TestAPI_SQLiteNodeResolver(t *testing.T) {
	// Test resolving against real data/hosts-cache.sqlite if present
	candidates := []string{
		filepath.Join("..", "..", "..", "data", "hosts-cache.sqlite"),
		filepath.Join("..", "..", "data", "hosts-cache.sqlite"),
		filepath.Join("data", "hosts-cache.sqlite"),
	}
	var dbPath string
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			dbPath = c
			break
		}
	}
	if dbPath == "" {
		t.Skip("data/hosts-cache.sqlite not found, skipping SQLite resolver test")
	}

	// Check if the hosts table exists
	d, err := sql.Open("sqlite", dbPath+"?mode=ro")
	if err != nil {
		t.Skip("cannot open sqlite database for table check")
	}
	defer d.Close()
	var tableExists int
	err = d.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='hosts'").Scan(&tableExists)
	if err != nil || tableExists == 0 {
		t.Skip("hosts table not found in SQLite database")
	}

	resolver, err := plugin.NewSQLiteNodeResolver(dbPath)
	if err != nil {
		t.Fatalf("failed to create sqlite node resolver: %v", err)
	}
	defer resolver.Close()

	facts, found, err := resolver.ResolveNode("node-likes-it-cold")
	if err != nil {
		t.Fatalf("failed to resolve node: %v", err)
	}
	if !found {
		t.Fatalf("node-likes-it-cold not found in SQLite db")
	}

	if facts.NodeID != "node-likes-it-cold" {
		t.Errorf("expected node ID node-likes-it-cold, got %s", facts.NodeID)
	}
	if facts.OSFamily != "linux" {
		t.Errorf("expected OSFamily linux, got %s", facts.OSFamily)
	}
	if facts.HostRoute == "" {
		t.Errorf("expected non-empty HostRoute")
	}
}

func TestResolveDBPath(t *testing.T) {
	// Explicit path wins verbatim.
	if got := plugin.ResolveDBPath("/tmp/explicit-hosts-cache.sqlite"); got != "/tmp/explicit-hosts-cache.sqlite" {
		t.Fatalf("explicit path not honored: got %q", got)
	}

	// ATC_DB_PATH env var is consulted when no explicit path is given.
	t.Setenv("ATC_DB_PATH", "/tmp/env-hosts-cache.sqlite")
	if got := plugin.ResolveDBPath(""); got != "/tmp/env-hosts-cache.sqlite" {
		t.Fatalf("ATC_DB_PATH not honored: got %q", got)
	}

	// With neither set, resolution walks upward and must never be empty.
	t.Setenv("ATC_DB_PATH", "")
	if got := plugin.ResolveDBPath(""); got == "" {
		t.Fatal("ResolveDBPath returned empty string")
	}
}

func TestNodeResolver_NoLocalhostFallback(t *testing.T) {
	// A non-local node (`dev-pc`) must resolve to its own address and SSH
	// transport, never silently to localhost.
	tmp := t.TempDir() + "/hosts-cache.sqlite"
	store, err := hostcache.Open(tmp)
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	if err := store.UpsertHost(hostcache.NodeRecord{
		ID:        "dev-pc",
		Name:      "dev-pc",
		ShortName: "dev-pc",
		IP:        "10.0.0.5",
		Port:      22,
		SSHUser:   "core",
	}); err != nil {
		t.Fatalf("UpsertHost(dev-pc): %v", err)
	}

	resolver := plugin.NewStoreNodeResolver(store)
	facts, ok, err := resolver.ResolveNode("dev-pc")
	if err != nil {
		t.Fatalf("ResolveNode(dev-pc) error: %v", err)
	}
	if !ok {
		t.Fatal("ResolveNode(dev-pc) ok=false")
	}
	if facts.NodeID != "dev-pc" {
		t.Errorf("NodeID = %q, want dev-pc", facts.NodeID)
	}
	if facts.HostRoute != "10.0.0.5" {
		t.Errorf("HostRoute = %q, want 10.0.0.5", facts.HostRoute)
	}
	if facts.ActiveConnection != "connection/ssh" {
		t.Errorf("ActiveConnection = %q, want connection/ssh", facts.ActiveConnection)
	}

	// A node with identifying data but no routable address must not fall back
	// to localhost; the shared resolver must error explicitly.
	if err := store.UpsertHost(hostcache.NodeRecord{
		ID:        "orphan",
		Name:      "orphan",
		ShortName: "orphan",
		// IP / TailscaleIP / TailscaleHost / HostRoute are all empty.
	}); err != nil {
		t.Fatalf("UpsertHost(orphan): %v", err)
	}
	if _, _, err := resolver.ResolveNode("orphan"); err == nil {
		t.Fatal("ResolveNode(orphan) expected an error, got nil")
	}
}

// stubConnectionPlugin is a connection plugin that hands back a prebuilt
// runner instead of dialing a real transport.
type stubConnectionPlugin struct {
	fakePlugin
	runner plugin.Runner
}

func (p *stubConnectionPlugin) NewRunner(h plugin.HostFacts) (plugin.Runner, error) {
	return p.runner, nil
}

const stubConnectionPluginID = "connection/resolve-runner-stub"

// registerStubConnectionPlugin makes the stub available in the global registry
// used by DefaultRunnerResolver. It tolerates repeat runs (-count=N) by
// reusing an already-registered instance.
func registerStubConnectionPlugin(t *testing.T) {
	t.Helper()
	if _, ok := plugin.Get(stubConnectionPluginID); ok {
		return
	}
	err := plugin.Register(&stubConnectionPlugin{
		fakePlugin: fakePlugin{
			meta: plugin.Meta{
				ID:   stubConnectionPluginID,
				Kind: plugin.KindConnection,
				Name: "resolve-runner-stub",
			},
		},
		runner: &dummyRunner{},
	})
	if err != nil {
		t.Fatalf("register stub connection plugin: %v", err)
	}
}

// TestResolveRunner_SelectsLocalForLoopbackRoutes exercises the real resolver:
// loopback routes must resolve to connection/local, whose NewRunner only
// builds a local runner and never dials the network.
func TestResolveRunner_SelectsLocalForLoopbackRoutes(t *testing.T) {
	resolver := &plugin.DefaultRunnerResolver{}
	for _, route := range []string{"", "127.0.0.1", "localhost", "::1"} {
		route := route
		t.Run(route, func(t *testing.T) {
			runner, err := resolver.ResolveRunner(context.Background(), plugin.HostFacts{
				NodeID:    "dev-pc",
				HostRoute: route,
			})
			if err != nil {
				t.Fatalf("ResolveRunner(%q): %v", route, err)
			}
			if runner == nil {
				t.Fatalf("ResolveRunner(%q) returned nil runner", route)
			}
		})
	}
}

// TestResolveRunner_PrefersActiveConnection asserts the explicit connection
// plugin wins over the route without starting tsnet for the tailnet route.
func TestResolveRunner_PrefersActiveConnection(t *testing.T) {
	registerStubConnectionPlugin(t)

	resolver := &plugin.DefaultRunnerResolver{}
	runner, err := resolver.ResolveRunner(context.Background(), plugin.HostFacts{
		NodeID:           "dev-pc",
		HostRoute:        "node.ts.net",
		ActiveConnection: stubConnectionPluginID,
	})
	if err != nil {
		t.Fatalf("ResolveRunner with explicit connection: %v", err)
	}
	if runner == nil {
		t.Fatal("ResolveRunner with explicit connection returned nil runner")
	}
}

// TestResolveRunner_FallsBackWhenPluginMissing covers the fallback branch: an
// unregistered ActiveConnection falls back to the route's default plugin
// (connection/local here, so no dial).
func TestResolveRunner_FallsBackWhenPluginMissing(t *testing.T) {
	resolver := &plugin.DefaultRunnerResolver{}
	runner, err := resolver.ResolveRunner(context.Background(), plugin.HostFacts{
		NodeID:           "dev-pc",
		HostRoute:        "127.0.0.1",
		ActiveConnection: "connection/not-registered",
	})
	if err != nil {
		t.Fatalf("ResolveRunner fallback: %v", err)
	}
	if runner == nil {
		t.Fatal("ResolveRunner fallback returned nil runner")
	}
}

// mdraidCommandRunner answers the one command storage/mdraid issues.
func mdraidCommandRunner(mdstat string) *fakeRunner {
	return &fakeRunner{cmdHandler: func(cmd string) (string, error) {
		if cmd == "cat /proc/mdstat" {
			return mdstat, nil
		}
		return "", nil
	}}
}

// TestAPI_PluginReadCachesMDRAIDSection pins storage/mdraid as a section
// writer: a successful read is cached under the canonical host ID as the
// "mdraid" section the alerts rule reads.
func TestAPI_PluginReadCachesMDRAIDSection(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-mdraid-1"
	seedSectionHost(t, store, hostID)

	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, mdraid.New())
	api := newSectionCacheAPI(t, reg, plugin.NewStoreNodeResolver(store),
		mdraidCommandRunner("md0 : active raid1 sda1[0] sdb1[1]\n      100 blocks super 1.2 [2/2] [UU]\n"), store)

	if rec := getPluginRead(t, api, "/api/nodes/"+hostID+"/plugins/storage/mdraid"); rec.Code != http.StatusOK {
		t.Fatalf("mdraid read = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	entry, ok, err := store.GetHostSection(hostID, "mdraid")
	if err != nil {
		t.Fatalf("GetHostSection: %v", err)
	}
	if !ok {
		t.Fatal("mdraid section was not cached after a successful read")
	}
	var state mdraid.State
	if err := json.Unmarshal(entry.DataJSON, &state); err != nil {
		t.Fatalf("decode cached mdraid section: %v", err)
	}
	if len(state.Arrays) != 1 || state.Arrays[0].Name != "md0" || state.Arrays[0].Degraded {
		t.Fatalf("unexpected cached mdraid state: %+v", state)
	}
}

// ingressCommandRunner answers the network/ingress collector's fixed
// discovery and read commands with empty output: every missing file is
// tolerated, so the read yields an empty Snapshot plus its no-files warning.
func ingressCommandRunner() *fakeRunner {
	return &fakeRunner{cmdHandler: func(string) (string, error) { return "", nil }}
}

// TestAPI_PluginReadCachesIngressSection pins network/ingress as a section
// writer: a successful read is cached under the canonical host ID as the
// "ingress" section ingressapi and the certificate expiry rule read.
func TestAPI_PluginReadCachesIngressSection(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-ingress-1"
	seedSectionHost(t, store, hostID)

	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, ingress.New())
	api := newSectionCacheAPI(t, reg, plugin.NewStoreNodeResolver(store), ingressCommandRunner(), store)

	if rec := getPluginRead(t, api, "/api/nodes/"+hostID+"/plugins/network/ingress"); rec.Code != http.StatusOK {
		t.Fatalf("ingress read = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	entry, ok, err := store.GetHostSection(hostID, "ingress")
	if err != nil {
		t.Fatalf("GetHostSection: %v", err)
	}
	if !ok {
		t.Fatal("ingress section was not cached after a successful read")
	}
	var snapshot atcingress.Snapshot
	if err := json.Unmarshal(entry.DataJSON, &snapshot); err != nil {
		t.Fatalf("decode cached ingress section: %v", err)
	}
	if len(snapshot.Certificates) != 0 || len(snapshot.Routes) != 0 {
		t.Fatalf("unexpected cached ingress snapshot: %+v", snapshot)
	}
	if len(snapshot.Warnings) == 0 {
		t.Fatal("cached ingress snapshot lost the collector's no-files warning")
	}
}

func TestAPI_PluginReadIngressWithoutStoreDoesNotPanic(t *testing.T) {
	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, ingress.New())
	api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(), ingressCommandRunner(), nil)

	rec := getPluginRead(t, api, "/api/nodes/node-test-1/plugins/network/ingress")
	if rec.Code != http.StatusOK {
		t.Fatalf("ingress read without a store = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var snapshot atcingress.Snapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snapshot); err != nil {
		t.Fatalf("decode ingress read response: %v", err)
	}
}

func TestAPI_PluginReadMDRAIDWithoutStoreDoesNotPanic(t *testing.T) {
	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, mdraid.New())
	api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(),
		mdraidCommandRunner("md0 : active raid1 sda1[0]\n      100 blocks [1/1] [U]\n"), nil)

	rec := getPluginRead(t, api, "/api/nodes/node-test-1/plugins/storage/mdraid")
	if rec.Code != http.StatusOK {
		t.Fatalf("mdraid read without a store = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var state mdraid.State
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
		t.Fatalf("decode mdraid read response: %v", err)
	}
	if len(state.Arrays) != 1 || state.Arrays[0].Name != "md0" {
		t.Fatalf("unexpected mdraid read response: %s", rec.Body.String())
	}
}

// zfsCommandRunner answers the one composite command storage/zfs issues with
// the section markers its Read splits on.
func zfsCommandRunner(zpoolStatus string) *fakeRunner {
	return &fakeRunner{cmdHandler: func(cmd string) (string, error) {
		if !strings.Contains(cmd, "zpool status") {
			return "", nil
		}
		return strings.Join([]string{
			"/mnt/tank/data zfs rw 0 0",
			"===ZFS===",
			"tank/data\t/mnt/tank/data",
			"===ZPOOL===",
			zpoolStatus,
			"===ZPOOL_LIST===",
			"tank\t1.8T\t1.2T\t33\t0\t-",
		}, "\n"), nil
	}}
}

// TestAPI_PluginReadCachesZFSSection pins storage/zfs as a section writer: a
// successful read is cached under the canonical host ID as the "zfs" section
// the pool health rule reads.
func TestAPI_PluginReadCachesZFSSection(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-zfs-1"
	seedSectionHost(t, store, hostID)

	zpoolStatus := "  pool: tank\n state: DEGRADED\nconfig:\n\n\tNAME        STATE     READ WRITE CKSUM\n\ttank        DEGRADED     0     0     0\n\t  mirror-0  DEGRADED     0     0     0\n\t    sda     ONLINE       0     0     0\n\t    sdb     FAULTED      3     0     0\nerrors: No known data errors"
	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, zfs.New())
	api := newSectionCacheAPI(t, reg, plugin.NewStoreNodeResolver(store), zfsCommandRunner(zpoolStatus), store)

	if rec := getPluginRead(t, api, "/api/nodes/"+hostID+"/plugins/storage/zfs"); rec.Code != http.StatusOK {
		t.Fatalf("zfs read = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	entry, ok, err := store.GetHostSection(hostID, "zfs")
	if err != nil {
		t.Fatalf("GetHostSection: %v", err)
	}
	if !ok {
		t.Fatal("zfs section was not cached after a successful read")
	}
	var payload struct {
		Findmnt     string `json:"findmnt"`
		ZFSList     string `json:"zfsList"`
		ZpoolStatus string `json:"zpoolStatus"`
		ZpoolList   string `json:"zpoolList"`
	}
	if err := json.Unmarshal(entry.DataJSON, &payload); err != nil {
		t.Fatalf("decode cached zfs section: %v", err)
	}
	if !strings.Contains(payload.ZpoolStatus, "pool: tank") || !strings.Contains(payload.ZpoolStatus, "state: DEGRADED") {
		t.Fatalf("cached zpoolStatus = %q, want the plugin's status text", payload.ZpoolStatus)
	}
	if payload.ZFSList == "" || payload.ZpoolList == "" {
		t.Fatalf("cached zfs payload lost a field: %s", entry.DataJSON)
	}
}

func TestAPI_PluginReadZFSWithoutStoreDoesNotPanic(t *testing.T) {
	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, zfs.New())
	api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(),
		zfsCommandRunner("  pool: tank\n state: ONLINE\nerrors: No known data errors"), nil)

	rec := getPluginRead(t, api, "/api/nodes/node-test-1/plugins/storage/zfs")
	if rec.Code != http.StatusOK {
		t.Fatalf("zfs read without a store = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode zfs read response: %v", err)
	}
	if status, _ := payload["zpoolStatus"].(string); !strings.Contains(status, "state: ONLINE") {
		t.Fatalf("unexpected zfs read response: %s", rec.Body.String())
	}
}

// sensorsCommandRunner answers the system/sensors read with one chip and one
// sensor, matching on the fixed hwmon command.
func sensorsCommandRunner() *fakeRunner {
	return &fakeRunner{cmdHandler: func(cmd string) (string, error) {
		if !strings.Contains(cmd, "/sys/class/hwmon") {
			return "", nil
		}
		return strings.Join([]string{
			"/sys/class/hwmon/hwmon0/name\tcoretemp",
			"/sys/class/hwmon/hwmon0/temp1_input\t45000",
		}, "\n"), nil
	}}
}

// TestAPI_PluginReadCachesSensorsSection pins system/sensors as a section
// writer: a successful read is cached under the canonical host ID as the
// "sensors" section the sensor alert rules read.
func TestAPI_PluginReadCachesSensorsSection(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-sensors-1"
	seedSectionHost(t, store, hostID)

	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, sensors.New())
	api := newSectionCacheAPI(t, reg, plugin.NewStoreNodeResolver(store), sensorsCommandRunner(), store)

	if rec := getPluginRead(t, api, "/api/nodes/"+hostID+"/plugins/system/sensors"); rec.Code != http.StatusOK {
		t.Fatalf("sensors read = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	entry, ok, err := store.GetHostSection(hostID, "sensors")
	if err != nil {
		t.Fatalf("GetHostSection: %v", err)
	}
	if !ok {
		t.Fatal("sensors section was not cached after a successful read")
	}
	var state sensors.State
	if err := json.Unmarshal(entry.DataJSON, &state); err != nil {
		t.Fatalf("decode cached sensors section: %v", err)
	}
	if len(state.Chips) != 1 || state.Chips[0].Name != "coretemp" || state.Summary.Sensors != 1 {
		t.Fatalf("unexpected cached sensors state: %+v", state)
	}
}

// kernelCommandRunner answers the system/kernel read with an older running
// release, a pending reboot with one package and a newer kernel in /boot.
func kernelCommandRunner() *fakeRunner {
	return &fakeRunner{cmdHandler: func(cmd string) (string, error) {
		switch {
		case cmd == "uname -r":
			return "6.8.0-44-generic\n", nil
		case cmd == "uname -m":
			return "x86_64\n", nil
		case cmd == "cat /var/run/reboot-required 2>/dev/null || true":
			return "*** System restart required ***\n", nil
		case cmd == "cat /var/run/reboot-required.pkgs 2>/dev/null || true":
			return "linux-image-6.8.0-45-generic\n", nil
		case strings.HasPrefix(cmd, "ls -1 /boot/vmlinuz-"):
			return "/boot/vmlinuz-6.8.0-44-generic\n/boot/vmlinuz-6.8.0-45-generic\n", nil
		}
		return "", nil
	}}
}

// TestAPI_PluginReadCachesKernelSection pins system/kernel as a section writer:
// a successful read is cached under the canonical host ID as the "kernel"
// section the reboot and kernel-update alert rules read.
func TestAPI_PluginReadCachesKernelSection(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-kernel-1"
	seedSectionHost(t, store, hostID)

	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, kernel.New())
	api := newSectionCacheAPI(t, reg, plugin.NewStoreNodeResolver(store), kernelCommandRunner(), store)

	if rec := getPluginRead(t, api, "/api/nodes/"+hostID+"/plugins/system/kernel"); rec.Code != http.StatusOK {
		t.Fatalf("kernel read = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	entry, ok, err := store.GetHostSection(hostID, "kernel")
	if err != nil {
		t.Fatalf("GetHostSection: %v", err)
	}
	if !ok {
		t.Fatal("kernel section was not cached after a successful read")
	}
	var state kernel.State
	if err := json.Unmarshal(entry.DataJSON, &state); err != nil {
		t.Fatalf("decode cached kernel section: %v", err)
	}
	if state.Release != "6.8.0-44-generic" || !state.RebootRequired || !state.KernelUpdatePending {
		t.Fatalf("unexpected cached kernel state: %+v", state)
	}
	if state.NewestInstalledKernel != "6.8.0-45-generic" || !state.Summary.RebootRequired || !state.Summary.KernelUpdatePending {
		t.Fatalf("cached kernel summary = %+v newest = %q, want the pending markers", state.Summary, state.NewestInstalledKernel)
	}
}

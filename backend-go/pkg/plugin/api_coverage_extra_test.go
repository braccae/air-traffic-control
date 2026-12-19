package plugin

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/collections"
	"air-traffic-control/backend/pkg/hostcache"
)

// directRunnerResolver hands back a prebuilt runner without dialing anything.
type directRunnerResolver struct{ runner Runner }

func (d directRunnerResolver) ResolveRunner(context.Context, HostFacts) (Runner, error) {
	return d.runner, nil
}

// TestStoreNodeResolverErrorBranches covers the two error returns of the
// hostcache-backed resolver: a closed store fails the ID lookup, and a
// malformed persisted row fails the full listing used as a fallback.
func TestStoreNodeResolverErrorBranches(t *testing.T) {
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts.sqlite"))
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	if err := store.UpsertHost(hostcache.NodeRecord{ID: "n1", Name: "n1", ShortName: "n1", IP: "10.0.0.1"}); err != nil {
		t.Fatalf("UpsertHost: %v", err)
	}
	resolver := NewStoreNodeResolver(store)

	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, _, err := resolver.ResolveNode("n1"); err == nil {
		t.Fatal("expected an error from a closed store")
	}

	dbPath := filepath.Join(t.TempDir(), "hosts2.sqlite")
	store2, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	defer func() { _ = store2.Close() }()

	writer, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := writer.Exec(`INSERT INTO hosts
		(id, name, short_name, group_name, ip, port, ssh_user, tailscale_ip, tailscale_host, status, sort_order, node_json, updated_at)
		VALUES ('bad', 'bad', 'bad', '', '', 0, '', '', '', '', 0, '{not json', 0)`); err != nil {
		t.Fatalf("insert malformed host row: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}

	resolver2 := NewStoreNodeResolver(store2)
	if _, _, err := resolver2.ResolveNode("missing"); err == nil {
		t.Fatal("expected the malformed host row to fail the listing")
	}
}

// TestRepoRootGetwdFailure covers the defensive os.Getwd error return: a
// process whose working directory has been removed cannot resolve a repo root.
func TestRepoRootGetwdFailure(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gone")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	t.Chdir(dir)
	if err := os.Remove(dir); err != nil {
		t.Fatalf("Remove: %v", err)
	}

	if root, ok := repoRoot(); ok || root != "" {
		t.Fatalf("repoRoot() from a removed cwd = %q, %v; want \"\", false", root, ok)
	}
}

// TestBuildHostFactsTailscaleHostAndPrivilege covers the tailscale-host route
// fallback and the privilege-method elevation default.
func TestBuildHostFactsTailscaleHostAndPrivilege(t *testing.T) {
	facts, err := buildHostFacts("n1", "", "", "", "", "node-1.ts.net", "", nil)
	if err != nil {
		t.Fatalf("buildHostFacts: %v", err)
	}
	if facts.HostRoute != "node-1.ts.net" {
		t.Errorf("HostRoute = %q, want node-1.ts.net", facts.HostRoute)
	}
	if facts.ActiveConnection != "connection/tailscale" {
		t.Errorf("ActiveConnection = %q, want connection/tailscale", facts.ActiveConnection)
	}

	facts, err = buildHostFacts("n2", "10.0.0.2", "", "", "", "", "", []byte(`{"privilegeMethod":"doas"}`))
	if err != nil {
		t.Fatalf("buildHostFacts: %v", err)
	}
	if facts.ActiveElevation != "elevation/doas" {
		t.Errorf("ActiveElevation = %q, want elevation/doas", facts.ActiveElevation)
	}
}

// newCoverageAPI wires an API whose connection and node dependencies never
// dial a real host, so handler tests stay offline and rootless.
func newCoverageAPI(reg *Registry, nodeRes NodeResolver) *API {
	return &API{
		registry:       reg,
		nodeResolver:   nodeRes,
		runnerResolver: directRunnerResolver{runner: unitRunner{}},
		cache:          NewProbeCache(),
	}
}

// TestNodePluginsProbeErrorAndSorting covers the probe-error detection, the
// order tie-breaker and the name tie-breaker of the plugin listing sort.
func TestNodePluginsProbeErrorAndSorting(t *testing.T) {
	reg := NewRegistry()
	for _, p := range []*unitPlugin{
		{meta: Meta{ID: "demo/first", Kind: Kind("demo"), Name: "first", Order: 1}},
		{meta: Meta{ID: "demo/zeta", Kind: Kind("demo"), Name: "zeta", Order: 2}},
		{meta: Meta{ID: "demo/alpha", Kind: Kind("demo"), Name: "alpha", Order: 2}},
		{
			meta: Meta{ID: "demo/broken", Kind: Kind("demo"), Name: "broken", Order: 3},
			probe: func(context.Context, Runner, HostFacts) (Detection, error) {
				return Detection{}, errors.New("probe boom")
			},
		},
	} {
		if err := reg.Register(p); err != nil {
			t.Fatalf("register %s: %v", p.meta.ID, err)
		}
	}

	api := newCoverageAPI(reg, staticNodeResolver{facts: HostFacts{NodeID: "n1", OSFamily: "linux"}})
	rec := httptest.NewRecorder()
	api.handleNodePlugins(rec, httptest.NewRequest(http.MethodGet, "/api/nodes/n1/plugins", nil), "n1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}

	var items []NodePluginItem
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("items = %+v, want the three detected plugins", items)
	}
	want := []string{"demo/first", "demo/alpha", "demo/zeta"}
	for i, id := range want {
		if items[i].ID != id {
			t.Fatalf("items[%d].ID = %q, want %q (full: %+v)", i, items[i].ID, id, items)
		}
	}
}

// TestNodeModulesProbeMissSortAndResolveError covers a cold-cache modules
// request (probe, probe error, cache fill), the module sort tie-breakers and
// the resolve failure response.
func TestNodeModulesProbeMissSortAndResolveError(t *testing.T) {
	reg := NewRegistry()
	for _, p := range []*unitPlugin{
		{meta: Meta{ID: "demo/first", Kind: Kind("demo"), Name: "first", Order: 1}},
		{meta: Meta{ID: "demo/zeta", Kind: Kind("demo"), Name: "zeta", Order: 2}},
		{meta: Meta{ID: "demo/alpha", Kind: Kind("demo"), Name: "alpha", Order: 2}},
		{
			meta: Meta{ID: "demo/broken", Kind: Kind("demo"), Name: "broken", Order: 3},
			probe: func(context.Context, Runner, HostFacts) (Detection, error) {
				return Detection{}, errors.New("module probe boom")
			},
		},
	} {
		if err := reg.Register(p); err != nil {
			t.Fatalf("register %s: %v", p.meta.ID, err)
		}
	}

	api := newCoverageAPI(reg, staticNodeResolver{facts: HostFacts{NodeID: "n1", OSFamily: "linux"}})
	rec := httptest.NewRecorder()
	api.handleNodeModules(rec, httptest.NewRequest(http.MethodGet, "/api/nodes/n1/modules", nil), "n1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}

	var modules []NodeModuleItem
	if err := json.Unmarshal(rec.Body.Bytes(), &modules); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(modules) != 4 {
		t.Fatalf("modules = %+v, want all four plugins", modules)
	}
	want := []string{"demo/first", "demo/alpha", "demo/zeta", "demo/broken"}
	for i, id := range want {
		if modules[i].ID != id {
			t.Fatalf("modules[%d].ID = %q, want %q (full: %+v)", i, modules[i].ID, id, modules)
		}
	}
	for _, m := range modules {
		if m.ID == "demo/broken" && (m.Status != "available" || !strings.Contains(m.Reason, "module probe boom")) {
			t.Fatalf("broken module = %+v, want available with the probe error", m)
		}
	}

	// A resolver failure must answer with the mapped status and message.
	badAPI := newCoverageAPI(reg, errorNodeResolver{err: errors.New("resolve boom")})
	rec = httptest.NewRecorder()
	badAPI.handleNodeModules(rec, httptest.NewRequest(http.MethodGet, "/api/nodes/n1/modules", nil), "n1")
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "resolve boom") {
		t.Fatalf("resolve failure = %d %q, want 502 with the error", rec.Code, rec.Body.String())
	}
}

// TestSettingsPagePutNilValuesAndReloadError covers an empty PUT body (nil
// values defaulted to an empty map) and the reload failure that follows a
// successful save when the backing table disappears.
func TestSettingsPagePutNilValuesAndReloadError(t *testing.T) {
	reg := NewRegistry()
	if err := reg.Register(&settingsOnlyPlugin{
		unitPlugin: unitPlugin{meta: Meta{ID: "demo/empty", Kind: "demo", Name: "empty"}},
		page:       SettingsPage{ID: "demo/empty"},
	}); err != nil {
		t.Fatalf("register: %v", err)
	}

	store, err := NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	api := &API{registry: reg, settingsStore: store, cache: NewProbeCache()}

	// Saving no values only begins and commits a transaction, so dropping the
	// table lets the save succeed and the reload fail.
	if _, err := store.db.Exec("DROP TABLE global_settings"); err != nil {
		t.Fatalf("drop table: %v", err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/settings/pages/demo/empty", bytes.NewReader([]byte(`{}`)))
	api.handleSettingsPageRoutes(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "failed to reload settings") {
		t.Fatalf("body = %q, want the reload failure", rec.Body.String())
	}
}

// TestEnsureCollectionsWithNoRequirements covers the early return when a
// detected plugin needs no Galaxy collections at all.
func TestEnsureCollectionsWithNoRequirements(t *testing.T) {
	mgr := collections.New(t.TempDir())
	ensureCollectionsWith(mgr, &unitPlugin{meta: Meta{ID: "demo/none", Kind: "demo"}}, Detection{Detected: true}, HostFacts{OSFamily: "linux"})
}

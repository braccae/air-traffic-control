package plugin_test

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
	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/upsapi"
	"air-traffic-control/backend/plugins/system/service"
	"air-traffic-control/backend/plugins/system/ups"
)

// upsCommandRunner answers the NUT client commands system/ups issues.
type upsCommandRunner struct{}

func (upsCommandRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	switch {
	case strings.HasPrefix(cmd, "upsc -l"):
		return "myups\n", nil
	case strings.HasPrefix(cmd, "upsc myups"):
		return strings.Join([]string{
			"device.mfr: ACME",
			"device.model: PowerBox 1500",
			"ups.status: OL CHRG",
			"battery.charge: 97",
			"battery.runtime: 3600",
			"ups.load: 12",
		}, "\n"), nil
	}
	return "", nil
}

// serviceCommandRunner answers the systemd listing commands system/service
// issues: one failed system unit, no unit files and no reachable user manager.
type serviceCommandRunner struct{}

func (serviceCommandRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	switch {
	case strings.Contains(cmd, "--user") && strings.Contains(cmd, "list-units"):
		return "", errors.New("Failed to connect to bus")
	case strings.Contains(cmd, "list-units"):
		return `[{"unit":"nginx.service","load":"loaded","active":"failed","sub":"failed","description":"A high performance web server"}]`, nil
	case strings.Contains(cmd, "list-unit-files"):
		return `[]`, nil
	}
	return "", nil
}

func newSectionCacheStore(t *testing.T) *hostcache.Store {
	t.Helper()
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func newSectionCacheAPI(t *testing.T, reg *plugin.Registry, nodeRes plugin.NodeResolver, runner plugin.Runner, store *hostcache.Store) *plugin.API {
	t.Helper()
	settings, err := plugin.NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore: %v", err)
	}
	t.Cleanup(func() { _ = settings.Close() })
	return plugin.NewAPI(plugin.APIOptions{
		Registry:       reg,
		NodeResolver:   nodeRes,
		RunnerResolver: &staticRunnerResolver{runner: runner},
		SettingsStore:  settings,
		Store:          store,
	})
}

func seedSectionHost(t *testing.T, store *hostcache.Store, hostID string) {
	t.Helper()
	if err := store.UpsertHost(hostcache.NodeRecord{
		ID:      hostID,
		Name:    hostID,
		IP:      "127.0.0.1",
		SSHUser: "core",
	}); err != nil {
		t.Fatalf("UpsertHost(%s): %v", hostID, err)
	}
}

func hostSectionCount(t *testing.T, store *hostcache.Store) int {
	t.Helper()
	var n int
	if err := store.SQLDB().QueryRow(`SELECT COUNT(*) FROM host_section_cache`).Scan(&n); err != nil {
		t.Fatalf("count host_section_cache rows: %v", err)
	}
	return n
}

func getPluginRead(t *testing.T, api *plugin.API, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	newHandlerMux(t, api).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestAPI_PluginReadCachesUPSSection(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-ups-1"
	seedSectionHost(t, store, hostID)

	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, ups.New())
	api := newSectionCacheAPI(t, reg, plugin.NewStoreNodeResolver(store), upsCommandRunner{}, store)

	if rec := getPluginRead(t, api, "/api/nodes/"+hostID+"/plugins/system/ups"); rec.Code != http.StatusOK {
		t.Fatalf("UPS read = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	entry, ok, err := store.GetHostSection(hostID, "ups")
	if err != nil {
		t.Fatalf("GetHostSection: %v", err)
	}
	if !ok {
		t.Fatal("ups section was not cached after a successful read")
	}
	var state ups.State
	if err := json.Unmarshal(entry.DataJSON, &state); err != nil {
		t.Fatalf("decode cached ups section: %v", err)
	}
	if len(state.Devices) != 1 {
		t.Fatalf("cached devices = %d, want 1: %s", len(state.Devices), entry.DataJSON)
	}
	device := state.Devices[0]
	if device.Name != "myups" || device.BatteryCharge != 97 || device.BatteryRuntime != 3600 || device.Load != 12 {
		t.Fatalf("unexpected cached device: %+v", device)
	}
}

func TestAPI_PluginReadCachedUPSSectionReachesUpsAPI(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-ups-2"
	seedSectionHost(t, store, hostID)

	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, ups.New())
	api := newSectionCacheAPI(t, reg, plugin.NewStoreNodeResolver(store), upsCommandRunner{}, store)
	if rec := getPluginRead(t, api, "/api/nodes/"+hostID+"/plugins/system/ups"); rec.Code != http.StatusOK {
		t.Fatalf("UPS read = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	upsAPI, err := upsapi.NewAPI(upsapi.Options{Store: store})
	if err != nil {
		t.Fatalf("upsapi.NewAPI: %v", err)
	}
	mux := http.NewServeMux()
	upsAPI.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/ups", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ups = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Success bool          `json:"success"`
		Hosts   []upsapi.Host `json:"hosts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode /api/ups response: %v", err)
	}
	if !payload.Success || len(payload.Hosts) != 1 {
		t.Fatalf("GET /api/ups hosts = %+v, want exactly the cached host", payload.Hosts)
	}
	host := payload.Hosts[0]
	if host.HostID != hostID || len(host.Devices) != 1 || host.Devices[0].Name != "myups" {
		t.Fatalf("unexpected /api/ups host: %+v", host)
	}
	if host.Devices[0].BatteryCharge != 97 {
		t.Fatalf("battery charge = %v, want 97", host.Devices[0].BatteryCharge)
	}
}

func TestAPI_PluginReadCachesServiceSection(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-service-1"
	seedSectionHost(t, store, hostID)

	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, service.New())
	api := newSectionCacheAPI(t, reg, plugin.NewStoreNodeResolver(store), serviceCommandRunner{}, store)

	if rec := getPluginRead(t, api, "/api/nodes/"+hostID+"/plugins/system/service"); rec.Code != http.StatusOK {
		t.Fatalf("service read = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	entry, ok, err := store.GetHostSection(hostID, "service")
	if err != nil {
		t.Fatalf("GetHostSection: %v", err)
	}
	if !ok {
		t.Fatal("service section was not cached after a successful read")
	}
	var payload service.ServiceReadPayload
	if err := json.Unmarshal(entry.DataJSON, &payload); err != nil {
		t.Fatalf("decode cached service section: %v", err)
	}
	if payload.Manager != "systemd" {
		t.Fatalf("cached manager = %q, want systemd: %s", payload.Manager, entry.DataJSON)
	}
	if len(payload.Services) != 1 {
		t.Fatalf("cached services = %d, want 1: %s", len(payload.Services), entry.DataJSON)
	}
	unit := payload.Services[0]
	if unit.Unit != "nginx.service" || unit.Active != "failed" || unit.Sub != "failed" || unit.Scope != "system" {
		t.Fatalf("unexpected cached unit: %+v", unit)
	}
}

func TestAPI_PluginReadServiceWithoutStoreDoesNotPanic(t *testing.T) {
	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, service.New())
	api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(), serviceCommandRunner{}, nil)

	rec := getPluginRead(t, api, "/api/nodes/node-test-1/plugins/system/service")
	if rec.Code != http.StatusOK {
		t.Fatalf("service read without a store = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var payload service.ServiceReadPayload
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode service read response: %v", err)
	}
	if len(payload.Services) != 1 || payload.Services[0].Unit != "nginx.service" {
		t.Fatalf("unexpected service read response: %s", rec.Body.String())
	}
}

func TestAPI_PluginReadDoesNotCacheUnmappedPlugin(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-ups-3"
	seedSectionHost(t, store, hostID)

	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, &fakeReaderPlugin{
		fakePlugin: fakePlugin{meta: plugin.Meta{ID: "demo/plain-read", Kind: "demo", Name: "plain-read"}},
	})
	api := newSectionCacheAPI(t, reg, plugin.NewStoreNodeResolver(store), upsCommandRunner{}, store)

	if rec := getPluginRead(t, api, "/api/nodes/"+hostID+"/plugins/demo/plain-read"); rec.Code != http.StatusOK {
		t.Fatalf("plain read = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if n := hostSectionCount(t, store); n != 0 {
		t.Fatalf("host_section_cache rows = %d, want 0 for an unmapped plugin", n)
	}
}

func TestAPI_PluginReadErrorDoesNotCache(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-ups-4"
	seedSectionHost(t, store, hostID)

	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, &fakeReaderPlugin{
		fakePlugin: fakePlugin{meta: plugin.Meta{ID: "system/ups", Kind: "system", Name: "ups"}},
		readFn: func(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
			return nil, errors.New("read boom")
		},
	})
	api := newSectionCacheAPI(t, reg, plugin.NewStoreNodeResolver(store), upsCommandRunner{}, store)

	if rec := getPluginRead(t, api, "/api/nodes/"+hostID+"/plugins/system/ups"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("failing UPS read = %d, want 500", rec.Code)
	}
	if n := hostSectionCount(t, store); n != 0 {
		t.Fatalf("host_section_cache rows = %d, want 0 after a failed read", n)
	}
}

func TestAPI_PluginReadWithoutStoreDoesNotPanic(t *testing.T) {
	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, ups.New())
	api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(), upsCommandRunner{}, nil)

	rec := getPluginRead(t, api, "/api/nodes/node-test-1/plugins/system/ups")
	if rec.Code != http.StatusOK {
		t.Fatalf("UPS read without a store = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var state ups.State
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
		t.Fatalf("decode UPS read response: %v", err)
	}
	if len(state.Devices) != 1 || state.Devices[0].Name != "myups" {
		t.Fatalf("unexpected UPS read response: %s", rec.Body.String())
	}
}

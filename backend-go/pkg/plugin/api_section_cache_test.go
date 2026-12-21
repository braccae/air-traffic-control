package plugin_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hardwareapi"
	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/upsapi"
	"air-traffic-control/backend/plugins/network/dhcpdns"
	"air-traffic-control/backend/plugins/system/clock"
	"air-traffic-control/backend/plugins/system/hardware"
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

// hardwareCommandRunner answers the batched system/hardware read with fixed
// fixture text; the ===HW_*=== sentinels are the plugin's wire protocol.
type hardwareCommandRunner struct{}

func (hardwareCommandRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	if strings.HasPrefix(cmd, "command -v") {
		return "/usr/bin/lscpu\n/usr/bin/lsblk\n", nil
	}
	if strings.HasPrefix(cmd, "lscpu") {
		return strings.Join([]string{
			"Architecture:            x86_64",
			"CPU(s):                  4",
			"Model name:              Test CPU",
			"===HW_MEMORY===",
			"MemTotal:       2048000 kB",
			"===HW_PCI===",
			`00:02.0 "VGA compatible controller [0300]" "Test Vendor [1234]" "Test GPU [5678]"`,
			"===HW_GPU===",
			"===HW_DISKS===",
			`NAME="sda" TYPE="disk" SIZE="10G" MODEL="Test Disk" SERIAL="S1" ROTA="0" TRAN="sata"`,
			"===HW_DMI===",
			"Test Inc.",
			"Test Model",
			"SN123",
		}, "\n"), nil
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

// newSectionWriterPlugin registers a fake "system/ups" reader and counts its
// reads, so a test can tell a refresh from a freshness-gate skip.
func newSectionWriterPlugin(t *testing.T, reg *plugin.Registry, reads *atomic.Int64, readFn func(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error)) {
	t.Helper()
	mustRegisterPlugin(t, reg, &fakeReaderPlugin{
		fakePlugin: fakePlugin{meta: plugin.Meta{ID: "system/ups", Kind: plugin.KindSystem, Name: "ups"}},
		readFn: func(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
			reads.Add(1)
			return readFn(ctx, r, h)
		},
	})
}

func sectionHostFacts(hostID string) plugin.HostFacts {
	return plugin.HostFacts{NodeID: hostID, OSFamily: "linux", HostRoute: "127.0.0.1"}
}

func TestAPI_CacheSectionReadStoresAbsentSection(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-refresh-1"
	seedSectionHost(t, store, hostID)

	var reads atomic.Int64
	reg := plugin.NewRegistry()
	newSectionWriterPlugin(t, reg, &reads, func(context.Context, plugin.Runner, plugin.HostFacts) (any, error) {
		return map[string]string{"state": "fresh"}, nil
	})
	api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(), upsCommandRunner{}, store)

	stored, err := api.CacheSectionRead(context.Background(), sectionHostFacts(hostID), upsCommandRunner{}, "system/ups")
	if err != nil {
		t.Fatalf("CacheSectionRead: %v", err)
	}
	if !stored {
		t.Fatal("CacheSectionRead = false, want true for an absent section")
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("reads = %d, want 1", got)
	}

	entry, ok, err := store.GetHostSection(hostID, "ups")
	if err != nil {
		t.Fatalf("GetHostSection: %v", err)
	}
	if !ok {
		t.Fatal("ups section was not cached under the canonical host ID")
	}
	var payload map[string]string
	if err := json.Unmarshal(entry.DataJSON, &payload); err != nil {
		t.Fatalf("decode cached ups section: %v", err)
	}
	if payload["state"] != "fresh" {
		t.Fatalf("cached payload = %s, want state fresh", entry.DataJSON)
	}
}

// TestAPI_CacheSectionReadStoresHardwareSection pins the fix for the always
// empty /api/hardware view: system/hardware is a section writer, so the
// background sweep must cache its payload where hardwareapi reads it.
func TestAPI_CacheSectionReadStoresHardwareSection(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-hardware-1"
	seedSectionHost(t, store, hostID)

	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, hardware.New())
	api := newSectionCacheAPI(t, reg, plugin.NewStoreNodeResolver(store), hardwareCommandRunner{}, store)

	stored, err := api.CacheSectionRead(context.Background(), sectionHostFacts(hostID), hardwareCommandRunner{}, hardware.PluginID)
	if err != nil {
		t.Fatalf("CacheSectionRead: %v", err)
	}
	if !stored {
		t.Fatal("CacheSectionRead = false, want true for the hardware section")
	}
	if _, ok, err := store.GetHostSection(hostID, "hardware"); err != nil || !ok {
		t.Fatalf("hardware section not cached: ok=%v err=%v", ok, err)
	}

	hwAPI, err := hardwareapi.NewAPI(hardwareapi.Options{Store: store})
	if err != nil {
		t.Fatalf("hardwareapi.NewAPI: %v", err)
	}
	snapshot, err := hwAPI.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(snapshot.Hosts) != 1 || snapshot.Hosts[0].HostID != hostID {
		t.Fatalf("hardware hosts = %+v, want exactly the cached host", snapshot.Hosts)
	}
	if cpu := snapshot.Hosts[0].Components.CPU; len(cpu) != 1 || cpu[0].Name != "Test CPU" {
		t.Fatalf("cpu components = %+v", cpu)
	}
	if snapshot.Summary.Components == 0 {
		t.Fatal("summary counted no components")
	}
}

func TestAPI_CacheSectionReadSkipsFreshSection(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-refresh-2"
	seedSectionHost(t, store, hostID)
	if err := store.UpsertHostSection(hostID, "ups", json.RawMessage(`{"state":"cached"}`)); err != nil {
		t.Fatalf("UpsertHostSection: %v", err)
	}

	var reads atomic.Int64
	reg := plugin.NewRegistry()
	newSectionWriterPlugin(t, reg, &reads, func(context.Context, plugin.Runner, plugin.HostFacts) (any, error) {
		return map[string]string{"state": "fresh"}, nil
	})
	api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(), upsCommandRunner{}, store)

	stored, err := api.CacheSectionRead(context.Background(), sectionHostFacts(hostID), upsCommandRunner{}, "system/ups")
	if err != nil {
		t.Fatalf("CacheSectionRead: %v", err)
	}
	if stored {
		t.Fatal("CacheSectionRead = true, want false for a just-written section")
	}
	if got := reads.Load(); got != 0 {
		t.Fatalf("reads = %d, want 0 inside the freshness window", got)
	}

	entry, ok, err := store.GetHostSection(hostID, "ups")
	if err != nil || !ok {
		t.Fatalf("GetHostSection: ok=%v err=%v", ok, err)
	}
	if string(entry.DataJSON) != `{"state":"cached"}` {
		t.Fatalf("fresh section was overwritten: %s", entry.DataJSON)
	}
}

func TestAPI_CacheSectionReadIgnoresUnmappedPlugin(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-refresh-3"
	seedSectionHost(t, store, hostID)

	var reads atomic.Int64
	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, &fakeReaderPlugin{
		fakePlugin: fakePlugin{meta: plugin.Meta{ID: "demo/plain-read", Kind: "demo", Name: "plain-read"}},
		readFn: func(context.Context, plugin.Runner, plugin.HostFacts) (any, error) {
			reads.Add(1)
			return map[string]string{"state": "unexpected"}, nil
		},
	})
	api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(), upsCommandRunner{}, store)

	stored, err := api.CacheSectionRead(context.Background(), sectionHostFacts(hostID), upsCommandRunner{}, "demo/plain-read")
	if err != nil {
		t.Fatalf("CacheSectionRead: %v", err)
	}
	if stored {
		t.Fatal("CacheSectionRead = true for a plugin that is not a section writer")
	}
	if got := reads.Load(); got != 0 {
		t.Fatalf("reads = %d, want 0 for a plugin that is not a section writer", got)
	}
	if n := hostSectionCount(t, store); n != 0 {
		t.Fatalf("host_section_cache rows = %d, want 0", n)
	}
}

func TestAPI_CacheSectionReadErrorWritesNothing(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-refresh-4"
	seedSectionHost(t, store, hostID)

	var reads atomic.Int64
	reg := plugin.NewRegistry()
	newSectionWriterPlugin(t, reg, &reads, func(context.Context, plugin.Runner, plugin.HostFacts) (any, error) {
		return map[string]string{"state": "partial"}, errors.New("read boom")
	})
	api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(), upsCommandRunner{}, store)

	stored, err := api.CacheSectionRead(context.Background(), sectionHostFacts(hostID), upsCommandRunner{}, "system/ups")
	if stored {
		t.Fatal("CacheSectionRead = true after a read error")
	}
	if err == nil || !strings.Contains(err.Error(), "read boom") {
		t.Fatalf("CacheSectionRead error = %v, want read boom", err)
	}
	if n := hostSectionCount(t, store); n != 0 {
		t.Fatalf("host_section_cache rows = %d, want 0 after a failed read", n)
	}
}

func TestAPI_CacheSectionReadNilStoreIsNoOp(t *testing.T) {
	var reads atomic.Int64
	reg := plugin.NewRegistry()
	newSectionWriterPlugin(t, reg, &reads, func(context.Context, plugin.Runner, plugin.HostFacts) (any, error) {
		return map[string]string{"state": "fresh"}, nil
	})
	api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(), upsCommandRunner{}, nil)

	stored, err := api.CacheSectionRead(context.Background(), sectionHostFacts("host-refresh-5"), upsCommandRunner{}, "system/ups")
	if err != nil {
		t.Fatalf("CacheSectionRead: %v", err)
	}
	if stored {
		t.Fatal("CacheSectionRead = true without a store")
	}
	if got := reads.Load(); got != 0 {
		t.Fatalf("reads = %d, want 0 without a store", got)
	}
}

func TestAPI_CacheSectionReadDerivesTimeoutFromCallerContext(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-refresh-6"
	seedSectionHost(t, store, hostID)

	var reads atomic.Int64
	reg := plugin.NewRegistry()
	newSectionWriterPlugin(t, reg, &reads, func(ctx context.Context, _ plugin.Runner, _ plugin.HostFacts) (any, error) {
		// Block until the context that CacheSectionRead derived from the
		// caller is done; with the 30s cap this test would hang, so a short
		// caller deadline proves the derivation.
		<-ctx.Done()
		return nil, ctx.Err()
	})
	api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(), upsCommandRunner{}, store)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	stored, err := api.CacheSectionRead(ctx, sectionHostFacts(hostID), upsCommandRunner{}, "system/ups")
	if stored {
		t.Fatal("CacheSectionRead = true after a context deadline")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("CacheSectionRead error = %v, want context.DeadlineExceeded", err)
	}
	if n := hostSectionCount(t, store); n != 0 {
		t.Fatalf("host_section_cache rows = %d, want 0 after a timed-out read", n)
	}
}

func TestAPI_CacheSectionReadUnknownPluginIsNoOp(t *testing.T) {
	store := newSectionCacheStore(t)
	api := newSectionCacheAPI(t, plugin.NewRegistry(), newMemoryNodeResolver(), upsCommandRunner{}, store)

	stored, err := api.CacheSectionRead(context.Background(), sectionHostFacts("host-refresh-7"), upsCommandRunner{}, "system/ups")
	if err != nil {
		t.Fatalf("CacheSectionRead: %v", err)
	}
	if stored {
		t.Fatal("CacheSectionRead = true for a plugin the registry does not know")
	}
	if n := hostSectionCount(t, store); n != 0 {
		t.Fatalf("host_section_cache rows = %d, want 0", n)
	}
}

func TestAPI_CacheSectionReadNonReaderIsNoOp(t *testing.T) {
	store := newSectionCacheStore(t)
	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, &fakePlugin{meta: plugin.Meta{ID: "system/ups", Kind: plugin.KindSystem, Name: "ups"}})
	api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(), upsCommandRunner{}, store)

	stored, err := api.CacheSectionRead(context.Background(), sectionHostFacts("host-refresh-8"), upsCommandRunner{}, "system/ups")
	if err != nil {
		t.Fatalf("CacheSectionRead: %v", err)
	}
	if stored {
		t.Fatal("CacheSectionRead = true for a plugin that does not implement Reader")
	}
	if n := hostSectionCount(t, store); n != 0 {
		t.Fatalf("host_section_cache rows = %d, want 0", n)
	}
}

func TestAPI_CacheSectionReadStoreLookupError(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-refresh-9"
	seedSectionHost(t, store, hostID)
	if _, err := store.SQLDB().Exec(`DROP TABLE host_section_cache`); err != nil {
		t.Fatalf("drop host_section_cache: %v", err)
	}

	var reads atomic.Int64
	reg := plugin.NewRegistry()
	newSectionWriterPlugin(t, reg, &reads, func(context.Context, plugin.Runner, plugin.HostFacts) (any, error) {
		return map[string]string{"state": "fresh"}, nil
	})
	api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(), upsCommandRunner{}, store)

	stored, err := api.CacheSectionRead(context.Background(), sectionHostFacts(hostID), upsCommandRunner{}, "system/ups")
	if stored {
		t.Fatal("CacheSectionRead = true after a section store lookup error")
	}
	if err == nil {
		t.Fatal("CacheSectionRead error = nil, want the store lookup error")
	}
	if got := reads.Load(); got != 0 {
		t.Fatalf("reads = %d, want 0 when the cache lookup fails", got)
	}
}

func TestAPI_CacheSectionReadMarshalErrorReportsStored(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-refresh-10"
	seedSectionHost(t, store, hostID)

	var reads atomic.Int64
	reg := plugin.NewRegistry()
	newSectionWriterPlugin(t, reg, &reads, func(context.Context, plugin.Runner, plugin.HostFacts) (any, error) {
		return make(chan int), nil // json.Marshal cannot encode a channel
	})
	api := newSectionCacheAPI(t, reg, newMemoryNodeResolver(), upsCommandRunner{}, store)

	stored, err := api.CacheSectionRead(context.Background(), sectionHostFacts(hostID), upsCommandRunner{}, "system/ups")
	if !stored {
		t.Fatal("CacheSectionRead = false, want true: the read succeeded and only the write failed")
	}
	if err == nil || !strings.Contains(err.Error(), "marshal") {
		t.Fatalf("CacheSectionRead error = %v, want a marshal error", err)
	}
	if n := hostSectionCount(t, store); n != 0 {
		t.Fatalf("host_section_cache rows = %d, want 0 after a marshal failure", n)
	}
}

// clockCommandRunner answers the system/clock read: timedatectl reports NTP
// enabled but unsynchronized, chronyc is the detected client, and date supplies
// the local time.
func clockCommandRunner() *fakeRunner {
	return &fakeRunner{cmdHandler: func(cmd string) (string, error) {
		switch {
		case cmd == "timedatectl show":
			return strings.Join([]string{
				"Timezone=UTC",
				"NTP=yes",
				"NTPSynchronized=no",
				"LocalRTC=no",
			}, "\n"), nil
		case strings.HasPrefix(cmd, "command -v chronyc"):
			return "/usr/bin/chronyc\n", nil
		case strings.HasPrefix(cmd, "date "):
			return "2026-12-21T03:00:00+0000\n", nil
		}
		return "", nil
	}}
}

// TestAPI_PluginReadCachesClockSection pins system/clock as a section writer:
// a successful read is cached under the canonical host ID as the "clock"
// section the clock alert rule reads.
func TestAPI_PluginReadCachesClockSection(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-clock-1"
	seedSectionHost(t, store, hostID)

	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, clock.New())
	api := newSectionCacheAPI(t, reg, plugin.NewStoreNodeResolver(store), clockCommandRunner(), store)

	if rec := getPluginRead(t, api, "/api/nodes/"+hostID+"/plugins/system/clock"); rec.Code != http.StatusOK {
		t.Fatalf("clock read = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	entry, ok, err := store.GetHostSection(hostID, "clock")
	if err != nil {
		t.Fatalf("GetHostSection: %v", err)
	}
	if !ok {
		t.Fatal("clock section was not cached after a successful read")
	}
	var state clock.ClockState
	if err := json.Unmarshal(entry.DataJSON, &state); err != nil {
		t.Fatalf("decode cached clock section: %v", err)
	}
	if !state.NTPEnabled || state.NTPSynchronized || state.NTPClient != "chrony" || state.Source != "timedatectl" {
		t.Fatalf("unexpected cached clock state: %+v", state)
	}
}

// TestAPI_CacheSectionReadStoresDHCPDNSLeases pins network/dhcpdns as a section
// writer: the lease payload is cached under "dhcpdns" for IPAM, and a failing
// read stores nothing.
func TestAPI_CacheSectionReadStoresDHCPDNSLeases(t *testing.T) {
	store := newSectionCacheStore(t)
	const hostID = "host-dhcpdns-1"
	seedSectionHost(t, store, hostID)

	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, dhcpdns.New())
	leaseRunner := &fakeRunner{
		cmdHandler: func(cmd string) (string, error) {
			if strings.HasPrefix(cmd, "cat --") {
				return "9999999999 aa:bb:cc:dd:ee:ff 192.168.1.50 printer *\n", nil
			}
			return "", nil
		},
	}
	api := newSectionCacheAPI(t, reg, plugin.NewStoreNodeResolver(store), leaseRunner, store)

	stored, err := api.CacheSectionRead(context.Background(), sectionHostFacts(hostID), leaseRunner, dhcpdns.PluginID)
	if err != nil {
		t.Fatalf("CacheSectionRead: %v", err)
	}
	if !stored {
		t.Fatal("CacheSectionRead = false, want true for the dhcpdns section")
	}
	entry, ok, err := store.GetHostSection(hostID, "dhcpdns")
	if err != nil || !ok {
		t.Fatalf("GetHostSection: ok=%v err=%v", ok, err)
	}
	if !strings.Contains(string(entry.DataJSON), "192.168.1.50") {
		t.Fatalf("cached dhcpdns section has no lease IP: %s", entry.DataJSON)
	}

	// A failing runner makes Read fail, so nothing is cached.
	failStore := newSectionCacheStore(t)
	const failHostID = "host-dhcpdns-2"
	seedSectionHost(t, failStore, failHostID)
	failRunner := &fakeRunner{
		cmdHandler: func(string) (string, error) { return "", errors.New("cat boom") },
	}
	failAPI := newSectionCacheAPI(t, reg, plugin.NewStoreNodeResolver(failStore), failRunner, failStore)

	stored, err = failAPI.CacheSectionRead(context.Background(), sectionHostFacts(failHostID), failRunner, dhcpdns.PluginID)
	if stored {
		t.Fatal("CacheSectionRead = true after a failed DHCP/DNS read")
	}
	if err == nil || !strings.Contains(err.Error(), "cat boom") {
		t.Fatalf("CacheSectionRead error = %v, want the runner failure", err)
	}
	if n := hostSectionCount(t, failStore); n != 0 {
		t.Fatalf("host_section_cache rows = %d, want 0 after a failed read", n)
	}
}

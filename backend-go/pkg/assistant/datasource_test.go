package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/plugin"
)

const maskedSecret = "•••••••• (masked)"

// newDatasourceStore opens a throwaway SQLite host cache in a temp dir.
func newDatasourceStore(t *testing.T) *hostcache.Store {
	t.Helper()
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("open host cache: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func mustDatasource(t *testing.T, store *hostcache.Store) *CacheDataSource {
	t.Helper()
	ds, err := NewCacheDataSource(CacheDataSourceOptions{Store: store})
	if err != nil {
		t.Fatalf("NewCacheDataSource: %v", err)
	}
	return ds
}

func expectNoError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func expectError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want it to contain %q", err, want)
	}
}

func alphaRecord() hostcache.NodeRecord {
	return hostcache.NodeRecord{
		ID: "h-1", Name: "Alpha Node", ShortName: "alpha", Group: "prod",
		IP: "192.168.1.10", TailscaleIP: "100.1.2.3", TailscaleHost: "alpha.tail.ts.net", Status: "online",
	}
}

func betaRecord() hostcache.NodeRecord {
	return hostcache.NodeRecord{
		ID: "h-2", Name: "Beta", ShortName: "beta", Group: "stage",
		IP: "10.0.0.2", TailscaleIP: "100.9.9.9", TailscaleHost: "beta.tail.ts.net", Status: "offline",
	}
}

func seedHost(t *testing.T, store *hostcache.Store, rec hostcache.NodeRecord) {
	t.Helper()
	if err := store.UpsertHost(rec); err != nil {
		t.Fatalf("upsert host %q: %v", rec.ID, err)
	}
}

// nodeJSONFor builds a full node_json blob (all record fields plus extras), as
// the TS coordinator writes it, so the store can round-trip the record.
func nodeJSONFor(t *testing.T, rec hostcache.NodeRecord, extra map[string]any) json.RawMessage {
	t.Helper()
	node := map[string]any{
		"id": rec.ID, "name": rec.Name, "shortName": rec.ShortName, "group": rec.Group,
		"ip": rec.IP, "port": 22, "sshUser": "core",
		"tailscaleIp": rec.TailscaleIP, "tailscaleHost": rec.TailscaleHost, "status": rec.Status,
	}
	for key, value := range extra {
		node[key] = value
	}
	blob, err := json.Marshal(node)
	if err != nil {
		t.Fatalf("marshal node json: %v", err)
	}
	return blob
}

func TestNewCacheDataSource(t *testing.T) {
	store := newDatasourceStore(t)
	if _, err := NewCacheDataSource(CacheDataSourceOptions{}); err == nil ||
		!strings.Contains(err.Error(), "requires a host cache store") {
		t.Fatalf("nil store error = %v", err)
	}
	for _, tc := range []struct{ timeout, want time.Duration }{
		{0, 15 * time.Second}, {-time.Second, 15 * time.Second}, {42 * time.Millisecond, 42 * time.Millisecond},
	} {
		ds, err := NewCacheDataSource(CacheDataSourceOptions{Store: store, Timeout: tc.timeout})
		expectNoError(t, err)
		if ds.timeout != tc.want || ds.store != store {
			t.Errorf("timeout = %v (store wired %v), want %v", ds.timeout, ds.store == store, tc.want)
		}
	}
}

func TestListHosts(t *testing.T) {
	ctx := context.Background()
	store := newDatasourceStore(t)
	ds := mustDatasource(t, store)
	empty, err := ds.ListHosts(ctx)
	expectNoError(t, err)
	if empty == nil || len(empty) != 0 {
		t.Fatalf("empty inventory = %#v, want non-nil empty slice", empty)
	}
	alpha := alphaRecord()
	alpha.NodeJSON = nodeJSONFor(t, alpha, map[string]any{
		"osDescription": "Fedora 40", "nodeType": "container_host", "tags": []any{"web", "db"},
	})
	seedHost(t, store, alpha)
	seedHost(t, store, betaRecord())
	got, err := ds.ListHosts(ctx)
	expectNoError(t, err)
	want := []HostSummary{
		{ID: "h-1", Name: "Alpha Node", ShortName: "alpha", Status: "online", Group: "prod",
			IP: "192.168.1.10", TailscaleIP: "100.1.2.3", TailscaleHost: "alpha.tail.ts.net",
			OS: "Fedora 40", NodeType: "container_host", Tags: []string{"web", "db"}},
		{ID: "h-2", Name: "Beta", ShortName: "beta", Status: "offline", Group: "stage",
			IP: "10.0.0.2", TailscaleIP: "100.9.9.9", TailscaleHost: "beta.tail.ts.net"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ListHosts = %#v, want %#v", got, want)
	}
	bad := newDatasourceStore(t)
	expectNoError(t, bad.UpsertHost(hostcache.NodeRecord{ID: "bad", NodeJSON: json.RawMessage(`{"id": 5}`)}))
	_, err = mustDatasource(t, bad).ListHosts(ctx)
	expectError(t, err, "read host inventory")
	closed := newDatasourceStore(t)
	closedDS := mustDatasource(t, closed)
	expectNoError(t, closed.Close())
	_, err = closedDS.ListHosts(ctx)
	expectError(t, err, "read host inventory")
}

func TestGetHost(t *testing.T) {
	ctx := context.Background()
	store := newDatasourceStore(t)
	ds := mustDatasource(t, store)
	alpha := alphaRecord()
	alpha.NodeJSON = nodeJSONFor(t, alpha, map[string]any{
		"osDescription": "Fedora 40", "vaultSecretId": "vault-embedded", "api_token": "tok-123",
	})
	seedHost(t, store, alpha)
	seedHost(t, store, betaRecord())
	for _, query := range []string{
		"h-1", "Alpha Node", "alpha", "alpha.tail.ts.net", "100.1.2.3", "192.168.1.10", "  ALPHA.TAIL.TS.NET  ",
	} {
		got, err := ds.GetHost(ctx, query)
		expectNoError(t, err)
		if got.(map[string]any)["id"] != "h-1" {
			t.Errorf("GetHost(%q) = %#v, want host h-1", query, got)
		}
	}
	got, err := ds.GetHost(ctx, "alpha")
	expectNoError(t, err)
	detail := got.(map[string]any)
	if detail["id"] != "h-1" || detail["name"] != "Alpha Node" || detail["status"] != "online" ||
		detail["osDescription"] != "Fedora 40" {
		t.Errorf("detail fields = %#v", detail)
	}
	if detail["credentialReference"] != maskedSecret || detail["vaultSecretId"] != maskedSecret ||
		detail["api_token"] != maskedSecret {
		t.Errorf("secret fields not masked: %#v", detail)
	}
	beta, err := ds.GetHost(ctx, "beta")
	expectNoError(t, err)
	if _, ok := beta.(map[string]any)["credentialReference"]; ok {
		t.Errorf("credentialReference set without a vault secret: %#v", beta)
	}
	_, err = ds.GetHost(ctx, "ghost")
	expectError(t, err, `host "ghost" was not found; known hosts: Alpha Node, Beta`)
	_, err = ds.GetHost(ctx, "   ")
	expectError(t, err, "host is required")
	_, err = mustDatasource(t, newDatasourceStore(t)).GetHost(ctx, "alpha")
	expectError(t, err, "host inventory is empty")
	bad := newDatasourceStore(t)
	expectNoError(t, bad.UpsertHost(hostcache.NodeRecord{ID: "bad", NodeJSON: json.RawMessage(`{"id": 5}`)}))
	_, err = mustDatasource(t, bad).GetHost(ctx, "bad")
	expectError(t, err, "read host inventory")
	hosts := make([]hostcache.NodeRecord, 22)
	for i := range hosts {
		hosts[i] = hostcache.NodeRecord{ID: fmt.Sprintf("n-%02d", i), Name: fmt.Sprintf("node-%02d", i)}
	}
	big := newDatasourceStore(t)
	expectNoError(t, big.UpsertHosts(hosts))
	_, err = mustDatasource(t, big).GetHost(ctx, "missing")
	expectError(t, err, "node-19")
	if msg := err.Error(); !strings.Contains(msg, "…") || strings.Contains(msg, "node-20") {
		t.Errorf("error = %v, want the known-host list truncated at 20", msg)
	}
}

func TestGetHostNullNodeJSONRow(t *testing.T) {
	ctx := context.Background()
	store := newDatasourceStore(t)
	ds := mustDatasource(t, store)
	// A persisted node_json of JSON null is a row whose id/name only live in
	// the blob, so GetAllHosts reads it back with empty fields and findHost
	// cannot address it. GetHost must still fail cleanly instead of panicking
	// on the nil detail map.
	seedHost(t, store, hostcache.NodeRecord{ID: "null-node", Name: "Null Node", NodeJSON: json.RawMessage(`null`)})
	if _, err := ds.GetHost(ctx, "null-node"); err == nil {
		t.Fatal("GetHost on a null node_json row = nil error, want host not found")
	}
}

func TestNodeDetail(t *testing.T) {
	// JSON null decodes into a nil map, and GetHost assigns id/name/status into
	// the result, so nodeDetail must never return nil.
	null := nodeDetail(json.RawMessage(`null`))
	null["id"] = "null-node" // panics with "assignment to entry in nil map" when nodeDetail returns nil
	if len(null) != 1 {
		t.Errorf("nodeDetail(null) = %#v, want an empty map", null)
	}
	valid := nodeDetail(json.RawMessage(`{"osDescription":"Fedora 40","port":22}`))
	if valid["osDescription"] != "Fedora 40" || valid["port"] != float64(22) {
		t.Errorf("nodeDetail(object) = %#v, want the decoded fields", valid)
	}
	for _, blob := range []string{``, `{"id":`, `[1,2]`, `"text"`, `null trailing`} {
		if got := nodeDetail(json.RawMessage(blob)); got == nil || len(got) != 0 {
			t.Errorf("nodeDetail(%q) = %#v, want a non-nil empty map", blob, got)
		}
	}
}

func TestCachedHostReaders(t *testing.T) {
	ctx := context.Background()
	type op struct {
		name      string
		table     string
		notCached string
		seed      func(*testing.T, *hostcache.Store)
		assert    func(*testing.T, map[string]any)
		read      func(*CacheDataSource, context.Context, string) (any, error)
	}
	ops := []op{
		{
			name: "containers", table: "host_containers_cache",
			notCached: "no cached container data for host Alpha Node",
			seed: func(t *testing.T, store *hostcache.Store) {
				hasDocker := true
				expectNoError(t, store.UpsertHostContainers("h-1", hostcache.ContainersUpdate{
					ProbedUsersJSON: json.RawMessage(`["core"]`), RootContainersJSON: json.RawMessage(`[{"name":"root-ct"}]`), HasDocker: &hasDocker,
				}))
				expectNoError(t, store.AddCustomIdentity("h-1", json.RawMessage(`{"user":"custom"}`)))
			},
			assert: func(t *testing.T, m map[string]any) {
				if m["host"] != "Alpha Node" || m["hasDocker"] != true || m["updatedAt"].(int64) == 0 ||
					len(m["probedUsers"].([]any)) != 1 || m["customIdentities"].([]any)[0].(map[string]any)["user"] != "custom" {
					t.Errorf("payload = %#v", m)
				}
				// Unset blobs are stored as "[]" by the cache and decode to an empty array.
				if empty := m["identities"].([]any); len(empty) != 0 {
					t.Errorf("identities = %#v, want empty", empty)
				}
			},
			read: (*CacheDataSource).HostContainers,
		},
		{
			name: "telemetry", table: "host_telemetry_cache",
			notCached: "no cached telemetry for host Alpha Node",
			seed: func(t *testing.T, store *hostcache.Store) {
				expectNoError(t, store.UpsertHostTelemetry("h-1", json.RawMessage(`{"cpu":12.5}`)))
			},
			assert: func(t *testing.T, m map[string]any) {
				if m["host"] != "Alpha Node" || m["updatedAt"].(int64) == 0 || m["telemetry"].(map[string]any)["cpu"] != 12.5 {
					t.Errorf("payload = %#v", m)
				}
			},
			read: (*CacheDataSource).HostTelemetry,
		},
	}
	for _, tc := range ops {
		t.Run(tc.name, func(t *testing.T) {
			store := newDatasourceStore(t)
			ds := mustDatasource(t, store)
			seedHost(t, store, alphaRecord())
			_, err := tc.read(ds, ctx, "alpha")
			expectError(t, err, tc.notCached)
			tc.seed(t, store)
			got, err := tc.read(ds, ctx, "alpha")
			expectNoError(t, err)
			tc.assert(t, got.(map[string]any))
			_, err = tc.read(ds, ctx, "ghost")
			expectError(t, err, `host "ghost" was not found`)
			if _, err := store.SQLDB().Exec(`DROP TABLE ` + tc.table); err != nil {
				t.Fatalf("drop %s: %v", tc.table, err)
			}
			_, err = tc.read(ds, ctx, "alpha")
			expectError(t, err, "read cached")
		})
	}
	t.Run("closed store", func(t *testing.T) {
		store := newDatasourceStore(t)
		ds := mustDatasource(t, store)
		expectNoError(t, store.Close())
		for _, read := range []func(context.Context, string) (any, error){ds.HostContainers, ds.HostTelemetry,
			func(ctx context.Context, host string) (any, error) { return ds.HostSection(ctx, host, "interfaces") }} {
			if _, err := read(ctx, "alpha"); err == nil || !strings.Contains(err.Error(), "read host inventory") {
				t.Errorf("closed store error = %v", err)
			}
		}
	})
}

func TestHostSection(t *testing.T) {
	ctx := context.Background()
	store := newDatasourceStore(t)
	ds := mustDatasource(t, store)
	seedHost(t, store, alphaRecord())
	_, err := ds.HostSection(ctx, "alpha", "bogus")
	expectError(t, err, `section "bogus" is not readable`)
	if !strings.Contains(err.Error(), "interfaces") {
		t.Errorf("error = %v, want the allowed section list", err)
	}
	_, err = ds.HostSection(ctx, "alpha", "interfaces")
	expectError(t, err, "no cached interfaces data for host Alpha Node")
	expectNoError(t, store.UpsertHostSection("h-1", "interfaces", json.RawMessage(`[{"name":"eth0"}]`)))
	got, err := ds.HostSection(ctx, "alpha", "interfaces")
	expectNoError(t, err)
	m := got.(map[string]any)
	if m["host"] != "Alpha Node" || m["section"] != "interfaces" || m["updatedAt"].(int64) == 0 ||
		m["data"].([]any)[0].(map[string]any)["name"] != "eth0" {
		t.Errorf("payload = %#v", m)
	}
	// A non-JSON blob is returned as raw text instead of being hidden.
	expectNoError(t, store.UpsertHostSection("h-1", "storage", json.RawMessage("zpool: online")))
	got, err = ds.HostSection(ctx, "alpha", "storage")
	expectNoError(t, err)
	if got.(map[string]any)["data"] != "zpool: online" {
		t.Errorf("raw text data = %#v", got)
	}
	_, err = ds.HostSection(ctx, "ghost", "interfaces")
	expectError(t, err, `host "ghost" was not found`)
	if _, err := store.SQLDB().Exec(`DROP TABLE host_section_cache`); err != nil {
		t.Fatalf("drop host_section_cache: %v", err)
	}
	_, err = ds.HostSection(ctx, "alpha", "interfaces")
	expectError(t, err, "read cached interfaces for Alpha Node")
}

func TestListTasks(t *testing.T) {
	ctx := context.Background()
	store := newDatasourceStore(t)
	ds := mustDatasource(t, store)
	empty, err := ds.ListTasks(ctx, 10)
	expectNoError(t, err)
	if empty == nil || len(empty) != 0 {
		t.Fatalf("empty tasks = %#v, want non-nil empty slice", empty)
	}
	for _, task := range []hostcache.Task{
		{ID: "t-1", StartTime: "2026-01-01T00:00:00Z", NodeTarget: "alpha", Description: "first", Status: "running", Category: "ansible", Progress: 10},
		{ID: "t-2", StartTime: "2026-01-02T00:00:00Z", NodeTarget: "beta", Description: "second", Status: "done", Category: "backup", Progress: 100},
		{ID: "t-3", StartTime: "2026-01-03T00:00:00Z", NodeTarget: "gamma", Description: "third", Status: "failed", Category: "custom", Progress: 50},
	} {
		expectNoError(t, store.SaveTask(task))
	}
	limited, err := ds.ListTasks(ctx, 2)
	expectNoError(t, err)
	if len(limited) != 2 {
		t.Errorf("ListTasks(2) returned %d tasks, want the limit applied", len(limited))
	}
	all, err := ds.ListTasks(ctx, 10)
	expectNoError(t, err)
	if len(all) != 3 {
		t.Fatalf("ListTasks(10) returned %d tasks, want 3", len(all))
	}
	byID := make(map[string]TaskSummary, len(all))
	for _, summary := range all {
		byID[summary.ID] = summary
	}
	want := TaskSummary{ID: "t-1", StartTime: "2026-01-01T00:00:00Z", NodeTarget: "alpha",
		Description: "first", Status: "running", Category: "ansible", Progress: 10}
	if byID["t-1"] != want {
		t.Errorf("task t-1 = %#v, want %#v", byID["t-1"], want)
	}
	closed := newDatasourceStore(t)
	closedDS := mustDatasource(t, closed)
	expectNoError(t, closed.Close())
	_, err = closedDS.ListTasks(ctx, 5)
	expectError(t, err, "read task history")
}

func TestReadPlugin(t *testing.T) {
	ctx := context.Background()
	var seenCmd string
	var seenDeadline time.Duration
	runner := &fakeRunner{onRun: func(ctx context.Context, cmd string) {
		seenCmd = cmd
		if deadline, ok := ctx.Deadline(); ok {
			seenDeadline = time.Until(deadline)
		}
	}}
	reader := &fakeReaderPlugin{
		fakePlugin: fakePlugin{meta: plugin.Meta{ID: "test/reader", Kind: "test", Name: "reader"}},
		read: func(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
			if h.NodeID != "h-1" {
				return nil, fmt.Errorf("facts not passed through: %+v", h)
			}
			if _, err := r.RunCommand(ctx, "probe"); err != nil {
				return nil, err
			}
			return map[string]any{
				"containers": []any{map[string]any{"name": "ct-1", "password": "hunter2"}},
				"api_key":    "k-123", "plain": "visible",
			}, nil
		},
	}
	registry := plugin.NewRegistry()
	expectNoError(t, registry.Register(reader))
	expectNoError(t, registry.Register(&fakePlugin{meta: plugin.Meta{ID: "test/plain", Kind: "test", Name: "plain"}}))
	resolver := &fakeNodeResolver{facts: plugin.HostFacts{NodeID: "h-1"}, found: true}
	runnerResolver := &fakeRunnerResolver{runner: runner}
	store := newDatasourceStore(t)
	ds, err := NewCacheDataSource(CacheDataSourceOptions{
		Store: store, Registry: registry, NodeResolver: resolver,
		RunnerResolver: runnerResolver, Timeout: 42 * time.Millisecond,
	})
	expectNoError(t, err)
	_, err = ds.ReadPlugin(ctx, "alpha", "test", "missing")
	expectError(t, err, `plugin "test/missing" is not registered`)
	_, err = ds.ReadPlugin(ctx, "alpha", "test", "plain")
	expectError(t, err, `plugin "test/plain" does not expose read-only data`)
	got, err := ds.ReadPlugin(ctx, "alpha", " test ", " reader ")
	expectNoError(t, err)
	if resolver.got != "alpha" || seenCmd != "probe" {
		t.Errorf("resolver saw %q, runner saw %q", resolver.got, seenCmd)
	}
	if seenDeadline <= 0 || seenDeadline > 42*time.Millisecond {
		t.Errorf("read deadline = %v, want the configured 42ms timeout", seenDeadline)
	}
	m := got.(map[string]any)
	if m["plain"] != "visible" || m["api_key"] != maskedSecret {
		t.Errorf("redacted payload = %#v", m)
	}
	if container := m["containers"].([]any)[0].(map[string]any); container["name"] != "ct-1" || container["password"] != maskedSecret {
		t.Errorf("nested container = %#v", container)
	}
	readWith := func(t *testing.T, opts CacheDataSourceOptions, kind, name string) error {
		t.Helper()
		ds, err := NewCacheDataSource(opts)
		expectNoError(t, err)
		_, err = ds.ReadPlugin(ctx, "alpha", kind, name)
		return err
	}
	base := CacheDataSourceOptions{Store: store, Registry: registry}
	expectError(t, readWith(t, base, "test", "reader"), "plugin reads are unavailable")
	expectError(t, readWith(t, CacheDataSourceOptions{Store: store, Registry: registry, NodeResolver: resolver}, "test", "reader"), "plugin reads are unavailable")
	expectError(t, readWith(t, CacheDataSourceOptions{Store: store, Registry: registry,
		NodeResolver: &fakeNodeResolver{err: errors.New("lookup failed")}, RunnerResolver: runnerResolver}, "test", "reader"), `resolve host "alpha": lookup failed`)
	expectError(t, readWith(t, CacheDataSourceOptions{Store: store, Registry: registry,
		NodeResolver: &fakeNodeResolver{}, RunnerResolver: runnerResolver}, "test", "reader"), `host "alpha" was not found in the inventory`)
	expectError(t, readWith(t, CacheDataSourceOptions{Store: store, Registry: registry,
		NodeResolver: resolver, RunnerResolver: &fakeRunnerResolver{err: errors.New("dial failed")}}, "test", "reader"), `connect to host "alpha": dial failed`)
	readErrRegistry := plugin.NewRegistry()
	expectNoError(t, readErrRegistry.Register(&fakeReaderPlugin{
		fakePlugin: fakePlugin{meta: plugin.Meta{ID: "test/reader-boom", Kind: "test", Name: "reader-boom"}},
		read: func(context.Context, plugin.Runner, plugin.HostFacts) (any, error) {
			return nil, errors.New("read boom")
		},
	}))
	expectError(t, readWith(t, CacheDataSourceOptions{Store: store, Registry: readErrRegistry,
		NodeResolver: resolver, RunnerResolver: runnerResolver}, "test", "reader-boom"), `plugin "test/reader-boom" read on "alpha" failed: read boom`)
	// The global registry is the fallback when no registry is injected.
	const globalID = "test/ds-global-reader"
	if _, ok := plugin.Get(globalID); !ok {
		expectNoError(t, plugin.Register(&fakeReaderPlugin{
			fakePlugin: fakePlugin{meta: plugin.Meta{ID: globalID, Kind: "test", Name: "ds-global-reader"}},
			read: func(context.Context, plugin.Runner, plugin.HostFacts) (any, error) {
				return map[string]any{"global": true}, nil
			},
		}))
	}
	globalDS, err := NewCacheDataSource(CacheDataSourceOptions{Store: store, NodeResolver: resolver, RunnerResolver: runnerResolver})
	expectNoError(t, err)
	got, err = globalDS.ReadPlugin(ctx, "alpha", "test", "ds-global-reader")
	expectNoError(t, err)
	if got.(map[string]any)["global"] != true {
		t.Errorf("global registry read = %#v", got)
	}
}

func TestSummarizeHost(t *testing.T) {
	rec := hostcache.NodeRecord{
		ID: "h-1", Name: "Alpha", ShortName: "alpha", Status: "online", Group: "prod",
		IP: "10.0.0.1", TailscaleIP: "100.0.0.1", TailscaleHost: "alpha.ts.net",
		NodeJSON: json.RawMessage(`{"osDescription":"Fedora 40","nodeType":"container_host","tags":["web",7,"","db"]}`),
	}
	want := HostSummary{
		ID: "h-1", Name: "Alpha", ShortName: "alpha", Status: "online", Group: "prod",
		IP: "10.0.0.1", TailscaleIP: "100.0.0.1", TailscaleHost: "alpha.ts.net",
		OS: "Fedora 40", NodeType: "container_host", Tags: []string{"web", "db"},
	}
	if got := summarizeHost(rec); !reflect.DeepEqual(got, want) {
		t.Errorf("summarizeHost = %#v, want %#v", got, want)
	}
	for _, blob := range []string{`{"osDescription":`, `{"osDescription":5,"nodeType":[],"tags":"web"}`} {
		got := summarizeHost(hostcache.NodeRecord{ID: "h-2", Name: "Beta", NodeJSON: json.RawMessage(blob)})
		if got.OS != "" || got.NodeType != "" || got.Tags != nil || got.ID != "h-2" || got.Name != "Beta" {
			t.Errorf("summarizeHost(%s) = %#v, want record fields kept and parsed fields empty", blob, got)
		}
	}
}

func TestDatasourceHelpers(t *testing.T) {
	m := map[string]any{"text": "value", "number": 7, "list": []any{"a", "", 2, "b"}, "string": "not-a-list"}
	if got := stringField(m, "text"); got != "value" {
		t.Errorf("stringField(text) = %q", got)
	}
	if stringField(m, "number") != "" || stringField(m, "missing") != "" {
		t.Errorf("stringField wrong-type/missing did not return empty")
	}
	if got := stringSliceField(m, "list"); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("stringSliceField(list) = %#v, want [a b]", got)
	}
	if stringSliceField(m, "string") != nil || stringSliceField(m, "missing") != nil {
		t.Errorf("stringSliceField wrong-type/missing did not return nil")
	}
	if decodeBlob(nil) != nil {
		t.Errorf("decodeBlob(nil) != nil")
	}
	if got := decodeBlob(json.RawMessage(`not json`)); got != "not json" {
		t.Errorf("decodeBlob(raw text) = %#v, want the raw string", got)
	}
	if got := decodeBlob(json.RawMessage(`{"a":1}`)); !reflect.DeepEqual(got, map[string]any{"a": float64(1)}) {
		t.Errorf("decodeBlob(object) = %#v", got)
	}
	if got := decodeBlob(json.RawMessage(`[1,"x"]`)); !reflect.DeepEqual(got, []any{float64(1), "x"}) {
		t.Errorf("decodeBlob(array) = %#v", got)
	}
	if decodeBlob(json.RawMessage(`null`)) != nil {
		t.Errorf("decodeBlob(null) != nil")
	}
	if got := lowerTrim("  MiXeD Case  "); got != "mixed case" {
		t.Errorf("lowerTrim = %q, want %q", got, "mixed case")
	}
	blob, err := io.ReadAll(bytesReader([]byte("hello")))
	if err != nil || string(blob) != "hello" {
		t.Errorf("bytesReader = %q, %v", blob, err)
	}
}

func TestHostMatches(t *testing.T) {
	h := HostSummary{
		ID: "idfield", Name: "namefield", ShortName: "shortfield", Group: "groupfield",
		IP: "ipfield", TailscaleIP: "tsipfield", TailscaleHost: "tshostfield",
		OS: "osfield", NodeType: "nodefield", Tags: []string{"tagfield"},
	}
	for _, query := range []string{
		"idfield", "namefield", "shortfield", "groupfield", "ipfield", "tsipfield",
		"tshostfield", "osfield", "nodefield", "tagfield",
	} {
		if !hostMatches(h, query) {
			t.Errorf("hostMatches(%q) = false, want true", query)
		}
	}
	// hostMatches expects an already-normalized query; tools.go lowercases it.
	if !hostMatches(h, lowerTrim("NAMEFIELD")) {
		t.Errorf("hostMatches with a normalized query is not case-insensitive")
	}
	if !hostMatches(h, "") {
		t.Errorf("hostMatches(empty query) = false, want true when the host has fields")
	}
	if hostMatches(HostSummary{}, "") || hostMatches(h, "absent") {
		t.Errorf("hostMatches matched an empty host or an absent query")
	}
}

func TestSecretMasking(t *testing.T) {
	for _, key := range []string{
		"password", "PASSWORD", "db_passwd", "client_secret", "auth_token", "apiKey",
		"api_key", "privateKey", "private_key", "passphrase", "credential", "vaultSecretId",
	} {
		if !sensitiveKey(key) {
			t.Errorf("sensitiveKey(%q) = false, want true", key)
		}
	}
	for _, key := range []string{"host", "name", "status", "port", "public_key", "updatedAt"} {
		if sensitiveKey(key) {
			t.Errorf("sensitiveKey(%q) = true, want false", key)
		}
	}
	in := map[string]any{
		"name": "alpha", "password": "hunter2",
		"nested": map[string]any{"api_key": "k-1", "safe": "kept"},
		"list":   []any{map[string]any{"token": "t-1", "count": 2}, "plain", 3.5, nil},
	}
	out, ok := redactSecrets(in).(map[string]any)
	if !ok {
		t.Fatal("redactSecrets(map) did not return a map")
	}
	if out["name"] != "alpha" || out["password"] != maskedSecret {
		t.Errorf("top level = %#v", out)
	}
	if nested := out["nested"].(map[string]any); nested["api_key"] != maskedSecret || nested["safe"] != "kept" {
		t.Errorf("nested = %#v", nested)
	}
	list := out["list"].([]any)
	if item := list[0].(map[string]any); item["token"] != maskedSecret || item["count"] != 2 {
		t.Errorf("list map = %#v", item)
	}
	if list[1] != "plain" || list[2] != 3.5 || list[3] != nil {
		t.Errorf("non-map list values changed: %#v", list)
	}
	if in["password"] != "hunter2" || in["nested"].(map[string]any)["api_key"] != "k-1" {
		t.Errorf("original map was mutated: %#v", in)
	}
	for _, value := range []any{"scalar", 42, nil, true} {
		if got := redactSecrets(value); got != value {
			t.Errorf("redactSecrets(%#v) = %#v, want it untouched", value, got)
		}
	}
}

// --- fakes -----------------------------------------------------------------

type fakePlugin struct{ meta plugin.Meta }

func (p *fakePlugin) Meta() plugin.Meta                 { return p.meta }
func (p *fakePlugin) Compatible(plugin.HostFacts) bool  { return true }
func (p *fakePlugin) Requirements() plugin.Requirements { return plugin.Requirements{} }
func (p *fakePlugin) Probe(context.Context, plugin.Runner, plugin.HostFacts) (plugin.Detection, error) {
	return plugin.Detection{Detected: true}, nil
}

type fakeReaderPlugin struct {
	fakePlugin
	read func(context.Context, plugin.Runner, plugin.HostFacts) (any, error)
}

func (p *fakeReaderPlugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	return p.read(ctx, r, h)
}

type fakeNodeResolver struct {
	facts plugin.HostFacts
	found bool
	err   error
	got   string
}

func (r *fakeNodeResolver) ResolveNode(nodeID string) (plugin.HostFacts, bool, error) {
	r.got = nodeID
	return r.facts, r.found, r.err
}

type fakeRunnerResolver struct {
	runner plugin.Runner
	err    error
}

func (r *fakeRunnerResolver) ResolveRunner(context.Context, plugin.HostFacts) (plugin.Runner, error) {
	return r.runner, r.err
}

type fakeRunner struct {
	onRun func(context.Context, string)
	err   error
}

func (r *fakeRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	if r.onRun != nil {
		r.onRun(ctx, cmd)
	}
	return "ok", r.err
}

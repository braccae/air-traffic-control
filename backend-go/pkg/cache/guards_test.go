package cache

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/plugin"
)

// newFileTestStore opens a real on-disk store inside t.TempDir so the test can
// corrupt it through a second connection while the manager still holds it.
func newFileTestStore(t *testing.T) *hostcache.Store {
	t.Helper()
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("open file store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// execOnStore runs stmt against the store's database file through a separate
// handle, simulating a corrupt or externally damaged cache.
func execOnStore(t *testing.T, path, stmt string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("open side connection: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(stmt); err != nil {
		t.Fatalf("exec %q: %v", stmt, err)
	}
}

func TestCacheAllHostsWithoutStoreIsNoop(t *testing.T) {
	cm := NewCacheManager(nil, nil, nil, nil)

	cm.cacheAllHosts(cm.ctx)

	if cm.inFlight.Load() {
		t.Fatal("inFlight token leaked for a store-less manager")
	}
}

func TestCacheAllHostsStopsOnStoreError(t *testing.T) {
	t.Run("missing hosts table", func(t *testing.T) {
		store := newFileTestStore(t)
		execOnStore(t, store.Path(), `DROP TABLE hosts`)

		cm := newTestManager(t, store, &fakeNodeResolver{}, &fakeRunnerResolver{})
		cm.cacheAllHosts(cm.ctx)

		if cm.inFlight.Load() {
			t.Fatal("inFlight token leaked after a store error")
		}
	})

	t.Run("corrupt node json", func(t *testing.T) {
		store := newFileTestStore(t)
		if err := store.UpsertHost(hostcache.NodeRecord{ID: "node-1", Name: "node-1"}); err != nil {
			t.Fatalf("upsert host: %v", err)
		}
		execOnStore(t, store.Path(), `UPDATE hosts SET node_json = 'not-json'`)

		cm := newTestManager(t, store, &fakeNodeResolver{}, &fakeRunnerResolver{})
		cm.cacheAllHosts(cm.ctx)

		cm.mu.Lock()
		defer cm.mu.Unlock()
		if len(cm.lastUpdate) != 0 {
			t.Fatalf("lastUpdate = %v, want empty after a failed host read", cm.lastUpdate)
		}
	})
}

func TestCachePluginsWithoutResolversIsNoop(t *testing.T) {
	store := newTestStore(t, "node-1")
	cm := NewCacheManager(store, nil, nil, nil)
	cm.listPlugins = func() []plugin.Plugin { return []plugin.Plugin{newFakePlugin("never", nil)} }

	if err := cm.cachePlugins(cm.ctx, "node-1"); err != nil {
		t.Fatalf("cachePlugins without resolvers = %v, want nil", err)
	}
}

func TestCachePluginsHostNotFound(t *testing.T) {
	cm := newTestManager(t, newTestStore(t), &fakeNodeResolver{ok: false}, &fakeRunnerResolver{})

	err := cm.cachePlugins(cm.ctx, "missing-node")

	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("cachePlugins for an unknown host = %v, want a not-found error", err)
	}
}

func TestCachePluginsFallsBackToDefaultPluginList(t *testing.T) {
	store := newTestStore(t, "node-1")
	nr := &fakeNodeResolver{ok: true, facts: plugin.HostFacts{NodeID: "node-1"}}
	cm := newTestManager(t, store, nr, &fakeRunnerResolver{})
	cm.listPlugins = nil

	if err := cm.cachePlugins(cm.ctx, "node-1"); err != nil {
		t.Fatalf("cachePlugins with a nil plugin lister = %v, want nil", err)
	}
}

func TestCachePluginsStopsOnCanceledContext(t *testing.T) {
	store := newTestStore(t, "node-1")
	nr := &fakeNodeResolver{ok: true, facts: plugin.HostFacts{NodeID: "node-1"}}
	p := newFakePlugin("never", nil)
	cm := newTestManager(t, store, nr, &fakeRunnerResolver{}, p)

	ctx, cancel := context.WithCancel(cm.ctx)
	cancel()

	err := cm.cachePlugins(ctx, "node-1")

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cachePlugins with a canceled context = %v, want context.Canceled", err)
	}
	if got := p.probes.Load(); got != 0 {
		t.Fatalf("probes after cancellation = %d, want 0", got)
	}
}

func TestCachePluginsSkipsIncompatiblePlugin(t *testing.T) {
	store := newTestStore(t, "node-1")
	nr := &fakeNodeResolver{ok: true, facts: plugin.HostFacts{NodeID: "node-1"}}
	p := newFakePlugin("incompatible", nil)
	p.compatible = false
	cm := newTestManager(t, store, nr, &fakeRunnerResolver{}, p)

	if err := cm.cachePlugins(cm.ctx, "node-1"); err != nil {
		t.Fatalf("cachePlugins with an incompatible plugin = %v, want nil", err)
	}
	if got := p.probes.Load(); got != 0 {
		t.Fatalf("probes for an incompatible plugin = %d, want 0", got)
	}
	if _, ok := cm.cache.Get("node-1", p.meta.ID); ok {
		t.Fatal("incompatible plugin result was cached")
	}
}

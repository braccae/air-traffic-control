package cache

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/plugin"
)

// --- fakes -----------------------------------------------------------------

type fakeRunner struct{}

func (fakeRunner) RunCommand(context.Context, string) (string, error) { return "", nil }

type fakeNodeResolver struct {
	calls atomic.Int64
	facts plugin.HostFacts
	ok    bool
	err   error
}

func (r *fakeNodeResolver) ResolveNode(string) (plugin.HostFacts, bool, error) {
	r.calls.Add(1)
	return r.facts, r.ok, r.err
}

type fakeRunnerResolver struct {
	calls atomic.Int64
	err   error
}

func (r *fakeRunnerResolver) ResolveRunner(context.Context, plugin.HostFacts) (plugin.Runner, error) {
	r.calls.Add(1)
	if r.err != nil {
		return nil, r.err
	}
	return fakeRunner{}, nil
}

type fakePlugin struct {
	meta       plugin.Meta
	compatible bool
	probes     atomic.Int64
	probe      func(context.Context, plugin.Runner, plugin.HostFacts) (plugin.Detection, error)
}

func (p *fakePlugin) Meta() plugin.Meta                 { return p.meta }
func (p *fakePlugin) Compatible(plugin.HostFacts) bool  { return p.compatible }
func (p *fakePlugin) Requirements() plugin.Requirements { return plugin.Requirements{} }
func (p *fakePlugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	p.probes.Add(1)
	if p.probe != nil {
		return p.probe(ctx, r, h)
	}
	return plugin.Detection{Detected: true, Status: "ONLINE"}, nil
}

// --- helpers ---------------------------------------------------------------

func newTestStore(t *testing.T, hostIDs ...string) *hostcache.Store {
	t.Helper()
	store, err := hostcache.Open(":memory:")
	if err != nil {
		t.Fatalf("open in-memory store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, id := range hostIDs {
		if err := store.UpsertHost(hostcache.NodeRecord{ID: id, Name: id}); err != nil {
			t.Fatalf("upsert host %s: %v", id, err)
		}
	}
	return store
}

func newTestManager(t *testing.T, store *hostcache.Store, nr plugin.NodeResolver, rr plugin.RunnerResolver, plugins ...plugin.Plugin) *CacheManager {
	t.Helper()
	cm := NewCacheManager(store, nr, rr, plugin.NewProbeCache())
	cm.listPlugins = func() []plugin.Plugin { return plugins }
	return cm
}

func newFakePlugin(name string, probe func(context.Context, plugin.Runner, plugin.HostFacts) (plugin.Detection, error)) *fakePlugin {
	return &fakePlugin{
		meta:       plugin.Meta{ID: "system/" + name, Kind: plugin.KindSystem, Name: name},
		compatible: true,
		probe:      probe,
	}
}

func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func updateMax(max *atomic.Int64, v int64) {
	for {
		cur := max.Load()
		if v <= cur || max.CompareAndSwap(cur, v) {
			return
		}
	}
}

// --- tests -----------------------------------------------------------------

func TestStopCancelsInFlightProbe(t *testing.T) {
	store := newTestStore(t, "node-1")
	nr := &fakeNodeResolver{ok: true, facts: plugin.HostFacts{NodeID: "node-1"}}
	rr := &fakeRunnerResolver{}

	probeStarted := make(chan struct{})
	probeCancelled := make(chan error, 1)
	p := newFakePlugin("blocking", func(ctx context.Context, _ plugin.Runner, _ plugin.HostFacts) (plugin.Detection, error) {
		close(probeStarted)
		<-ctx.Done()
		probeCancelled <- ctx.Err()
		return plugin.Detection{}, ctx.Err()
	})

	cm := newTestManager(t, store, nr, rr, p)
	cm.Start()

	waitClosed(t, probeStarted, "probe start")

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		cm.Stop()
	}()

	waitClosed(t, stopped, "Stop to return after cancellation")

	select {
	case err := <-probeCancelled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("probe observed %v, want context.Canceled", err)
		}
	default:
		t.Fatal("probe did not observe cancellation")
	}
}

func TestSlowSweepDoesNotOverlapNextSweep(t *testing.T) {
	store := newTestStore(t, "node-1")
	nr := &fakeNodeResolver{ok: true, facts: plugin.HostFacts{NodeID: "node-1"}}
	rr := &fakeRunnerResolver{}

	release := make(chan struct{})
	started := make(chan struct{})
	var active, maxActive atomic.Int64
	p := newFakePlugin("slow", func(context.Context, plugin.Runner, plugin.HostFacts) (plugin.Detection, error) {
		cur := active.Add(1)
		updateMax(&maxActive, cur)
		if cur == 1 {
			close(started)
		}
		<-release
		active.Add(-1)
		return plugin.Detection{Detected: true, Status: "ONLINE"}, nil
	})

	cm := newTestManager(t, store, nr, rr, p)

	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		cm.cacheAllHosts(cm.ctx)
	}()
	waitClosed(t, started, "first probe start")

	// The next tick arrives while the first sweep is still probing: it must
	// be dropped immediately instead of starting an overlapping probe.
	secondDone := make(chan struct{})
	go func() {
		defer close(secondDone)
		cm.cacheAllHosts(cm.ctx)
	}()
	waitClosed(t, secondDone, "second sweep to be skipped")

	if got := p.probes.Load(); got != 1 {
		t.Fatalf("probes while first sweep blocked = %d, want 1", got)
	}

	close(release)
	waitClosed(t, firstDone, "first sweep to finish")

	if got := maxActive.Load(); got != 1 {
		t.Fatalf("max concurrent probes = %d, want 1", got)
	}
}

func TestSuccessfulDetectionIsCached(t *testing.T) {
	store := newTestStore(t, "node-1")
	nr := &fakeNodeResolver{ok: true, facts: plugin.HostFacts{NodeID: "node-1"}}
	rr := &fakeRunnerResolver{}
	p := newFakePlugin("cached", nil)

	cm := newTestManager(t, store, nr, rr, p)

	if err := cm.cachePlugins(cm.ctx, "node-1"); err != nil {
		t.Fatalf("first probe: %v", err)
	}
	if err := cm.cachePlugins(cm.ctx, "node-1"); err != nil {
		t.Fatalf("second probe: %v", err)
	}

	if got := p.probes.Load(); got != 1 {
		t.Fatalf("probes = %d, want 1 (second sweep should hit ProbeCache TTL)", got)
	}
	det, ok := cm.cache.Get("node-1", p.meta.ID)
	if !ok || !det.Detected {
		t.Fatalf("cached detection = %+v, ok = %v; want detected entry", det, ok)
	}
}

func TestResolutionFailureBacksOffThenRetries(t *testing.T) {
	t.Run("node resolution", func(t *testing.T) {
		store := newTestStore(t, "node-1")
		nr := &fakeNodeResolver{err: errors.New("node lookup failed")}
		rr := &fakeRunnerResolver{}
		cm := newTestManager(t, store, nr, rr)

		now := time.Unix(1_700_000_000, 0)
		cm.now = func() time.Time { return now }

		cm.cacheAllHosts(cm.ctx)
		if got := nr.calls.Load(); got != 1 {
			t.Fatalf("resolution calls after first sweep = %d, want 1", got)
		}

		cm.cacheAllHosts(cm.ctx)
		if got := nr.calls.Load(); got != 1 {
			t.Fatalf("resolution calls inside backoff = %d, want 1", got)
		}

		now = now.Add(hostBackoff + time.Second)
		cm.cacheAllHosts(cm.ctx)
		if got := nr.calls.Load(); got != 2 {
			t.Fatalf("resolution calls after backoff = %d, want 2", got)
		}
	})

	t.Run("runner resolution", func(t *testing.T) {
		store := newTestStore(t, "node-1")
		nr := &fakeNodeResolver{ok: true, facts: plugin.HostFacts{NodeID: "node-1"}}
		rr := &fakeRunnerResolver{err: errors.New("no runner")}
		cm := newTestManager(t, store, nr, rr)

		now := time.Unix(1_700_000_000, 0)
		cm.now = func() time.Time { return now }

		cm.cacheAllHosts(cm.ctx)
		if got := rr.calls.Load(); got != 1 {
			t.Fatalf("runner calls after first sweep = %d, want 1", got)
		}

		cm.cacheAllHosts(cm.ctx)
		if got := rr.calls.Load(); got != 1 {
			t.Fatalf("runner calls inside backoff = %d, want 1", got)
		}

		now = now.Add(hostBackoff + time.Second)
		cm.cacheAllHosts(cm.ctx)
		if got := rr.calls.Load(); got != 2 {
			t.Fatalf("runner calls after backoff = %d, want 2", got)
		}
	})
}

func TestProbeErrorBacksOffHost(t *testing.T) {
	store := newTestStore(t, "node-1")
	nr := &fakeNodeResolver{ok: true, facts: plugin.HostFacts{NodeID: "node-1"}}
	rr := &fakeRunnerResolver{}
	p := newFakePlugin("failing", func(context.Context, plugin.Runner, plugin.HostFacts) (plugin.Detection, error) {
		return plugin.Detection{}, errors.New("probe failed")
	})
	cm := newTestManager(t, store, nr, rr, p)

	now := time.Unix(1_700_000_000, 0)
	cm.now = func() time.Time { return now }

	cm.cacheAllHosts(cm.ctx)
	if got := p.probes.Load(); got != 1 {
		t.Fatalf("probes after first sweep = %d, want 1", got)
	}

	// Same fake clock: the host is parked for the backoff window.
	cm.cacheAllHosts(cm.ctx)
	if got := p.probes.Load(); got != 1 {
		t.Fatalf("probes inside backoff = %d, want 1", got)
	}

	// Drop the cached ERROR detection so the retry is gated only by backoff.
	cm.cache.Invalidate("node-1")
	now = now.Add(hostBackoff + time.Second)
	cm.cacheAllHosts(cm.ctx)
	if got := p.probes.Load(); got != 2 {
		t.Fatalf("probes after backoff = %d, want 2", got)
	}
}

func TestLastUpdatePrunedForRemovedHosts(t *testing.T) {
	store := newTestStore(t, "node-a", "node-b")
	nr := &fakeNodeResolver{ok: true}
	rr := &fakeRunnerResolver{}
	cm := newTestManager(t, store, nr, rr)

	now := time.Unix(1_700_000_000, 0)
	cm.now = func() time.Time { return now }

	cm.cacheAllHosts(cm.ctx)

	cm.mu.Lock()
	_, hasA := cm.lastUpdate["node-a"]
	_, hasB := cm.lastUpdate["node-b"]
	cm.mu.Unlock()
	if !hasA || !hasB {
		t.Fatalf("bookkeeping after first sweep: node-a=%v node-b=%v, want both", hasA, hasB)
	}

	if removed, err := store.DeleteHost("node-b"); err != nil || !removed {
		t.Fatalf("delete node-b: removed=%v err=%v", removed, err)
	}
	now = now.Add(3 * time.Second)
	cm.cacheAllHosts(cm.ctx)

	cm.mu.Lock()
	_, hasA = cm.lastUpdate["node-a"]
	_, hasB = cm.lastUpdate["node-b"]
	cm.mu.Unlock()
	if !hasA {
		t.Fatal("node-a bookkeeping was dropped while the host still exists")
	}
	if hasB {
		t.Fatal("node-b bookkeeping survived after the host was removed from the store")
	}
}

func TestStopIsIdempotentAndSafeBeforeStart(t *testing.T) {
	store := newTestStore(t)
	cm := newTestManager(t, store, &fakeNodeResolver{}, &fakeRunnerResolver{})

	// Before Start.
	cm.Stop()
	cm.Stop()

	cm.Start()
	cm.Stop()
	cm.Stop()
}

func TestConcurrentSweepAndStopAreRaceFree(t *testing.T) {
	store := newTestStore(t, "node-1")
	nr := &fakeNodeResolver{ok: true, facts: plugin.HostFacts{NodeID: "node-1"}}
	rr := &fakeRunnerResolver{}
	p := newFakePlugin("wait", func(ctx context.Context, _ plugin.Runner, _ plugin.HostFacts) (plugin.Detection, error) {
		<-ctx.Done()
		return plugin.Detection{}, ctx.Err()
	})
	cm := newTestManager(t, store, nr, rr, p)

	cm.Start()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cm.Stop()
		}()
	}
	wg.Wait()
}

// fakeSectionReader records section refreshes and can fail them.
type fakeSectionReader struct {
	calls atomic.Int64
	err   error
}

func (r *fakeSectionReader) read(context.Context, plugin.HostFacts, plugin.Runner, string) (bool, error) {
	r.calls.Add(1)
	if r.err != nil {
		return false, r.err
	}
	return true, nil
}

func TestSectionReaderRunsForDetectedPluginEvenWhenDetectionIsCached(t *testing.T) {
	store := newTestStore(t, "node-1")
	nr := &fakeNodeResolver{ok: true, facts: plugin.HostFacts{NodeID: "node-1"}}
	rr := &fakeRunnerResolver{}
	p := newFakePlugin("refresh", nil)
	cm := newTestManager(t, store, nr, rr, p)
	sr := &fakeSectionReader{}
	cm.SetSectionReader(sr.read)

	if err := cm.cachePlugins(cm.ctx, "node-1"); err != nil {
		t.Fatalf("first sweep: %v", err)
	}
	if got := p.probes.Load(); got != 1 {
		t.Fatalf("probes after first sweep = %d, want 1", got)
	}
	if got := sr.calls.Load(); got != 1 {
		t.Fatalf("section reads after first sweep = %d, want 1", got)
	}

	// The probe cache entry is still fresh: only the probe is skipped, the
	// section refresh still runs.
	if err := cm.cachePlugins(cm.ctx, "node-1"); err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if got := p.probes.Load(); got != 1 {
		t.Fatalf("probes after cached sweep = %d, want 1", got)
	}
	if got := sr.calls.Load(); got != 2 {
		t.Fatalf("section reads after cached sweep = %d, want 2", got)
	}
}

func TestSectionReaderSkippedForUndetectedPlugin(t *testing.T) {
	store := newTestStore(t, "node-1")
	nr := &fakeNodeResolver{ok: true, facts: plugin.HostFacts{NodeID: "node-1"}}
	rr := &fakeRunnerResolver{}
	p := newFakePlugin("absent", func(context.Context, plugin.Runner, plugin.HostFacts) (plugin.Detection, error) {
		return plugin.Detection{Detected: false, Status: "UNAVAILABLE"}, nil
	})
	cm := newTestManager(t, store, nr, rr, p)
	sr := &fakeSectionReader{}
	cm.SetSectionReader(sr.read)

	if err := cm.cachePlugins(cm.ctx, "node-1"); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if got := sr.calls.Load(); got != 0 {
		t.Fatalf("section reads for an undetected plugin = %d, want 0", got)
	}
}

func TestSectionReaderErrorDoesNotBackOffHost(t *testing.T) {
	store := newTestStore(t, "node-1")
	nr := &fakeNodeResolver{ok: true, facts: plugin.HostFacts{NodeID: "node-1"}}
	rr := &fakeRunnerResolver{}
	p := newFakePlugin("refresh-error", nil)
	cm := newTestManager(t, store, nr, rr, p)
	sr := &fakeSectionReader{err: errors.New("section boom")}
	cm.SetSectionReader(sr.read)

	now := time.Unix(1_700_000_000, 0)
	cm.now = func() time.Time { return now }

	cm.cacheAllHosts(cm.ctx)
	if got := nr.calls.Load(); got != 1 {
		t.Fatalf("resolution calls after first sweep = %d, want 1", got)
	}
	if got := sr.calls.Load(); got != 1 {
		t.Fatalf("section reads after first sweep = %d, want 1", got)
	}

	// Still inside the ordinary fresh window: the host is skipped.
	cm.cacheAllHosts(cm.ctx)
	if got := nr.calls.Load(); got != 1 {
		t.Fatalf("resolution calls inside fresh window = %d, want 1", got)
	}

	// Past freshWindow but well inside hostBackoff: a section read failure must
	// not park the host, so it resolves again.
	now = now.Add(freshWindow + time.Second)
	cm.cacheAllHosts(cm.ctx)
	if got := nr.calls.Load(); got != 2 {
		t.Fatalf("resolution calls after fresh window = %d, want 2 (section error must not back off)", got)
	}
}

func TestSweepWithoutSectionReaderStillWorks(t *testing.T) {
	store := newTestStore(t, "node-1")
	nr := &fakeNodeResolver{ok: true, facts: plugin.HostFacts{NodeID: "node-1"}}
	rr := &fakeRunnerResolver{}
	p := newFakePlugin("plain", nil)
	cm := newTestManager(t, store, nr, rr, p)

	// No SetSectionReader: the sweep must keep probing and scheduling.
	cm.cacheAllHosts(cm.ctx)

	if got := p.probes.Load(); got != 1 {
		t.Fatalf("probes without a section reader = %d, want 1", got)
	}
	cm.mu.Lock()
	_, scheduled := cm.lastUpdate["node-1"]
	cm.mu.Unlock()
	if !scheduled {
		t.Fatal("host was not scheduled by a sweep without a section reader")
	}
}

package cache

import (
	"context"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/plugin"
)

const (
	defaultInterval = 3 * time.Second
	// freshWindow throttles re-probing the same host between sweeps.
	freshWindow = 2 * time.Second
	// hostBackoff is how long a host is skipped after a resolution failure or
	// a probe-loop error.
	hostBackoff = 30 * time.Second
	// probeTimeout bounds a single plugin probe.
	probeTimeout = 5 * time.Second
)

// SectionReader refreshes a section-writer plugin's cached payload for one host.
type SectionReader func(ctx context.Context, facts plugin.HostFacts, runner plugin.Runner, pluginID string) (bool, error)

// CacheManager handles background caching of all host data
type CacheManager struct {
	store          *hostcache.Store
	nodeResolver   plugin.NodeResolver
	runnerResolver plugin.RunnerResolver
	cache          *plugin.ProbeCache
	interval       time.Duration
	// sectionReader optionally refreshes the payloads of section-writer
	// plugins after they are detected. nil disables the refresh.
	sectionReader SectionReader

	// ctx is the manager lifecycle context; every probe derives from it so
	// Stop cancels in-flight probes instead of waiting for them to finish.
	ctx    context.Context
	cancel context.CancelFunc

	stop     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup

	// inFlight is a non-blocking sweep token: a tick that arrives while a
	// sweep is still running is dropped rather than queued or overlapped.
	inFlight atomic.Bool

	// mu guards lastUpdate only. It is never held across a probe.
	mu         sync.Mutex
	lastUpdate map[string]time.Time // host ID -> earliest next attempt

	// Seams for deterministic tests.
	listPlugins func() []plugin.Plugin
	now         func() time.Time
}

// NewCacheManager creates a new cache manager
func NewCacheManager(store *hostcache.Store, nodeResolver plugin.NodeResolver, runnerResolver plugin.RunnerResolver, cache *plugin.ProbeCache) *CacheManager {
	ctx, cancel := context.WithCancel(context.Background())
	return &CacheManager{
		store:          store,
		nodeResolver:   nodeResolver,
		runnerResolver: runnerResolver,
		cache:          cache,
		interval:       defaultInterval,
		ctx:            ctx,
		cancel:         cancel,
		stop:           make(chan struct{}),
		lastUpdate:     make(map[string]time.Time),
		listPlugins:    plugin.List,
		now:            time.Now,
	}
}

// SetSectionReader installs the optional section refresh hook. It must be
// called before Start.
func (cm *CacheManager) SetSectionReader(r SectionReader) {
	cm.sectionReader = r
}

// Start begins background caching
func (cm *CacheManager) Start() {
	cm.wg.Add(1)
	go func() {
		defer cm.wg.Done()
		ticker := time.NewTicker(cm.interval)
		defer ticker.Stop()

		// Initial sync
		cm.cacheAllHosts(cm.ctx)

		for {
			select {
			case <-cm.stop:
				return
			case <-cm.ctx.Done():
				return
			case <-ticker.C:
				cm.cacheAllHosts(cm.ctx)
			}
		}
	}()
}

// Stop stops background caching gracefully. It is safe to call before Start,
// after Start, and more than once: cancellation unblocks any in-flight probe,
// the stop channel is closed exactly once, and only then does it wait.
func (cm *CacheManager) Stop() {
	if cm.cancel != nil {
		cm.cancel()
	}
	cm.stopOnce.Do(func() { close(cm.stop) })
	cm.wg.Wait()
}

// cacheAllHosts sweeps every host once. It is a no-op if a previous sweep is
// still in flight, and it never holds cm.mu while probing.
func (cm *CacheManager) cacheAllHosts(ctx context.Context) {
	if cm.store == nil {
		return
	}
	if !cm.inFlight.CompareAndSwap(false, true) {
		return
	}
	defer cm.inFlight.Store(false)

	// Get all hosts from cache
	hosts, err := cm.store.GetAllHosts()
	if err != nil {
		log.Printf("cache: failed to get hosts: %v", err)
		return
	}

	// Drop bookkeeping for hosts that disappeared from the store so the map
	// cannot grow without bound over the process lifetime.
	cm.pruneLastUpdate(hosts)

	for _, host := range hosts {
		if ctx.Err() != nil {
			return
		}
		nodeID := host.ID
		now := cm.now()
		if cm.shouldSkip(nodeID, now) {
			continue
		}
		cm.markAttempt(nodeID, now)

		// Probe and cache plugins/modules
		if err := cm.cachePlugins(ctx, nodeID); err != nil {
			cm.markBackoff(nodeID, cm.now())
		}
	}
}

// pruneLastUpdate deletes lastUpdate entries whose host is no longer in the store.
func (cm *CacheManager) pruneLastUpdate(hosts []hostcache.NodeRecord) {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	live := make(map[string]struct{}, len(hosts))
	for _, host := range hosts {
		live[host.ID] = struct{}{}
	}
	for id := range cm.lastUpdate {
		if _, ok := live[id]; !ok {
			delete(cm.lastUpdate, id)
		}
	}
}

// shouldSkip reports whether nodeID is still inside its freshness/backoff window.
func (cm *CacheManager) shouldSkip(nodeID string, now time.Time) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	next, ok := cm.lastUpdate[nodeID]
	return ok && now.Before(next)
}

// markAttempt records a successful scheduling slot for nodeID.
func (cm *CacheManager) markAttempt(nodeID string, now time.Time) {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cm.lastUpdate[nodeID] = now.Add(freshWindow)
}

// markBackoff parks nodeID for the backoff window after a failure.
func (cm *CacheManager) markBackoff(nodeID string, now time.Time) {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cm.lastUpdate[nodeID] = now.Add(hostBackoff)
}

func (cm *CacheManager) cachePlugins(ctx context.Context, nodeID string) error {
	// Defensive: a manager constructed without resolvers (e.g. a store-less
	// plugin API) must no-op rather than nil-panic on its tick.
	if cm.nodeResolver == nil || cm.runnerResolver == nil || cm.cache == nil {
		return nil
	}
	facts, ok, err := cm.nodeResolver.ResolveNode(nodeID)
	if err != nil {
		log.Printf("cache: failed to resolve facts for %s: %v", nodeID, err)
		return err
	}
	if !ok {
		log.Printf("cache: host %s not found", nodeID)
		return fmt.Errorf("cache: host %s not found", nodeID)
	}

	runner, err := cm.runnerResolver.ResolveRunner(ctx, facts)
	if err != nil {
		log.Printf("cache: failed to resolve runner for %s: %v", nodeID, err)
		return err
	}

	listPlugins := cm.listPlugins
	if listPlugins == nil {
		listPlugins = plugin.List
	}

	// Keep probing the remaining plugins after one fails (their results are
	// still cached), but report the failure so the host backs off.
	var probeErr error
	for _, p := range listPlugins() {
		if err := ctx.Err(); err != nil {
			return err
		}

		meta := p.Meta()
		isCompat := p.Compatible(facts)

		if !isCompat {
			continue
		}

		// Respect cache TTLs instead of re-probing fresh entries on every
		// tick. A cached detection still feeds the section refresh below.
		det, cached := cm.cache.Get(nodeID, meta.ID)
		if !cached {
			// Probe the plugin with a bounded timeout derived from the manager
			// lifecycle context so Stop aborts it promptly.
			probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
			var probeFailure error
			det, probeFailure = p.Probe(probeCtx, runner, facts)
			cancel()
			if probeFailure != nil {
				det = plugin.Detection{
					Detected: false,
					Status:   "ERROR",
					Error:    probeFailure.Error(),
				}
				if probeErr == nil {
					probeErr = probeFailure
				}
			}

			// Cache the detection result
			cm.cache.Set(nodeID, meta.ID, meta.Kind, det)

			// A capability found on the host may need controller-side Ansible
			// modules; install them now so the next playbook run just works.
			if det.Detected {
				plugin.EnsureCollectionsForDetection(p, det, facts)
			}
		}

		// Refresh the payload of section-writer plugins whether the detection
		// was fresh or cached. A refresh failure is not a host failure: it is
		// logged and must never park the host in backoff.
		if det.Detected && cm.sectionReader != nil {
			if _, err := cm.sectionReader(ctx, facts, runner, meta.ID); err != nil {
				log.Printf("cache: section refresh for %s on %s: %v", meta.ID, nodeID, err)
			}
		}
	}

	return probeErr
}

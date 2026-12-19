package cache

import (
	"sync/atomic"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin"
)

// TestStartSweepsAgainOnTick covers the ticker branch of the Start loop: after
// the initial synchronous sweep, each tick must trigger another sweep.
func TestStartSweepsAgainOnTick(t *testing.T) {
	store := newTestStore(t, "node-1")
	nr := &fakeNodeResolver{ok: true, facts: plugin.HostFacts{NodeID: "node-1"}}
	rr := &fakeRunnerResolver{}

	cm := newTestManager(t, store, nr, rr)
	cm.interval = time.Millisecond

	// Advance the fake clock on every read so the freshness window recorded by
	// one sweep never suppresses the next one.
	var reads atomic.Int64
	base := time.Unix(1_700_000_000, 0)
	cm.now = func() time.Time {
		return base.Add(time.Duration(reads.Add(1)) * 3 * time.Second)
	}

	cm.Start()
	t.Cleanup(cm.Stop)

	deadline := time.Now().Add(5 * time.Second)
	for reads.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("ticker sweep did not run: clock reads = %d, want >= 2", reads.Load())
		}
		time.Sleep(time.Millisecond)
	}
}

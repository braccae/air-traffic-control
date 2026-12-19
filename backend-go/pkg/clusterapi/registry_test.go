package clusterapi

import (
	"fmt"
	"testing"
)

func TestConnectionRegistrySnapshotEmpty(t *testing.T) {
	cr := NewConnectionRegistry()
	snap := cr.Snapshot()

	if snap.Total != 0 {
		t.Fatalf("expected zero total, got %d", snap.Total)
	}
	for _, kind := range []string{"websocket", "ssh", "winrm", "tailscale", "local"} {
		if _, ok := snap.ByKind[kind]; !ok {
			t.Fatalf("expected byKind entry for %q: %+v", kind, snap.ByKind)
		}
		if _, ok := snap.Details[kind]; !ok {
			t.Fatalf("expected details entry for %q: %+v", kind, snap.Details)
		}
	}
	if snap.UpdatedAt == 0 {
		t.Fatal("expected a non-zero updatedAt")
	}
}

func TestConnectionRegistryBeginReleaseAndIdempotency(t *testing.T) {
	cr := NewConnectionRegistry()

	releaseA := cr.Begin("ssh", "node-1")
	releaseB := cr.Begin("ssh", "node-1")
	releaseC := cr.Begin("ssh", "node-2")
	releaseLocal := cr.Begin("local", "")

	snap := cr.Snapshot()
	if snap.Total != 4 || snap.ByKind["ssh"] != 3 || snap.ByKind["local"] != 1 {
		t.Fatalf("unexpected snapshot after begins: %+v", snap)
	}
	details := snap.Details["ssh"]
	if len(details) != 2 {
		t.Fatalf("expected two ssh detail entries, got %+v", details)
	}
	seen := map[string]bool{}
	for _, d := range details {
		seen[d] = true
	}
	if !seen["node-1 x2"] || !seen["node-2"] {
		t.Fatalf("expected labelled details with multiplicity, got %+v", details)
	}
	if len(snap.Details["local"]) != 1 || snap.Details["local"][0] != "local" {
		t.Fatalf("expected empty label to default to kind, got %+v", snap.Details["local"])
	}

	releaseA()
	releaseA() // idempotent: the second call must be a no-op
	if got := cr.Snapshot().ByKind["ssh"]; got != 2 {
		t.Fatalf("expected double release to count once, got %d", got)
	}

	releaseB()
	releaseC()
	releaseLocal()
	final := cr.Snapshot()
	if final.Total != 0 || len(final.Details["ssh"]) != 0 {
		t.Fatalf("expected everything released, got %+v", final)
	}
}

func TestConnectionRegistryDetailsCap(t *testing.T) {
	cr := NewConnectionRegistry()
	releases := make([]func(), 0, 25)
	for i := 0; i < 25; i++ {
		releases = append(releases, cr.Begin("websocket", fmt.Sprintf("client-%02d", i)))
	}
	if got := len(cr.Snapshot().Details["websocket"]); got != 20 {
		t.Fatalf("expected details capped at 20, got %d", got)
	}
	for _, release := range releases {
		release()
	}
}

func TestConnectionRegistryReleaseDefensiveBranches(t *testing.T) {
	cr := &ConnectionRegistry{
		counts: map[string]int{"custom": 0},
		labels: map[string]map[string]int{},
	}

	release := cr.Begin("custom", "")
	if cr.labels["custom"]["custom"] != 1 {
		t.Fatalf("expected missing label map to be created, got %+v", cr.labels)
	}

	// Simulate state removed out from under the release closure so the
	// defensive guards in the cleanup path are exercised.
	cr.mu.Lock()
	cr.counts["custom"] = 0
	delete(cr.labels, "custom")
	cr.mu.Unlock()

	release()
	if cr.counts["custom"] != 0 {
		t.Fatalf("expected count to stay at zero, got %d", cr.counts["custom"])
	}
}

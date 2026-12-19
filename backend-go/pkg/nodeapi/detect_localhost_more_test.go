package nodeapi

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestEnsureLocalhostNodeErrorPaths(t *testing.T) {
	if err := EnsureLocalhostNode(Options{}); err != nil {
		t.Errorf("nil store = %v, want nil", err)
	}

	// A nil runner falls back to the local runner; a nil Now falls back to time.Now.
	store := newLocalhostTestStore(t)
	stubHostname(t, func() (string, error) { return "atc-host", nil })
	if err := EnsureLocalhostNode(Options{Store: store}); err != nil {
		t.Fatalf("EnsureLocalhostNode with defaults: %v", err)
	}
	// The second call finds the already-registered localhost node.
	if err := EnsureLocalhostNode(Options{Store: store, Runner: quietProbeRunner(), Now: fixedNow}); err != nil {
		t.Errorf("second EnsureLocalhostNode: %v", err)
	}

	// A failing probe falls back to minimal detection instead of aborting.
	probeStore := newLocalhostTestStore(t)
	failing := &stubRunner{runFn: func(_ context.Context, _ *Object, _ string, _ time.Duration) (string, error) {
		return "", errors.New("probe failed")
	}}
	if err := EnsureLocalhostNode(Options{Store: probeStore, Runner: failing, Now: fixedNow}); err != nil {
		t.Fatalf("EnsureLocalhostNode with failing probe: %v", err)
	}

	// Persistence failures are reported.
	upsertStore := newLocalhostTestStore(t)
	err := EnsureLocalhostNode(Options{
		Store:  &failingHostStore{Store: upsertStore, upsertHostErr: errors.New("disk full")},
		Runner: quietProbeRunner(),
		Now:    fixedNow,
	})
	if err == nil {
		t.Error("upsert failure must be reported")
	}
}

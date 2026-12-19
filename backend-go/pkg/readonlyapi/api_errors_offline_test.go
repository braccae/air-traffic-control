package readonlyapi

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestFindNodeStoreError pins the store-failure branch of findNode: a closed
// handle makes the hosts read fail instead of being reported as an empty
// inventory.
func TestFindNodeStoreError(t *testing.T) {
	store := openEmptyStore(t)
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	if _, err := (&API{store: store}).findNode("anything"); err == nil {
		t.Fatal("findNode on a closed store must fail")
	}
}

// TestFactsAndRunnerErrors pins both error exits of factsAndRunner: an unknown
// node id and a runner resolver failure.
func TestFactsAndRunnerErrors(t *testing.T) {
	ctx := context.Background()

	api := &API{resolver: fakeNodeResolver{ok: false}}
	if _, _, err := api.factsAndRunner(ctx, "missing"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown node error = %v, want not found", err)
	}

	api = &API{
		resolver:       fakeNodeResolver{facts: pluginFacts("linux"), ok: true},
		runnerResolver: fakeRunnerResolver{err: errors.New("no runner available")},
	}
	if _, _, err := api.factsAndRunner(ctx, "node-1"); err == nil || !strings.Contains(err.Error(), "no runner available") {
		t.Fatalf("runner error = %v, want resolver failure", err)
	}
}

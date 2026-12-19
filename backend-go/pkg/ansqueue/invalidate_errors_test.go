package ansqueue

import (
	"path/filepath"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

// TestCacheInvalidatorStoreErrors: a broken cache handle must surface through
// every invalidation branch instead of being swallowed.
func TestCacheInvalidatorStoreErrors(t *testing.T) {
	cache, err := hostcache.Open(filepath.Join(t.TempDir(), "cache.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()
	if err := cache.SQLDB().Close(); err != nil {
		t.Fatal(err)
	}

	inv := NewCacheInvalidator(cache)
	for _, category := range []string{
		"something-new", // invalidate every section
		"network",       // mapped sections
		"container",     // container row
		"telemetry",     // telemetry row only
	} {
		if err := inv.InvalidateForTask(Task{TargetNodeID: "node-x", Category: category}); err == nil {
			t.Errorf("category %q: expected a store error", category)
		}
	}
}

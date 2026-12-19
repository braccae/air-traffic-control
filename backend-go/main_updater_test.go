package main

import (
	"errors"
	"testing"
	"time"
)

// TestHostDataUpdater_BacksUpOnTick covers the ticker branch (not just the
// immediate startup backup and the final stop backup): with a short interval
// the store must be backed up repeatedly, and a failing backup must not kill
// the loop.
func TestHostDataUpdater_BacksUpOnTick(t *testing.T) {
	store := &mockBackupStore{err: errors.New("tick backup failed")}
	updater := NewHostDataUpdater(10 * time.Millisecond)
	updater.SetStore(store)
	updater.Start()

	deadline := time.Now().Add(2 * time.Second)
	for store.calls.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	updater.Stop()

	if got := store.calls.Load(); got < 3 {
		t.Fatalf("Backup called %d times, want at least 3 (start, tick, stop)", got)
	}
}

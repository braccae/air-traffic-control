package hostcache

import (
	"path/filepath"
	"testing"
)

// requireErrorNotPanic runs fn and fails when it panics or returns a nil error.
// Recovering keeps the regression readable: without the fix every case below
// panics on a nil *sql.DB instead of returning an error.
func requireErrorNotPanic(t *testing.T, name string, fn func() error) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("%s panicked after Close: %v", name, r)
		}
	}()
	if err := fn(); err == nil {
		t.Errorf("%s returned a nil error after Close", name)
	}
}

// TestStoreUseAfterCloseReturnsErrors is the regression test for the
// use-after-Close nil-pointer panic: Close used to nil the handle, so every
// query method dereferenced a nil *sql.DB. Reads and writes must now report the
// closed database as an error.
func TestStoreUseAfterCloseReturnsErrors(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	requireNoError(t, err, "Open")
	requireNoError(t, store.Close(), "Close")

	requireErrorNotPanic(t, "GetAllTasks", func() error {
		_, err := store.GetAllTasks(0)
		return err
	})
	requireErrorNotPanic(t, "GetHostByID", func() error {
		_, _, err := store.GetHostByID("node-1")
		return err
	})
	requireErrorNotPanic(t, "GetHostTelemetry", func() error {
		_, _, err := store.GetHostTelemetry("node-1")
		return err
	})
	requireErrorNotPanic(t, "SaveTask", func() error {
		return store.SaveTask(Task{ID: "task-1"})
	})
	requireErrorNotPanic(t, "UpsertHost", func() error {
		return store.UpsertHost(NodeRecord{ID: "node-1", Name: "node-1"})
	})
}

// TestStoreCloseIdempotent covers a repeated Close on an opened store.
func TestStoreCloseIdempotent(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	requireNoError(t, err, "Open")
	requireNoError(t, store.Close(), "first Close")
	requireNoError(t, store.Close(), "second Close")
}

// TestZeroValueStoreClose keeps the documented zero-value behaviour: a Store
// that was never opened closes as a no-op, repeatedly.
func TestZeroValueStoreClose(t *testing.T) {
	var store Store
	requireNoError(t, store.Close(), "Close on zero-value Store")
	requireNoError(t, store.Close(), "second Close on zero-value Store")
}

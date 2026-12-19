package nodeapi

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

// stubHostname replaces hostnameFn for the duration of a test and restores the
// real os.Hostname implementation via t.Cleanup.
func stubHostname(t *testing.T, fn func() (string, error)) {
	t.Helper()
	prev := hostnameFn
	hostnameFn = fn
	t.Cleanup(func() { hostnameFn = prev })
}

// newLocalhostTestStore opens an isolated temp-dir host cache for a test.
func newLocalhostTestStore(t *testing.T) *hostcache.Store {
	t.Helper()
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// quietProbeRunner fakes the hardware probe so no real command is executed.
func quietProbeRunner() CommandRunner {
	return &stubRunner{
		runFn: func(ctx context.Context, node *Object, command string, timeout time.Duration) (string, error) {
			return "", nil
		},
	}
}

func TestEnsureLocalhostNodeHostname(t *testing.T) {
	fixedNow := func() time.Time { return time.UnixMilli(1700000000000) }

	t.Run("uses the detected hostname for shortName and name", func(t *testing.T) {
		stubHostname(t, func() (string, error) { return "atc-host", nil })
		store := newLocalhostTestStore(t)

		if err := EnsureLocalhostNode(Options{Store: store, Runner: quietProbeRunner(), Now: fixedNow}); err != nil {
			t.Fatalf("EnsureLocalhostNode: %v", err)
		}

		rec, found, err := store.GetHostByID("node-localhost")
		if err != nil || !found {
			t.Fatalf("expected node-localhost persisted, found=%v err=%v", found, err)
		}
		if rec.ShortName != "atc-host" {
			t.Errorf("ShortName = %q, want %q", rec.ShortName, "atc-host")
		}
		if rec.Name != "atc-host (local)" {
			t.Errorf("Name = %q, want %q", rec.Name, "atc-host (local)")
		}
	})

	t.Run("falls back to localhost when the hostname lookup errors", func(t *testing.T) {
		stubHostname(t, func() (string, error) { return "", errors.New("hostname unavailable") })
		store := newLocalhostTestStore(t)

		if err := EnsureLocalhostNode(Options{Store: store, Runner: quietProbeRunner(), Now: fixedNow}); err != nil {
			t.Fatalf("EnsureLocalhostNode: %v", err)
		}

		rec, found, err := store.GetHostByID("node-localhost")
		if err != nil || !found {
			t.Fatalf("expected node-localhost persisted, found=%v err=%v", found, err)
		}
		if rec.ShortName != "localhost" {
			t.Errorf("ShortName = %q, want %q", rec.ShortName, "localhost")
		}
	})

	t.Run("falls back to localhost when the hostname is empty", func(t *testing.T) {
		stubHostname(t, func() (string, error) { return "", nil })
		store := newLocalhostTestStore(t)

		if err := EnsureLocalhostNode(Options{Store: store, Runner: quietProbeRunner(), Now: fixedNow}); err != nil {
			t.Fatalf("EnsureLocalhostNode: %v", err)
		}

		rec, found, err := store.GetHostByID("node-localhost")
		if err != nil || !found {
			t.Fatalf("expected node-localhost persisted, found=%v err=%v", found, err)
		}
		if rec.ShortName != "localhost" {
			t.Errorf("ShortName = %q, want %q", rec.ShortName, "localhost")
		}
	})
}

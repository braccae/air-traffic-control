package rcloneapi

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/plugin"
)

// stubPluginBase satisfies plugin.Plugin so the stubs below only have to add
// the optional interfaces a given branch needs.
type stubPluginBase struct{}

func (stubPluginBase) Meta() plugin.Meta {
	return plugin.Meta{ID: "mount/rclone", Kind: plugin.KindMount, Name: "rclone"}
}

func (stubPluginBase) Compatible(plugin.HostFacts) bool { return true }

func (stubPluginBase) Requirements() plugin.Requirements { return plugin.Requirements{} }

func (stubPluginBase) Probe(context.Context, plugin.Runner, plugin.HostFacts) (plugin.Detection, error) {
	return plugin.Detection{Detected: true}, nil
}

// nonActorStub is a registered mount/rclone that does not implement plugin.Actor.
type nonActorStub struct{ stubPluginBase }

// failingActorStub implements plugin.Actor but always fails to compile.
type failingActorStub struct {
	stubPluginBase
	err error
}

func (failingActorStub) Actions() []plugin.ActionSpec { return nil }

func (s failingActorStub) Compile(plugin.HostFacts, string, map[string]any) (plugin.TaskSpec, error) {
	return plugin.TaskSpec{}, s.err
}

// swapRegisteredPlugin replaces the process-wide plugin registered under id for
// the duration of the test and restores the original with t.Cleanup. The plugin
// package exposes no removal API, so this reaches its registry map directly
// while holding the registry's own lock. A nil replacement removes the entry.
func swapRegisteredPlugin(t *testing.T, id string, replacement plugin.Plugin) {
	t.Helper()
	reg := reflect.ValueOf(plugin.DefaultRegistry()).Elem()
	muField := reg.FieldByName("mu")
	pluginsField := reg.FieldByName("plugins")
	if !muField.IsValid() || !pluginsField.IsValid() {
		t.Fatalf("plugin registry layout changed: mu valid=%v, plugins valid=%v", muField.IsValid(), pluginsField.IsValid())
	}
	mu := (*sync.RWMutex)(unsafe.Pointer(muField.UnsafeAddr()))
	plugins := (*map[string]plugin.Plugin)(unsafe.Pointer(pluginsField.UnsafeAddr()))

	apply := func(p plugin.Plugin, present bool) {
		if present {
			(*plugins)[id] = p
		} else {
			delete(*plugins, id)
		}
	}

	mu.Lock()
	original, had := (*plugins)[id]
	apply(replacement, replacement != nil)
	mu.Unlock()

	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		apply(original, had)
	})
}

// TestHandleRemoteSubtreeInstallPluginBranches covers the three registry
// outcomes of the install handler: mount/rclone missing, present but not an
// Actor, and an Actor whose Compile fails.
func TestHandleRemoteSubtreeInstallPluginBranches(t *testing.T) {
	api, store, _, _ := setupTestRcloneAPI(t)
	mux := newTestMux(t, api)

	if err := store.UpsertHost(hostcache.NodeRecord{
		ID: "node-1", Name: "test-node", ShortName: "test-node", IP: "192.168.1.100", Status: "ONLINE",
	}); err != nil {
		t.Fatalf("seed node: %v", err)
	}
	if err := store.UpsertRcloneRemote(hostcache.RcloneRemote{
		ID: "r-local", Name: "local-remote", Provider: "local", Type: "local", ConfigJSON: `{}`,
	}); err != nil {
		t.Fatalf("seed remote: %v", err)
	}

	install := func() (int, string) {
		rec := doRequest(mux, http.MethodPost, "/api/rclone/remotes/r-local/install", `{"nodeId":"node-1"}`)
		msg, _ := decodeBody(t, rec)["error"].(string)
		return rec.Code, msg
	}

	t.Run("plugin not registered", func(t *testing.T) {
		swapRegisteredPlugin(t, "mount/rclone", nil)
		status, msg := install()
		if status != http.StatusBadGateway || !strings.Contains(msg, "not registered") {
			t.Fatalf("install = %d %q, want 502 naming the missing plugin", status, msg)
		}
	})

	t.Run("plugin is not an actor", func(t *testing.T) {
		swapRegisteredPlugin(t, "mount/rclone", nonActorStub{})
		status, msg := install()
		if status != http.StatusBadGateway || !strings.Contains(msg, "does not implement Actor") {
			t.Fatalf("install = %d %q, want 502 naming the missing Actor interface", status, msg)
		}
	})

	t.Run("actor compile error", func(t *testing.T) {
		swapRegisteredPlugin(t, "mount/rclone", failingActorStub{err: errors.New("compile boom")})
		status, msg := install()
		if status != http.StatusBadGateway || !strings.Contains(msg, "compile boom") {
			t.Fatalf("install = %d %q, want 502 carrying the compile error", status, msg)
		}
	})
}

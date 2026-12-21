package plugin_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/logs/wineventlog"
)

// compatNodeResolver extends the shared linux fixture with a Windows node and
// a node whose OS family is unknown (empty), which must not count as
// incompatible.
func compatNodeResolver() *memoryNodeResolver {
	res := newMemoryNodeResolver()
	res.nodes["node-windows"] = plugin.HostFacts{NodeID: "node-windows", OSFamily: "windows"}
	res.nodes["node-unknown-os"] = plugin.HostFacts{NodeID: "node-unknown-os"}
	return res
}

func TestAPI_PluginHandlersHonorHostCompatibility(t *testing.T) {
	var readCalls, compileCalls, queryCalls int
	windowsOnly := func(h plugin.HostFacts) bool { return h.OSFamily == "windows" }

	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, &fakeReaderPlugin{
		fakePlugin: fakePlugin{
			meta:         plugin.Meta{ID: "demo/win-read", Kind: "demo", Name: "win-read"},
			compatibleFn: windowsOnly,
		},
		readFn: func(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
			readCalls++
			return map[string]string{"status": "ok"}, nil
		},
	})
	mustRegisterPlugin(t, reg, &fakeActorPlugin{
		fakePlugin: fakePlugin{
			meta:         plugin.Meta{ID: "demo/win-action", Kind: "demo", Name: "win-action"},
			compatibleFn: windowsOnly,
		},
		actions: []plugin.ActionSpec{{Name: "run"}},
		compileFn: func(h plugin.HostFacts, action string, opts map[string]any) (plugin.TaskSpec, error) {
			compileCalls++
			return plugin.TaskSpec{Name: action}, nil
		},
	})
	mustRegisterPlugin(t, reg, &fakeQuerierPlugin{
		fakePlugin: fakePlugin{
			meta:         plugin.Meta{ID: "demo/win-query", Kind: "demo", Name: "win-query"},
			compatibleFn: windowsOnly,
		},
		queryFn: func(ctx context.Context, r plugin.Runner, h plugin.HostFacts, req plugin.QueryRequest) (plugin.QueryResult, error) {
			queryCalls++
			return plugin.QueryResult{Engine: req.Engine, Driver: "go", Raw: "ok"}, nil
		},
	})

	api := newHandlerAPI(t, reg, compatNodeResolver(), &staticRunnerResolver{})
	mux := newHandlerMux(t, api)

	get := func(node, pluginPath string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/nodes/"+node+"/plugins/"+pluginPath, nil))
		return rec
	}
	post := func(node, pluginPath, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/nodes/"+node+"/plugins/"+pluginPath, strings.NewReader(body)))
		return rec
	}
	assertRefused := func(t *testing.T, rec *httptest.ResponseRecorder, pluginID string) {
		t.Helper()
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d, want 400: %s", pluginID, rec.Code, rec.Body.String())
		}
		want := "plugin " + pluginID + " is not supported on this host (linux)\n"
		if rec.Body.String() != want {
			t.Fatalf("body = %q, want %q", rec.Body.String(), want)
		}
	}

	t.Run("incompatible host refuses read, action and query", func(t *testing.T) {
		readCalls, compileCalls, queryCalls = 0, 0, 0
		assertRefused(t, get("node-test-1", "demo/win-read"), "demo/win-read")
		assertRefused(t, post("node-test-1", "demo/win-action/actions/run", `{}`), "demo/win-action")
		assertRefused(t, post("node-test-1", "demo/win-query/query", `{"query":"x"}`), "demo/win-query")
		if readCalls != 0 || compileCalls != 0 || queryCalls != 0 {
			t.Fatalf("plugin methods ran on an incompatible host: read=%d compile=%d query=%d", readCalls, compileCalls, queryCalls)
		}
	})

	t.Run("unknown OS family keeps the old behavior", func(t *testing.T) {
		readCalls, compileCalls, queryCalls = 0, 0, 0
		if rec := get("node-unknown-os", "demo/win-read"); rec.Code != http.StatusOK {
			t.Fatalf("read on unknown OS = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if rec := post("node-unknown-os", "demo/win-action/actions/run", `{}`); rec.Code != http.StatusOK {
			t.Fatalf("action on unknown OS = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if rec := post("node-unknown-os", "demo/win-query/query", `{"query":"x"}`); rec.Code != http.StatusOK {
			t.Fatalf("query on unknown OS = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if readCalls != 1 || compileCalls != 1 || queryCalls != 1 {
			t.Fatalf("plugin methods not called exactly once: read=%d compile=%d query=%d", readCalls, compileCalls, queryCalls)
		}
	})

	t.Run("compatible host still runs read, action and query", func(t *testing.T) {
		readCalls, compileCalls, queryCalls = 0, 0, 0
		if rec := get("node-windows", "demo/win-read"); rec.Code != http.StatusOK {
			t.Fatalf("read on compatible host = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if rec := post("node-windows", "demo/win-action/actions/run", `{}`); rec.Code != http.StatusOK {
			t.Fatalf("action on compatible host = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if rec := post("node-windows", "demo/win-query/query", `{"query":"x"}`); rec.Code != http.StatusOK {
			t.Fatalf("query on compatible host = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if readCalls != 1 || compileCalls != 1 || queryCalls != 1 {
			t.Fatalf("plugin methods called %d/%d/%d times, want 1/1/1", readCalls, compileCalls, queryCalls)
		}
	})
}

// TestAPI_PluginReadRefusesWineventlogOnLinux pins the real plugin that
// motivated the guard: its compatible check requires Windows.
func TestAPI_PluginReadRefusesWineventlogOnLinux(t *testing.T) {
	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, wineventlog.New())
	mux := newHandlerMux(t, newHandlerAPI(t, reg, newMemoryNodeResolver(), &staticRunnerResolver{}))

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/nodes/node-test-1/plugins/logs/wineventlog", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("GET wineventlog on linux = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	want := "plugin logs/wineventlog is not supported on this host (linux)\n"
	if rec.Body.String() != want {
		t.Fatalf("body = %q, want %q", rec.Body.String(), want)
	}
}

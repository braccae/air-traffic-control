package plugin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// errorRunner always fails, exercising the exec handler's failure envelope.
type errorRunner struct{ err error }

func (r *errorRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	return "partial output", r.err
}

// fakeQuerierPlugin implements plugin.Querier on top of fakePlugin.
type fakeQuerierPlugin struct {
	fakePlugin
	queryFn func(ctx context.Context, r plugin.Runner, h plugin.HostFacts, req plugin.QueryRequest) (plugin.QueryResult, error)
}

func (p *fakeQuerierPlugin) Query(ctx context.Context, r plugin.Runner, h plugin.HostFacts, req plugin.QueryRequest) (plugin.QueryResult, error) {
	if p.queryFn != nil {
		return p.queryFn(ctx, r, h, req)
	}
	return plugin.QueryResult{Engine: req.Engine, Driver: "go", Raw: "ok"}, nil
}

func newHandlerAPI(t *testing.T, reg *plugin.Registry, nodeRes plugin.NodeResolver, runnerRes plugin.RunnerResolver) *plugin.API {
	t.Helper()
	store, err := plugin.NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return plugin.NewAPI(plugin.APIOptions{
		Registry:       reg,
		NodeResolver:   nodeRes,
		RunnerResolver: runnerRes,
		SettingsStore:  store,
	})
}

func mustRegisterPlugin(t *testing.T, reg *plugin.Registry, p plugin.Plugin) {
	t.Helper()
	if err := reg.Register(p); err != nil {
		t.Fatalf("register %s: %v", p.Meta().ID, err)
	}
}

func newHandlerMux(t *testing.T, api *plugin.API) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	api.RegisterRoutes(mux)
	return mux
}

func TestAPI_ListPluginsMethodNotAllowedAndWrapper(t *testing.T) {
	api := newHandlerAPI(t, nil, newMemoryNodeResolver(), &staticRunnerResolver{})
	mux := newHandlerMux(t, api)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/plugins = %d, want 405", rec.Code)
	}

	// The exported wrapper bypasses the mux and serves the same handler.
	rec = httptest.NewRecorder()
	api.HandleListPlugins(rec, httptest.NewRequest(http.MethodGet, "/api/plugins", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("HandleListPlugins = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

func TestAPI_NodeRoutesHandlerDirect(t *testing.T) {
	api := newHandlerAPI(t, nil, newMemoryNodeResolver(), &staticRunnerResolver{})
	h := api.NodeRoutesHandler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/nodes/node-test-1/plugins", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET node plugins = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/nodes/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /api/nodes/ = %d, want 404", rec.Code)
	}
}

func TestAPI_NodeRoutesUnmatchedCombinations(t *testing.T) {
	api := newHandlerAPI(t, nil, newMemoryNodeResolver(), &staticRunnerResolver{})
	mux := newHandlerMux(t, api)

	cases := []struct{ method, path string }{
		{http.MethodPost, "/api/nodes/node-test-1/plugins"},
		{http.MethodPost, "/api/nodes/node-test-1/plugins/storage/zfs"},
		{http.MethodGet, "/api/nodes/node-test-1/plugins/storage/zfs/query"},
		{http.MethodGet, "/api/nodes/node-test-1/plugins/storage/zfs/actions/scrub"},
		{http.MethodGet, "/api/nodes/node-test-1/unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s %s = %d, want 404", tc.method, tc.path, rec.Code)
			}
		})
	}
}

func TestAPI_NodeExec(t *testing.T) {
	api := newHandlerAPI(t, nil, newMemoryNodeResolver(), &staticRunnerResolver{
		runner: &dummyRunner{responses: map[string]string{"uptime": "up 3 days"}},
	})
	mux := newHandlerMux(t, api)

	post := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/nodes/node-test-1/exec", strings.NewReader(body)))
		return rec
	}

	if rec := post("not json"); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid body = %d, want 400", rec.Code)
	}
	if rec := post(`{"command":"   "}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty command = %d, want 400", rec.Code)
	}
	if rec := post(`{"command":"uptime"}`); rec.Code != http.StatusOK {
		t.Fatalf("exec = %d, want 200: %s", rec.Code, rec.Body.String())
	} else {
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode exec response: %v", err)
		}
		if out["success"] != true || !strings.Contains(out["stdout"].(string), "up 3 days") {
			t.Fatalf("unexpected exec response: %v", out)
		}
	}

	missing := newHandlerAPI(t, nil, newMemoryNodeResolver(), &staticRunnerResolver{})
	rec := httptest.NewRecorder()
	newHandlerMux(t, missing).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/nodes/node-missing/exec", strings.NewReader(`{"command":"uptime"}`)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown node exec = %d, want 404", rec.Code)
	}

	failing := newHandlerAPI(t, nil, newMemoryNodeResolver(), &staticRunnerResolver{runner: &errorRunner{err: errors.New("exec boom")}})
	rec = httptest.NewRecorder()
	newHandlerMux(t, failing).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/nodes/node-test-1/exec", strings.NewReader(`{"command":"uptime"}`)))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("failing exec = %d, want 500", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "exec boom") {
		t.Fatalf("failing exec body = %s, want the runner error", rec.Body.String())
	}
}

func TestAPI_PluginReadBranches(t *testing.T) {
	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, &fakePlugin{
		meta: plugin.Meta{ID: "demo/plain", Kind: "demo", Name: "plain"},
	})
	mustRegisterPlugin(t, reg, &fakeReaderPlugin{
		fakePlugin: fakePlugin{meta: plugin.Meta{ID: "demo/read-fail", Kind: "demo", Name: "read-fail"}},
		readFn: func(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
			return nil, errors.New("read boom")
		},
	})
	mustRegisterPlugin(t, reg, &fakeReaderPlugin{
		fakePlugin: fakePlugin{meta: plugin.Meta{ID: "demo/read-invalid", Kind: "demo", Name: "read-invalid"}},
		readFn: func(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
			return nil, fmt.Errorf("invalid Windows event log name %q: %w", "No Such Log!", plugin.ErrInvalidInput)
		},
	})
	mustRegisterPlugin(t, reg, &fakeReaderPlugin{
		fakePlugin: fakePlugin{meta: plugin.Meta{ID: "demo/read-ok", Kind: "demo", Name: "read-ok"}},
	})
	api := newHandlerAPI(t, reg, newMemoryNodeResolver(), &staticRunnerResolver{})
	mux := newHandlerMux(t, api)

	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}

	if rec := get("/api/nodes/node-test-1/plugins/demo/missing"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown plugin read = %d, want 404", rec.Code)
	}
	if rec := get("/api/nodes/node-test-1/plugins/demo/plain"); rec.Code != http.StatusBadRequest {
		t.Fatalf("non-reader read = %d, want 400", rec.Code)
	}
	if rec := get("/api/nodes/node-test-1/plugins/demo/read-fail"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("failing read = %d, want 500", rec.Code)
	}
	// Invalid operator input is a client error, not a server failure.
	if rec := get("/api/nodes/node-test-1/plugins/demo/read-invalid"); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid-input read = %d, want 400: %s", rec.Code, rec.Body.String())
	} else if !strings.Contains(rec.Body.String(), "No Such Log!") {
		t.Fatalf("invalid-input body = %q, want the validation text", rec.Body.String())
	}
	if rec := get("/api/nodes/node-missing/plugins/demo/read-ok"); rec.Code != http.StatusNotFound {
		t.Fatalf("read on unknown node = %d, want 404", rec.Code)
	}
	if rec := get("/api/nodes/node-test-1/plugins/demo/read-ok"); rec.Code != http.StatusOK {
		t.Fatalf("read = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

func TestAPI_PluginActionBranches(t *testing.T) {
	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, &fakePlugin{meta: plugin.Meta{ID: "demo/plain", Kind: "demo", Name: "plain"}})
	mustRegisterPlugin(t, reg, &fakeActorPlugin{
		fakePlugin: fakePlugin{meta: plugin.Meta{ID: "demo/actor", Kind: "demo", Name: "actor"}},
		actions: []plugin.ActionSpec{{
			Name:    "run",
			Options: []plugin.OptionSchema{{Name: "pool", Required: true}},
		}},
	})
	mustRegisterPlugin(t, reg, &fakeActorPlugin{
		fakePlugin: fakePlugin{meta: plugin.Meta{ID: "demo/failing", Kind: "demo", Name: "failing"}},
		actions:    []plugin.ActionSpec{{Name: "run"}},
		compileFn: func(h plugin.HostFacts, action string, opts map[string]any) (plugin.TaskSpec, error) {
			return plugin.TaskSpec{}, errors.New("compile boom")
		},
	})
	api := newHandlerAPI(t, reg, newMemoryNodeResolver(), &staticRunnerResolver{})
	mux := newHandlerMux(t, api)

	post := func(path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		return rec
	}

	cases := []struct {
		name string
		path string
		body string
		want int
	}{
		{"unknown plugin", "/api/nodes/node-test-1/plugins/demo/missing/actions/run", `{}`, http.StatusNotFound},
		{"not an actor", "/api/nodes/node-test-1/plugins/demo/plain/actions/run", `{}`, http.StatusBadRequest},
		{"unsupported action", "/api/nodes/node-test-1/plugins/demo/actor/actions/nope", `{}`, http.StatusBadRequest},
		{"missing required option", "/api/nodes/node-test-1/plugins/demo/actor/actions/run", `{"options":{}}`, http.StatusBadRequest},
		{"compile failure", "/api/nodes/node-test-1/plugins/demo/failing/actions/run", `{}`, http.StatusBadRequest},
		{"unknown node", "/api/nodes/node-missing/plugins/demo/actor/actions/run", `{"options":{"pool":"tank"}}`, http.StatusNotFound},
		{"options envelope", "/api/nodes/node-test-1/plugins/demo/actor/actions/run", `{"options":{"pool":"tank"}}`, http.StatusOK},
		{"flat options", "/api/nodes/node-test-1/plugins/demo/actor/actions/run", `{"pool":"tank"}`, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := post(tc.path, tc.body)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

func TestAPI_PluginQueryBranches(t *testing.T) {
	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, &fakePlugin{meta: plugin.Meta{ID: "demo/plain", Kind: "demo", Name: "plain"}})
	mustRegisterPlugin(t, reg, &fakeQuerierPlugin{
		fakePlugin: fakePlugin{meta: plugin.Meta{ID: "demo/querier", Kind: "demo", Name: "querier"}},
	})
	mustRegisterPlugin(t, reg, &fakeQuerierPlugin{
		fakePlugin: fakePlugin{meta: plugin.Meta{ID: "demo/query-fail", Kind: "demo", Name: "query-fail"}},
		queryFn: func(ctx context.Context, r plugin.Runner, h plugin.HostFacts, req plugin.QueryRequest) (plugin.QueryResult, error) {
			return plugin.QueryResult{}, errors.New("query boom")
		},
	})
	api := newHandlerAPI(t, reg, newMemoryNodeResolver(), &staticRunnerResolver{})
	mux := newHandlerMux(t, api)

	post := func(path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		return rec
	}

	if rec := post("/api/nodes/node-test-1/plugins/demo/missing/query", `{"query":"x"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown plugin query = %d, want 404", rec.Code)
	}
	if rec := post("/api/nodes/node-test-1/plugins/demo/plain/query", `{"query":"x"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("non-querier query = %d, want 400", rec.Code)
	}
	if rec := post("/api/nodes/node-test-1/plugins/demo/querier/query", `{not json`); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid query body = %d, want 400", rec.Code)
	}
	if rec := post("/api/nodes/node-missing/plugins/demo/querier/query", `{"query":"x"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("query on unknown node = %d, want 404", rec.Code)
	}
	rec := post("/api/nodes/node-test-1/plugins/demo/querier/query", `{"engine":"postgres","query":"select 1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("query = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var ok plugin.QueryResult
	if err := json.Unmarshal(rec.Body.Bytes(), &ok); err != nil || ok.Driver != "go" {
		t.Fatalf("unexpected query result: %+v (err=%v)", ok, err)
	}

	rec = post("/api/nodes/node-test-1/plugins/demo/query-fail/query", `{"engine":"postgres","query":"select 1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("fallback query = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var fallback plugin.QueryResult
	if err := json.Unmarshal(rec.Body.Bytes(), &fallback); err != nil {
		t.Fatalf("decode fallback: %v", err)
	}
	if fallback.Fallback != "cli" || fallback.Driver != "go" || fallback.Engine != "postgres" || fallback.Error == "" {
		t.Fatalf("unexpected fallback result: %+v", fallback)
	}
}

func TestAPI_SettingsRouteEdges(t *testing.T) {
	api, store := newSettingsAPI(t)
	mux := newHandlerMux(t, api)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/settings/pages", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/settings/pages = %d, want 405", rec.Code)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/settings/pages/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /api/settings/pages/ = %d, want 404", rec.Code)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/settings/pages/demo/alpha", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE settings page = %d, want 405", rec.Code)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/settings/pages/demo/alpha", strings.NewReader("not json")))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT invalid body = %d, want 400", rec.Code)
	}

	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/settings/pages", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET settings list with closed store = %d, want 500", rec.Code)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/settings/pages/demo/alpha", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET settings page with closed store = %d, want 500", rec.Code)
	}

	body, _ := json.Marshal(plugin.SettingsValuesBody{Values: map[string]any{"mode": "manual"}})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/settings/pages/demo/alpha", bytes.NewReader(body)))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("PUT settings with closed store = %d, want 500", rec.Code)
	}
}

func TestAPI_SettingsRouteWithoutStore(t *testing.T) {
	old := plugin.GlobalSettingsStore()
	t.Cleanup(func() { plugin.SetGlobalSettingsStore(old) })

	reg := plugin.NewRegistry()
	mustRegisterPlugin(t, reg, &fakeSettingsPlugin{
		fakePlugin: fakePlugin{meta: plugin.Meta{ID: "demo/alpha", Kind: "demo", Name: "alpha"}},
		page:       demoPage(),
	})
	// A database path whose parent directory does not exist keeps both the
	// SQLite node resolver and the settings store unwired.
	api := plugin.NewAPI(plugin.APIOptions{
		Registry: reg,
		DBPath:   filepath.Join(t.TempDir(), "missing", "hosts-cache.sqlite"),
	})
	mux := newHandlerMux(t, api)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/settings/pages/demo/alpha", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET without store = %d, want 200 (schema defaults): %s", rec.Code, rec.Body.String())
	}

	body, _ := json.Marshal(plugin.SettingsValuesBody{Values: map[string]any{"mode": "manual"}})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/settings/pages/demo/alpha", bytes.NewReader(body)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("PUT without store = %d, want 503", rec.Code)
	}
}

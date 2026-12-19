package readonlyapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/plugin"
)

// The offline handler tests drive the real Register mux and the real handlers,
// but plug in these fakes for the two seams the handlers already depend on
// (plugin.NodeResolver + plugin.RunnerResolver). No SSH, tsnet or host command
// ever runs.

type fakeNodeResolver struct {
	facts plugin.HostFacts
	ok    bool
	err   error
}

func (f fakeNodeResolver) ResolveNode(string) (plugin.HostFacts, bool, error) {
	return f.facts, f.ok, f.err
}

type fakeRunnerResolver struct {
	runner plugin.Runner
	err    error
}

func (f fakeRunnerResolver) ResolveRunner(context.Context, plugin.HostFacts) (plugin.Runner, error) {
	return f.runner, f.err
}

// fakeRunner answers every command through fn (or empty output when fn is nil)
// and records the commands so tests can assert which branch a handler took.
type fakeRunner struct {
	mu   sync.Mutex
	cmds []string
	fn   func(string) (string, error)
}

func (f *fakeRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	f.mu.Lock()
	f.cmds = append(f.cmds, cmd)
	f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if f.fn != nil {
		return f.fn(cmd)
	}
	return "", nil
}

func (f *fakeRunner) commands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.cmds...)
}

func pluginFacts(osFamily string) plugin.HostFacts {
	return plugin.HostFacts{NodeID: "node-1", OSFamily: osFamily, HostRoute: "127.0.0.1"}
}

// openEmptyStore returns a genuinely empty inventory. hostcache's ":memory:"
// DSN uses a shared cache, so every in-memory store in a test binary sees the
// same tables; a file-backed temp store keeps an empty inventory isolated.
func openEmptyStore(t *testing.T) *hostcache.Store {
	t.Helper()
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "empty.sqlite"))
	if err != nil {
		t.Fatalf("open empty store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// newHandlerAPI builds on testAPI's seeded node-1 store and wires a resolvable
// node plus the supplied runner.
func newHandlerAPI(t *testing.T, runner plugin.Runner) (*API, *hostcache.Store) {
	t.Helper()
	api, store := testAPI(t)
	api.resolver = fakeNodeResolver{facts: pluginFacts("linux"), ok: true}
	api.runnerResolver = fakeRunnerResolver{runner: runner}
	return api, store
}

// doRequest mounts the API on a real ServeMux (exercising Register) and serves
// one request.
func doRequest(t *testing.T, api *API, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(method, path, nil))
	return rr
}

func decodeBody(t *testing.T, rr *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body %q: %v", rr.Body.String(), err)
	}
	return body
}

func wantOK(t *testing.T, rr *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
	}
	return decodeBody(t, rr)
}

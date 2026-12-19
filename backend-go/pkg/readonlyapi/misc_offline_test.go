package readonlyapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/plugin"
)

func TestNewStoreRequiredAndResolverFallback(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("New without a store must fail")
	}

	store, err := hostcache.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// An explicit, non-existent DB path makes the SQLite resolver fail, so New
	// must fall back to the shared-store resolver instead of erroring out.
	api, err := New(Options{Store: store, DBPath: filepath.Join(t.TempDir(), "missing.sqlite")})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if api.resolver == nil {
		t.Fatal("fallback resolver not wired")
	}
	if _, ok := api.runnerResolver.(*plugin.DefaultRunnerResolver); !ok {
		t.Fatalf("runner resolver = %T, want *plugin.DefaultRunnerResolver", api.runnerResolver)
	}
}

func TestFindNodeMatching(t *testing.T) {
	api, _ := testAPI(t)
	for _, q := range []string{"", "node-1", "NODE-1", "n1", "N1.TS.NET", "100.64.0.10", "unknown"} {
		rec, err := api.findNode(q)
		if err != nil {
			t.Fatalf("findNode(%q): %v", q, err)
		}
		if rec.ID != "node-1" || rec.TailscaleHost != "n1.ts.net" {
			t.Fatalf("findNode(%q) = %+v", q, rec)
		}
	}

	empty := openEmptyStore(t)
	if _, err := (&API{store: empty}).findNode("anything"); err == nil {
		t.Fatal("findNode on an empty inventory must fail")
	}
}

func TestRunNodeCommandHonoursContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already done: the 8s budget must inherit the cancellation

	if _, err := runNodeCommand(ctx, &fakeRunner{}, "true"); !errors.Is(err, context.Canceled) {
		t.Fatalf("runNodeCommand error = %v, want context.Canceled", err)
	}
	if _, err := runNodeCommandTimeout(ctx, &fakeRunner{}, "true", 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("runNodeCommandTimeout error = %v, want context.Canceled", err)
	}
}

func TestSectionHelpersMalformedCache(t *testing.T) {
	api, store := testAPI(t)
	if err := store.UpsertHostSection("node-1", "bad", json.RawMessage(`{not json`)); err != nil {
		t.Fatalf("seed section: %v", err)
	}

	rr := httptest.NewRecorder()
	if api.sectionCachedResponse(rr, "node-1", "bad") {
		t.Fatal("malformed cached JSON must not be served")
	}
	if api.sectionIsFresh("node-1", "bad", true) {
		t.Fatal("refresh=true must never report a fresh section")
	}

	api.sectionResult(rr, "node-1", "good", map[string]any{"answer": 42})
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body["success"] != true || body["fromCache"] != false || body["answer"] != float64(42) {
		t.Fatalf("sectionResult envelope = %v", body)
	}
	if entry, ok, _ := store.GetHostSection("node-1", "good"); !ok || len(entry.DataJSON) == 0 {
		t.Fatal("sectionResult did not persist the payload")
	}
}

func TestSystemdUsersRouteRunnerError(t *testing.T) {
	api, _ := newHandlerAPI(t, &fakeRunner{fn: func(string) (string, error) {
		return "", errors.New("permission denied")
	}})
	rr := doRequest(t, api, http.MethodGet, "/api/nodes/node-1/systemd/users")
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rr.Code)
	}
	if body := decodeBody(t, rr); !strings.Contains(body["error"].(string), "permission denied") {
		t.Fatalf("body = %v", body)
	}
}

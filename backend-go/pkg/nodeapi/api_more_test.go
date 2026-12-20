package nodeapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/secrets"
)

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func TestNewRequiresStoreAndRunsLocalhostHook(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("New without a store must fail")
	}

	store := openRefreshStore(t)
	called := false
	api, err := New(Options{
		Store: store,
		EnsureLocalhost: func(Options) error {
			called = true
			return errors.New("ignored on purpose")
		},
	})
	if err != nil || api == nil || !called {
		t.Fatalf("New with EnsureLocalhost = %v, called=%v", err, called)
	}
}

func TestHandleNodesSubtreeEmptySubtree(t *testing.T) {
	store := openRefreshStore(t)
	api, err := New(Options{Store: store, Now: fixedNow})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	rec := httptest.NewRecorder()
	api.handleNodesSubtree(rec, httptest.NewRequest(http.MethodPost, "/api/nodes/", strings.NewReader(`{"id":"node-subtree","name":"Subtree Host"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/nodes/ = %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	api.handleNodesSubtree(rec, httptest.NewRequest(http.MethodGet, "/api/nodes/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/nodes/ = %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	api.handleNodesSubtree(rec, httptest.NewRequest(http.MethodGet, "/api/nodes/probe-host", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET probe-host = %d, want 404", rec.Code)
	}
}

func TestCreateAndUpdateBodyReadErrors(t *testing.T) {
	store := openRefreshStore(t)
	api := &API{store: store, now: fixedNow}
	seed := NewObject()
	seed.SetString("id", "node-read")
	seedNodeObject(t, store, seed)

	req := httptest.NewRequest(http.MethodPost, "/api/nodes", nil)
	req.Body = io.NopCloser(failingReader{})
	rec := httptest.NewRecorder()
	api.HandleCreate(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("create read error = %d, want 400", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPut, "/api/nodes/node-read", nil)
	req.Body = io.NopCloser(failingReader{})
	rec = httptest.NewRecorder()
	api.handleUpdate(rec, req, "node-read")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("update read error = %d, want 400", rec.Code)
	}
}

func TestVaultRefValidationOnCreateAndUpdate(t *testing.T) {
	secrets.SetDefault(secrets.NewResolver(secrets.Options{}))
	t.Cleanup(func() { secrets.SetDefault(nil) })

	store := openRefreshStore(t)
	api := &API{store: store, now: fixedNow}

	rec := httptest.NewRecorder()
	api.HandleCreate(rec, httptest.NewRequest(http.MethodPost, "/api/nodes", strings.NewReader(`{"id":"node-vault","vaultSecretId":"missing"}`)))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("create with unresolved vault ref = %d, want 422: %s", rec.Code, rec.Body.String())
	}

	seed := NewObject()
	seed.SetString("id", "node-vault")
	seedNodeObject(t, store, seed)
	rec = httptest.NewRecorder()
	api.handleUpdate(rec, httptest.NewRequest(http.MethodPut, "/api/nodes/node-vault", strings.NewReader(`{"vaultSecretId":"missing"}`)), "node-vault")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("update with unresolved vault ref = %d, want 422: %s", rec.Code, rec.Body.String())
	}
}

// corruptHostStore returns a record whose NodeJSON cannot be parsed, modelling
// a row written by an older or buggy version without touching SQLite.
type corruptHostStore struct {
	*hostcache.Store
	id string
}

func (s *corruptHostStore) GetHostByID(id string) (hostcache.NodeRecord, bool, error) {
	if id == s.id {
		return hostcache.NodeRecord{ID: id, NodeJSON: json.RawMessage("{")}, true, nil
	}
	return s.Store.GetHostByID(id)
}

func TestUpdateAndDeleteCorruptNodeJSON(t *testing.T) {
	store := openRefreshStore(t)
	api := &API{store: &corruptHostStore{Store: store, id: "node-corrupt"}, now: fixedNow}

	rec := httptest.NewRecorder()
	api.handleUpdate(rec, httptest.NewRequest(http.MethodPut, "/api/nodes/node-corrupt", strings.NewReader(`{}`)), "node-corrupt")
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("update corrupt node = %d, want 500", rec.Code)
	}

	rec = httptest.NewRecorder()
	api.handleDelete(rec, httptest.NewRequest(http.MethodDelete, "/api/nodes/node-corrupt", nil), "node-corrupt")
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("delete corrupt node = %d, want 500", rec.Code)
	}
}

func TestUpdateTrimsNameAndNotifies(t *testing.T) {
	store := openRefreshStore(t)
	seed := NewObject()
	seed.SetString("id", "node-notify")
	seed.SetString("name", "Old Name")
	seedNodeObject(t, store, seed)

	notified := ""
	api, err := New(Options{
		Store: store,
		Now:   fixedNow,
		OnNodeUpdated: func(nodeID string) {
			notified = nodeID
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	rec := httptest.NewRecorder()
	api.handleUpdate(rec, httptest.NewRequest(http.MethodPut, "/api/nodes/node-notify", strings.NewReader(`{"name":"  New Name  "}`)), "node-notify")
	if rec.Code != http.StatusOK {
		t.Fatalf("update = %d: %s", rec.Code, rec.Body.String())
	}
	if notified != "node-notify" {
		t.Errorf("OnNodeUpdated = %q", notified)
	}
	rec2, _, _ := store.GetHostByID("node-notify")
	obj, _ := ParseObject(rec2.NodeJSON)
	if name, _ := obj.GetString("name"); name != "New Name" {
		t.Errorf("name = %q, want trimmed", name)
	}
}

func TestProbeHostResolvesExistingNodeAndDefaults(t *testing.T) {
	store := openRefreshStore(t)
	existing := NewObject()
	existing.SetString("id", "node-probe")
	existing.SetString("name", "Probe Host")
	existing.SetString("shortName", "probe")
	existing.SetString("ip", "192.168.1.50")
	existing.SetString("tailscaleIp", "100.64.0.50")
	existing.SetString("tailscaleHost", "probe.example.ts.net")
	seedNodeObject(t, store, existing)

	runner := &stubRunner{runFn: func(context.Context, *Object, string, time.Duration) (string, error) {
		return "===ARCH===\naarch64", nil
	}}
	api := &API{store: store, runner: runner, now: fixedNow}

	// Matching an existing host applies the request's connection overrides.
	rec := httptest.NewRecorder()
	api.handleProbeHostUnbound(rec, httptest.NewRequest(http.MethodPost, "/api/nodes/probe-host",
		strings.NewReader(`{"host":"node-probe","port":2222,"sshUser":"admin","authMethod":"password","vaultSecretId":"sec"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("probe existing host = %d: %s", rec.Code, rec.Body.String())
	}

	// An unknown host falls back to the request values and their defaults.
	rec = httptest.NewRecorder()
	api.handleProbeHostUnbound(rec, httptest.NewRequest(http.MethodPost, "/api/nodes/probe-host",
		strings.NewReader(`{"host":"100.64.9.9","port":0,"sshUser":"","authMethod":""}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("probe unknown host = %d: %s", rec.Code, rec.Body.String())
	}

	// An empty runner error still yields a useful message.
	runner.runFn = func(context.Context, *Object, string, time.Duration) (string, error) {
		return "", errors.New("")
	}
	rec = httptest.NewRecorder()
	api.handleProbeHostUnbound(rec, httptest.NewRequest(http.MethodPost, "/api/nodes/probe-host", strings.NewReader(`{"host":"10.0.0.9"}`)))
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "Failed to probe hardware") {
		t.Fatalf("probe with empty error = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestProbeHostBoundErrorBranches(t *testing.T) {
	store := openRefreshStore(t)
	seed := NewObject()
	seed.SetString("id", "node-bound")
	seed.SetString("name", "Bound Host")
	seedNodeObject(t, store, seed)
	if err := store.UpsertHost(hostcache.NodeRecord{ID: "node-bad", NodeJSON: json.RawMessage("{")}); err != nil {
		t.Fatalf("UpsertHost: %v", err)
	}
	req := func() *http.Request {
		return httptest.NewRequest(http.MethodPost, "/api/nodes/node-bound/probe-host", nil)
	}

	rec := httptest.NewRecorder()
	(&API{store: &failingHostStore{Store: store, getHostErr: errors.New("db down")}}).handleProbeHostBound(rec, req(), "node-bound")
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("store error = %d, want 500", rec.Code)
	}

	rec = httptest.NewRecorder()
	(&API{store: store}).handleProbeHostBound(rec, req(), "node-bad")
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("corrupt json = %d, want 500", rec.Code)
	}

	rec = httptest.NewRecorder()
	(&API{store: store}).handleProbeHostBound(rec, req(), "node-bound")
	if rec.Code != http.StatusBadGateway {
		t.Errorf("missing runner = %d, want 502", rec.Code)
	}

	rec = httptest.NewRecorder()
	(&API{store: store, runner: &stubRunner{runFn: func(context.Context, *Object, string, time.Duration) (string, error) {
		return "", errors.New("")
	}}}).handleProbeHostBound(rec, req(), "node-bound")
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "Failed to probe hardware") {
		t.Errorf("empty runner error = %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	(&API{
		store: &failingHostStore{Store: store, upsertHostErr: errors.New("disk full")},
		runner: &stubRunner{runFn: func(context.Context, *Object, string, time.Duration) (string, error) {
			return "===ARCH===\nx86_64", nil
		}},
	}).handleProbeHostBound(rec, req(), "node-bound")
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("upsert error = %d, want 500", rec.Code)
	}
}

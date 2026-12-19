package clusterapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/secrets"
)

func newTestAPI(t *testing.T, opts Options) (*API, *hostcache.Store) {
	t.Helper()
	var store *hostcache.Store
	if opts.Store == nil {
		var err error
		store, err = hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
		if err != nil {
			t.Fatalf("open hostcache store: %v", err)
		}
		opts.Store = store
		t.Cleanup(func() { _ = store.Close() })
	} else {
		store = opts.Store
	}
	api, err := NewAPI(opts)
	if err != nil {
		t.Fatalf("create cluster api: %v", err)
	}
	return api, store
}

func serveAPI(api *API, method, target string, body io.Reader) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	api.Register(mux)
	req := httptest.NewRequest(method, target, body)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder, v any) {
	t.Helper()
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
}

func closeStoreDB(t *testing.T, store *hostcache.Store) {
	t.Helper()
	if err := store.SQLDB().Close(); err != nil {
		t.Fatalf("close store db: %v", err)
	}
}

func TestAPIAccessorsAndDefaults(t *testing.T) {
	api, err := NewAPI(Options{})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	if api.LogStore() == nil || api.ConnReg() == nil {
		t.Fatalf("expected default log store and connection registry: %+v", api)
	}

	ls := NewLogStore()
	cr := NewConnectionRegistry()
	withDeps, err := NewAPI(Options{LogStore: ls, ConnReg: cr})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	if withDeps.LogStore() != ls || withDeps.ConnReg() != cr {
		t.Fatal("expected provided dependencies to be used")
	}
}

func TestEmitBroadcastsWhenConfigured(t *testing.T) {
	api, _ := newTestAPI(t, Options{})
	api.emit(map[string]any{"type": "ignored"}) // nil broadcast must not panic

	var events []map[string]any
	api.broadcast = func(event map[string]any) { events = append(events, event) }
	api.emit(map[string]any{"type": "first"})
	api.emit(map[string]any{"type": "second"})

	if len(events) != 2 || events[0]["type"] != "first" || events[1]["type"] != "second" {
		t.Fatalf("unexpected broadcast events: %+v", events)
	}
}

func TestClusterLogHandlerEdgeCases(t *testing.T) {
	api, _ := newTestAPI(t, Options{})
	api.LogStore().Record(LogEntry{Kind: KindApp, Host: "h1", Message: "app"})
	api.LogStore().Record(LogEntry{Kind: KindNode, Host: "h2", Message: "node"})

	if rec := serveAPI(api, http.MethodPost, "/api/cluster-log", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST, got %d", rec.Code)
	}

	// Malformed numeric filters are ignored rather than rejected.
	for _, query := range []string{"limit=abc", "limit=-5", "sinceId=abc", "sinceId=-2"} {
		rec := serveAPI(api, http.MethodGet, "/api/cluster-log?"+query, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 for %q, got %d", query, rec.Code)
		}
		var res struct {
			Success bool       `json:"success"`
			Entries []LogEntry `json:"entries"`
		}
		decodeBody(t, rec, &res)
		if !res.Success || len(res.Entries) != 2 {
			t.Fatalf("expected all entries for %q, got %+v", query, res)
		}
	}

	rec := serveAPI(api, http.MethodGet, "/api/cluster-log?kind=node&host=h2&sinceId=1&limit=1", nil)
	var filtered struct {
		Entries []LogEntry `json:"entries"`
	}
	decodeBody(t, rec, &filtered)
	if len(filtered.Entries) != 1 || filtered.Entries[0].Message != "node" {
		t.Fatalf("unexpected filtered entries: %+v", filtered.Entries)
	}
}

func TestConnectionsMethodNotAllowed(t *testing.T) {
	api, _ := newTestAPI(t, Options{})
	if rec := serveAPI(api, http.MethodDelete, "/api/connections", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rec.Code)
	}
}

func TestTasksHandlersEdgeCases(t *testing.T) {
	// No store configured.
	noStore, err := NewAPI(Options{})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	rec := serveAPI(noStore, http.MethodGet, "/api/tasks", nil)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("expected empty task list, got %d %q", rec.Code, rec.Body.String())
	}
	if rec := serveAPI(noStore, http.MethodGet, "/api/tasks/task-1", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 without store, got %d", rec.Code)
	}
	if rec := serveAPI(noStore, http.MethodPost, "/api/tasks", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST /api/tasks, got %d", rec.Code)
	}
	if rec := serveAPI(noStore, http.MethodPost, "/api/tasks/task-1", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST /api/tasks/:id, got %d", rec.Code)
	}

	// Store configured.
	api, store := newTestAPI(t, Options{})
	if rec := serveAPI(api, http.MethodGet, "/api/tasks/", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty task ID, got %d", rec.Code)
	}
	if err := store.SaveTask(hostcache.Task{ID: "task-ok", Status: "OK"}); err != nil {
		t.Fatalf("save task: %v", err)
	}
	if rec := serveAPI(api, http.MethodGet, "/api/tasks/task-ok", nil); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for existing task, got %d", rec.Code)
	}

	// Store errors surface as 500s.
	closeStoreDB(t, store)
	if rec := serveAPI(api, http.MethodGet, "/api/tasks", nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on task list error, got %d", rec.Code)
	}
	if rec := serveAPI(api, http.MethodGet, "/api/tasks/task-ok", nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on task lookup error, got %d", rec.Code)
	}
}

func TestChunksHandlersEdgeCases(t *testing.T) {
	// No store configured.
	noStore, _ := NewAPI(Options{})
	for _, tc := range []struct{ method, target string }{
		{http.MethodGet, "/api/inventory/chunks"},
		{http.MethodPost, "/api/inventory/chunks"},
		{http.MethodPut, "/api/inventory/chunks"},
		{http.MethodDelete, "/api/inventory/chunks/x"},
	} {
		if rec := serveAPI(noStore, tc.method, tc.target, nil); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s: expected 503, got %d", tc.method, tc.target, rec.Code)
		}
	}

	api, _ := newTestAPI(t, Options{})

	for name, payload := range map[string]string{
		"bad json":     `{"tag":`,
		"empty tag":    `{"tag":"   ","authMethod":"tailscale-ssh"}`,
		"bad auth":     `{"tag":"worker","authMethod":"bogus"}`,
		"missing auth": `{"tag":"worker"}`,
	} {
		rec := serveAPI(api, http.MethodPost, "/api/inventory/chunks", strings.NewReader(payload))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: expected 400, got %d: %s", name, rec.Code, rec.Body.String())
		}
	}

	// Explicit ID/timestamp and an unknown field (ignored by encoding/json).
	payload := `{"id":"chunk-custom","tag":"  worker  ","sshUser":"core","authMethod":"ssh-agent","createdAt":42,"unknown":"ignored"}`
	rec := serveAPI(api, http.MethodPost, "/api/inventory/chunks", strings.NewReader(payload))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on create, got %d: %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Chunk hostcache.TagChunk `json:"chunk"`
	}
	decodeBody(t, rec, &created)
	if created.Chunk.ID != "chunk-custom" || created.Chunk.Tag != "tag:worker" || created.Chunk.CreatedAt != 42 {
		t.Fatalf("unexpected created chunk: %+v", created.Chunk)
	}

	// Default ID is derived from the normalized tag.
	rec = serveAPI(api, http.MethodPost, "/api/inventory/chunks", strings.NewReader(`{"tag":"Tag:DB","authMethod":"vault-password"}`))
	var defaulted struct {
		Chunk hostcache.TagChunk `json:"chunk"`
	}
	decodeBody(t, rec, &defaulted)
	if defaulted.Chunk.ID != "chunk-Tag:DB" || defaulted.Chunk.CreatedAt == 0 {
		t.Fatalf("unexpected defaulted chunk: %+v", defaulted.Chunk)
	}

	if rec := serveAPI(api, http.MethodPut, "/api/inventory/chunks", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for PUT, got %d", rec.Code)
	}
	if rec := serveAPI(api, http.MethodPost, "/api/inventory/chunks/chunk-custom", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST on chunk id, got %d", rec.Code)
	}

	// Deleting an unknown/empty ID reports deleted=false.
	rec = serveAPI(api, http.MethodDelete, "/api/inventory/chunks/", nil)
	var deleted struct {
		Success bool `json:"success"`
		Deleted bool `json:"deleted"`
	}
	decodeBody(t, rec, &deleted)
	if !deleted.Success || deleted.Deleted {
		t.Fatalf("expected successful no-op delete, got %+v", deleted)
	}

	rec = serveAPI(api, http.MethodDelete, "/api/inventory/chunks/chunk-custom", nil)
	decodeBody(t, rec, &deleted)
	if !deleted.Deleted {
		t.Fatalf("expected chunk to be deleted, got %+v", deleted)
	}

	// Store errors surface as 500s.
	_, store := newTestAPI(t, Options{})
	closeStoreDB(t, store)
	broken, _ := newTestAPI(t, Options{Store: store})
	if rec := serveAPI(broken, http.MethodGet, "/api/inventory/chunks", nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on chunks list error, got %d", rec.Code)
	}
	rec = serveAPI(broken, http.MethodPost, "/api/inventory/chunks", strings.NewReader(`{"tag":"worker","authMethod":"ssh-agent"}`))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on chunk upsert error, got %d", rec.Code)
	}
	if rec := serveAPI(broken, http.MethodDelete, "/api/inventory/chunks/x", nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on chunk delete error, got %d", rec.Code)
	}
}

func TestChunkVaultValidation(t *testing.T) {
	api, store := newTestAPI(t, Options{})
	secrets.SetDefault(secrets.NewResolver(secrets.Options{Store: store}))
	t.Cleanup(func() { secrets.SetDefault(nil) })

	rec := serveAPI(api, http.MethodPost, "/api/inventory/chunks",
		strings.NewReader(`{"tag":"worker","authMethod":"vault-password","vaultSecretId":"missing"}`))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for missing vault ref, got %d: %s", rec.Code, rec.Body.String())
	}

	if err := store.UpsertVaultVariable("present", "$ANSIBLE_VAULT;1.1;AES256\ncipher"); err != nil {
		t.Fatalf("seed vault variable: %v", err)
	}
	rec = serveAPI(api, http.MethodPost, "/api/inventory/chunks",
		strings.NewReader(`{"tag":"worker","authMethod":"vault-password","vaultSecretId":"present"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for existing vault ref, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestFoldersHandlersEdgeCases(t *testing.T) {
	// No store configured.
	noStore, _ := NewAPI(Options{})
	for _, tc := range []struct{ method, target string }{
		{http.MethodGet, "/api/inventory/folders"},
		{http.MethodPost, "/api/inventory/folders"},
		{http.MethodDelete, "/api/inventory/folders/x"},
	} {
		if rec := serveAPI(noStore, tc.method, tc.target, nil); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s: expected 503, got %d", tc.method, tc.target, rec.Code)
		}
	}

	api, _ := newTestAPI(t, Options{})

	if rec := serveAPI(api, http.MethodPost, "/api/inventory/folders", strings.NewReader(`{`)); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad json, got %d", rec.Code)
	}
	if rec := serveAPI(api, http.MethodPost, "/api/inventory/folders", strings.NewReader(`{"name":"   "}`)); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for blank name, got %d", rec.Code)
	}

	rec := serveAPI(api, http.MethodPost, "/api/inventory/folders", strings.NewReader(`{"id":"folder-custom","name":"  Cold Storage  ","createdAt":7}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on create, got %d: %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Folder hostcache.CustomFolder `json:"folder"`
	}
	decodeBody(t, rec, &created)
	if created.Folder.ID != "folder-custom" || created.Folder.Name != "Cold Storage" || created.Folder.CreatedAt != 7 {
		t.Fatalf("unexpected created folder: %+v", created.Folder)
	}

	rec = serveAPI(api, http.MethodPost, "/api/inventory/folders", strings.NewReader(`{"name":"Default"}`))
	decodeBody(t, rec, &created)
	if !strings.HasPrefix(created.Folder.ID, "folder-") || created.Folder.CreatedAt == 0 {
		t.Fatalf("unexpected defaulted folder: %+v", created.Folder)
	}

	rec = serveAPI(api, http.MethodGet, "/api/inventory/folders", nil)
	var listed struct {
		Folders []hostcache.CustomFolder `json:"folders"`
	}
	decodeBody(t, rec, &listed)
	if len(listed.Folders) != 2 {
		t.Fatalf("expected two folders, got %+v", listed.Folders)
	}

	if rec := serveAPI(api, http.MethodPatch, "/api/inventory/folders", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for PATCH, got %d", rec.Code)
	}
	if rec := serveAPI(api, http.MethodPost, "/api/inventory/folders/folder-custom", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST on folder id, got %d", rec.Code)
	}

	rec = serveAPI(api, http.MethodDelete, "/api/inventory/folders/", nil)
	var deleted struct {
		Success bool `json:"success"`
		Deleted bool `json:"deleted"`
	}
	decodeBody(t, rec, &deleted)
	if !deleted.Success || deleted.Deleted {
		t.Fatalf("expected successful no-op delete, got %+v", deleted)
	}
	rec = serveAPI(api, http.MethodDelete, "/api/inventory/folders/folder-custom", nil)
	decodeBody(t, rec, &deleted)
	if !deleted.Deleted {
		t.Fatalf("expected folder to be deleted, got %+v", deleted)
	}

	// Store errors surface as 500s.
	_, store := newTestAPI(t, Options{})
	closeStoreDB(t, store)
	broken, _ := newTestAPI(t, Options{Store: store})
	if rec := serveAPI(broken, http.MethodGet, "/api/inventory/folders", nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on folder list error, got %d", rec.Code)
	}
	if rec := serveAPI(broken, http.MethodPost, "/api/inventory/folders", strings.NewReader(`{"name":"x"}`)); rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on folder upsert error, got %d", rec.Code)
	}
	if rec := serveAPI(broken, http.MethodDelete, "/api/inventory/folders/x", nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on folder delete error, got %d", rec.Code)
	}
}

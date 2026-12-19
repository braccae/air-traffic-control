package rcloneapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

func newTestMux(t *testing.T, api *API) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	return mux
}

func doRequest(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return out
}

func expectStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("expected status %d, got %d (body %s)", want, rec.Code, rec.Body.String())
	}
}

func TestHandleProviders(t *testing.T) {
	api, _, _, _ := setupTestRcloneAPI(t)
	mux := newTestMux(t, api)

	rec := doRequest(mux, http.MethodGet, "/api/rclone/providers", "")
	expectStatus(t, rec, http.StatusOK)
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("expected JSON content type, got %q", ct)
	}
	body := decodeBody(t, rec)
	providers, ok := body["providers"].([]any)
	if body["success"] != true || !ok || len(providers) != len(Providers) {
		t.Fatalf("unexpected providers payload: %+v", body)
	}

	rec = doRequest(mux, http.MethodPost, "/api/rclone/providers", "")
	expectStatus(t, rec, http.StatusMethodNotAllowed)
	if decodeBody(t, rec)["success"] != false {
		t.Fatalf("expected success:false for method not allowed")
	}
}

func TestHandlersWithoutStore(t *testing.T) {
	api, err := NewAPI(Options{})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	mux := newTestMux(t, api)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/rclone/remotes"},
		{http.MethodGet, "/api/rclone/remotes/some-id"},
		{http.MethodGet, "/api/rclone/nodes/node-1/mounts"},
	} {
		rec := doRequest(mux, tc.method, tc.path, "")
		expectStatus(t, rec, http.StatusServiceUnavailable)
		if decodeBody(t, rec)["success"] != false {
			t.Errorf("%s %s: expected success:false", tc.method, tc.path)
		}
	}
}

func TestHandleRemotes(t *testing.T) {
	api, store, _, _ := setupTestRcloneAPI(t)
	mux := newTestMux(t, api)

	// GET with no remotes.
	rec := doRequest(mux, http.MethodGet, "/api/rclone/remotes", "")
	expectStatus(t, rec, http.StatusOK)
	if remotes, ok := decodeBody(t, rec)["remotes"].([]any); !ok || len(remotes) != 0 {
		t.Fatalf("expected empty remote list, got %s", rec.Body.String())
	}

	// GET with several remotes.
	for _, r := range []hostcache.RcloneRemote{
		{ID: "r-a", Name: "alpha", Provider: "s3", Type: "s3", ConfigJSON: `{"endpoint":"https://a"}`},
		{ID: "r-b", Name: "beta", Provider: "local", Type: "local", ConfigJSON: `{}`},
	} {
		if err := store.UpsertRcloneRemote(r); err != nil {
			t.Fatalf("seed remote %s: %v", r.ID, err)
		}
	}
	rec = doRequest(mux, http.MethodGet, "/api/rclone/remotes", "")
	expectStatus(t, rec, http.StatusOK)
	if remotes, ok := decodeBody(t, rec)["remotes"].([]any); !ok || len(remotes) != 2 {
		t.Fatalf("expected two remotes, got %s", rec.Body.String())
	}

	// POST validation failures.
	for _, tc := range []struct{ name, body string }{
		{"invalid json", `{`},
		{"unknown provider", `{"name":"x","provider":"nope"}`},
		{"missing name", `{"provider":"local"}`},
		{"missing required field", `{"name":"x","provider":"sftp"}`},
	} {
		rec = doRequest(mux, http.MethodPost, "/api/rclone/remotes", tc.body)
		expectStatus(t, rec, http.StatusBadRequest)
		if decodeBody(t, rec)["success"] != false {
			t.Errorf("%s: expected success:false", tc.name)
		}
	}

	// POST creates a remote through the local provider (no secret fields).
	rec = doRequest(mux, http.MethodPost, "/api/rclone/remotes", `{"name":"  my-local  ","provider":"local"}`)
	expectStatus(t, rec, http.StatusOK)
	body := decodeBody(t, rec)
	remote, _ := body["remote"].(map[string]any)
	if body["success"] != true || remote["name"] != "my-local" {
		t.Fatalf("unexpected create response: %+v", body)
	}

	rec = doRequest(mux, http.MethodPatch, "/api/rclone/remotes", "")
	expectStatus(t, rec, http.StatusMethodNotAllowed)
}

func TestHandleRemoteSubtree(t *testing.T) {
	api, store, _, _ := setupTestRcloneAPI(t)
	mux := newTestMux(t, api)

	// Empty ID.
	rec := doRequest(mux, http.MethodGet, "/api/rclone/remotes/", "")
	expectStatus(t, rec, http.StatusBadRequest)

	// Unknown ID: GET is 404, DELETE is idempotent with deleted:false.
	rec = doRequest(mux, http.MethodGet, "/api/rclone/remotes/missing", "")
	expectStatus(t, rec, http.StatusNotFound)
	rec = doRequest(mux, http.MethodDelete, "/api/rclone/remotes/missing", "")
	expectStatus(t, rec, http.StatusOK)
	if decodeBody(t, rec)["deleted"] != false {
		t.Fatalf("expected deleted:false for unknown remote")
	}

	// Seed a remote with a mount.
	if err := store.UpsertRcloneRemote(hostcache.RcloneRemote{ID: "r-1", Name: "one", Provider: "local", Type: "local", ConfigJSON: `{}`}); err != nil {
		t.Fatalf("seed remote: %v", err)
	}
	if err := store.UpsertRcloneMount(hostcache.RcloneMount{NodeID: "node-1", RemoteID: "r-1", RemoteName: "one", MountTarget: "/mnt/one", Policy: "systemd-mount", Status: "active"}); err != nil {
		t.Fatalf("seed mount: %v", err)
	}

	// Known remote GET.
	rec = doRequest(mux, http.MethodGet, "/api/rclone/remotes/r-1", "")
	expectStatus(t, rec, http.StatusOK)
	if remote, _ := decodeBody(t, rec)["remote"].(map[string]any); remote["name"] != "one" {
		t.Fatalf("unexpected remote payload: %s", rec.Body.String())
	}

	// Unsupported method on the ID route.
	rec = doRequest(mux, http.MethodPatch, "/api/rclone/remotes/r-1", "")
	expectStatus(t, rec, http.StatusMethodNotAllowed)

	// DELETE removes the remote and its mounts.
	rec = doRequest(mux, http.MethodDelete, "/api/rclone/remotes/r-1", "")
	expectStatus(t, rec, http.StatusOK)
	if decodeBody(t, rec)["deleted"] != true {
		t.Fatalf("expected deleted:true")
	}
	if _, found, _ := store.GetRcloneRemote("r-1"); found {
		t.Fatalf("remote should be deleted")
	}
	if mounts, _ := store.GetRcloneMounts("node-1"); len(mounts) != 0 {
		t.Fatalf("expected mounts to be deleted, got %d", len(mounts))
	}

	// Unknown nested action.
	rec = doRequest(mux, http.MethodGet, "/api/rclone/remotes/r-1/bogus", "")
	expectStatus(t, rec, http.StatusNotFound)
}

func TestHandleRemoteSubtreeVerifyAndInstall(t *testing.T) {
	api, store, _, _ := setupTestRcloneAPI(t)
	mux := newTestMux(t, api)

	if err := store.UpsertHost(hostcache.NodeRecord{
		ID: "node-1", Name: "test-node", ShortName: "test-node", IP: "192.168.1.100",
		Status: "ONLINE", NodeJSON: []byte(`{"id":"node-1","name":"test-node","ip":"192.168.1.100"}`),
	}); err != nil {
		t.Fatalf("seed node: %v", err)
	}
	for _, r := range []hostcache.RcloneRemote{
		{ID: "r-local", Name: "local-remote", Provider: "local", Type: "local", ConfigJSON: `{}`},
		{ID: "r-vault", Name: "vault-remote", Provider: "s3", Type: "s3", ConfigJSON: `{"access_key_id":"vault:missing_var"}`},
	} {
		if err := store.UpsertRcloneRemote(r); err != nil {
			t.Fatalf("seed remote %s: %v", r.ID, err)
		}
	}

	// verify: method, unknown remote, missing vault variable.
	rec := doRequest(mux, http.MethodGet, "/api/rclone/remotes/r-local/verify", "")
	expectStatus(t, rec, http.StatusMethodNotAllowed)
	rec = doRequest(mux, http.MethodPost, "/api/rclone/remotes/missing/verify", `{}`)
	expectStatus(t, rec, http.StatusNotFound)
	rec = doRequest(mux, http.MethodPost, "/api/rclone/remotes/r-vault/verify", `{}`)
	expectStatus(t, rec, http.StatusInternalServerError)
	if errText, _ := decodeBody(t, rec)["error"].(string); !strings.Contains(errText, "missing_var") {
		t.Fatalf("expected error to name missing_var, got %q", errText)
	}

	// install: method, unknown remote, payload validation, lookup and target failures.
	rec = doRequest(mux, http.MethodGet, "/api/rclone/remotes/r-local/install", "")
	expectStatus(t, rec, http.StatusMethodNotAllowed)
	rec = doRequest(mux, http.MethodPost, "/api/rclone/remotes/missing/install", `{"nodeId":"node-1"}`)
	expectStatus(t, rec, http.StatusNotFound)
	rec = doRequest(mux, http.MethodPost, "/api/rclone/remotes/r-local/install", `{`)
	expectStatus(t, rec, http.StatusBadRequest)
	rec = doRequest(mux, http.MethodPost, "/api/rclone/remotes/r-local/install", `{}`)
	expectStatus(t, rec, http.StatusBadRequest)
	rec = doRequest(mux, http.MethodPost, "/api/rclone/remotes/r-local/install", `{"nodeId":"node-1","policy":"bogus"}`)
	expectStatus(t, rec, http.StatusBadRequest)
	rec = doRequest(mux, http.MethodPost, "/api/rclone/remotes/r-local/install", `{"nodeId":"missing"}`)
	expectStatus(t, rec, http.StatusNotFound)
	rec = doRequest(mux, http.MethodPost, "/api/rclone/remotes/r-local/install", `{"nodeId":"node-1","mountTarget":"relative"}`)
	expectStatus(t, rec, http.StatusBadRequest)
	rec = doRequest(mux, http.MethodPost, "/api/rclone/remotes/r-vault/install", `{"nodeId":"node-1"}`)
	expectStatus(t, rec, http.StatusInternalServerError)

	// install success stages a task and records the cleaned mount target.
	rec = doRequest(mux, http.MethodPost, "/api/rclone/remotes/r-local/install", `{"nodeId":"node-1","mountTarget":"/mnt/rclone//data/../ok"}`)
	expectStatus(t, rec, http.StatusOK)
	body := decodeBody(t, rec)
	mount, _ := body["mount"].(map[string]any)
	if body["success"] != true || mount["mountTarget"] != "/mnt/rclone/ok" {
		t.Fatalf("unexpected install response: %+v", body)
	}
	mounts, _ := store.GetRcloneMounts("node-1")
	if len(mounts) != 1 || mounts[0].MountTarget != "/mnt/rclone/ok" {
		t.Fatalf("unexpected stored mounts: %+v", mounts)
	}
}

func TestHandleNodesSubtree(t *testing.T) {
	api, store, _, _ := setupTestRcloneAPI(t)
	mux := newTestMux(t, api)

	// Unknown route.
	rec := doRequest(mux, http.MethodGet, "/api/rclone/nodes/node-1", "")
	expectStatus(t, rec, http.StatusNotFound)

	// Empty mounts list.
	rec = doRequest(mux, http.MethodGet, "/api/rclone/nodes/node-1/mounts", "")
	expectStatus(t, rec, http.StatusOK)
	if mounts, ok := decodeBody(t, rec)["mounts"].([]any); !ok || len(mounts) != 0 {
		t.Fatalf("expected empty mounts, got %s", rec.Body.String())
	}

	if err := store.UpsertRcloneMount(hostcache.RcloneMount{NodeID: "node-1", RemoteID: "r-1", RemoteName: "one", MountTarget: "/mnt/one", Policy: "systemd-mount", Status: "active"}); err != nil {
		t.Fatalf("seed mount: %v", err)
	}
	rec = doRequest(mux, http.MethodGet, "/api/rclone/nodes/node-1/mounts", "")
	expectStatus(t, rec, http.StatusOK)
	if mounts, _ := decodeBody(t, rec)["mounts"].([]any); len(mounts) != 1 {
		t.Fatalf("expected one mount, got %s", rec.Body.String())
	}

	// Wrong method on a mount item.
	rec = doRequest(mux, http.MethodGet, "/api/rclone/nodes/node-1/mounts/r-1", "")
	expectStatus(t, rec, http.StatusMethodNotAllowed)

	// Unknown mount ids are reported with deleted:false.
	rec = doRequest(mux, http.MethodDelete, "/api/rclone/nodes/node-1/mounts/missing", "")
	expectStatus(t, rec, http.StatusOK)
	if decodeBody(t, rec)["deleted"] != false {
		t.Fatalf("expected deleted:false for unknown mount")
	}

	// Known mount id is deleted.
	rec = doRequest(mux, http.MethodDelete, "/api/rclone/nodes/node-1/mounts/r-1", "")
	expectStatus(t, rec, http.StatusOK)
	if decodeBody(t, rec)["deleted"] != true {
		t.Fatalf("expected deleted:true")
	}
	if mounts, _ := store.GetRcloneMounts("node-1"); len(mounts) != 0 {
		t.Fatalf("expected no mounts after delete, got %d", len(mounts))
	}
}

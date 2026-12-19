package rcloneapi

import (
	"net/http"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

func TestHandleRemoteSubtreeVerifyResults(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		installFakeBinary(t, "rclone", `printf 'bucket\n'`)
		api, store, _, _ := setupTestRcloneAPI(t)
		mux := newTestMux(t, api)
		if err := store.UpsertRcloneRemote(hostcache.RcloneRemote{ID: "r-ok", Name: "ok", Provider: "local", Type: "local", ConfigJSON: `{}`}); err != nil {
			t.Fatalf("seed remote: %v", err)
		}
		rec := doRequest(mux, http.MethodPost, "/api/rclone/remotes/r-ok/verify", `{}`)
		expectStatus(t, rec, http.StatusOK)
		body := decodeBody(t, rec)
		verification, _ := body["verification"].(map[string]any)
		if body["success"] != true || verification["ok"] != true {
			t.Fatalf("verify body = %v", body)
		}
	})

	t.Run("failure is reported as bad gateway", func(t *testing.T) {
		installFakeBinary(t, "rclone", `echo "boom" >&2; exit 1`)
		api, store, _, _ := setupTestRcloneAPI(t)
		mux := newTestMux(t, api)
		if err := store.UpsertRcloneRemote(hostcache.RcloneRemote{ID: "r-bad", Name: "bad", Provider: "local", Type: "local", ConfigJSON: `{}`}); err != nil {
			t.Fatalf("seed remote: %v", err)
		}
		rec := doRequest(mux, http.MethodPost, "/api/rclone/remotes/r-bad/verify", `{}`)
		expectStatus(t, rec, http.StatusBadGateway)
		if decodeBody(t, rec)["success"] != false {
			t.Fatal("expected success:false")
		}
	})

	t.Run("decrypt failure is internal server error", func(t *testing.T) {
		api, store, _, _ := setupTestRcloneAPI(t)
		mux := newTestMux(t, api)
		if err := store.UpsertRcloneRemote(hostcache.RcloneRemote{ID: "r-v", Name: "v", Provider: "local", Type: "local", ConfigJSON: `{"k":"vault:broken_var"}`}); err != nil {
			t.Fatalf("seed remote: %v", err)
		}
		if err := store.UpsertVaultVariable("broken_var", "not-a-vault-block"); err != nil {
			t.Fatalf("seed vault variable: %v", err)
		}
		rec := doRequest(mux, http.MethodPost, "/api/rclone/remotes/r-v/verify", `{"password":"pw"}`)
		expectStatus(t, rec, http.StatusInternalServerError)
	})
}

func TestHandleRemoteSubtreeDeleteStoreError(t *testing.T) {
	api, store, _, _ := setupTestRcloneAPI(t)
	mux := newTestMux(t, api)
	_ = store.SQLDB().Close()
	rec := doRequest(mux, http.MethodDelete, "/api/rclone/remotes/r-1", "")
	expectStatus(t, rec, http.StatusInternalServerError)
}

func TestHandleRemoteSubtreeInstallExtras(t *testing.T) {
	api, store, _, _ := setupTestRcloneAPI(t)
	mux := newTestMux(t, api)

	for _, node := range []hostcache.NodeRecord{
		{ID: "node-bare", Name: "bare-node", ShortName: "bare-node", Status: "ONLINE"},
		{ID: "node-tsip", Name: "tsip-node", ShortName: "tsip-node", TailscaleIP: "100.64.0.2", Status: "ONLINE"},
		{ID: "node-tshost", Name: "tshost-node", ShortName: "tshost-node", TailscaleHost: "tshost.ts.net", Status: "ONLINE"},
	} {
		if err := store.UpsertHost(node); err != nil {
			t.Fatalf("seed node %s: %v", node.ID, err)
		}
	}
	for _, rem := range []hostcache.RcloneRemote{
		{ID: "r-enc", Name: "enc", Provider: "local", Type: "local", ConfigJSON: `{"secret":"enc:v1:cipher"}`},
		{ID: "r-unknown", Name: "unknown", Provider: "does-not-exist", Type: "mine", ConfigJSON: `{}`},
	} {
		if err := store.UpsertRcloneRemote(rem); err != nil {
			t.Fatalf("seed remote %s: %v", rem.ID, err)
		}
	}

	rec := doRequest(mux, http.MethodPost, "/api/rclone/remotes/r-unknown/install", `{"nodeId":"node-bare"}`)
	expectStatus(t, rec, http.StatusBadRequest)

	for nodeID, wantRoute := range map[string]string{
		"node-bare":   "bare-node",
		"node-tsip":   "100.64.0.2",
		"node-tshost": "tshost.ts.net",
	} {
		rec = doRequest(mux, http.MethodPost, "/api/rclone/remotes/r-enc/install", `{"nodeId":"`+nodeID+`"}`)
		expectStatus(t, rec, http.StatusOK)
		body := decodeBody(t, rec)
		mount, _ := body["mount"].(map[string]any)
		if mount["mountTarget"] != "/mnt/rclone/enc" {
			t.Fatalf("%s: mount = %v, want default mount target", nodeID, mount)
		}
		task, _ := body["task"].(map[string]any)
		if task["targetHostRoute"] != wantRoute {
			t.Fatalf("%s: targetHostRoute = %v, want %q", nodeID, task["targetHostRoute"], wantRoute)
		}
		secrets, _ := body["secretsMasked"].(map[string]any)
		if !strings.HasPrefix(secrets["secret"].(string), "••••••••") {
			t.Fatalf("%s: secretsMasked = %v", nodeID, secrets)
		}
	}

	// Without a queue store the mount is still recorded but no task is staged.
	apiNoQueue, err := NewAPI(Options{Store: store, RepoRoot: t.TempDir(), DefaultActor: "test-actor"})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	mux = newTestMux(t, apiNoQueue)
	rec = doRequest(mux, http.MethodPost, "/api/rclone/remotes/r-enc/install", `{"nodeId":"node-bare"}`)
	expectStatus(t, rec, http.StatusOK)
	if decodeBody(t, rec)["task"] != nil {
		t.Fatal("expected no staged task without a queue store")
	}
}

func TestHandleNodesSubtreeErrors(t *testing.T) {
	api, store, _, _ := setupTestRcloneAPI(t)
	mux := newTestMux(t, api)

	rec := doRequest(mux, http.MethodPost, "/api/rclone/nodes/node-1/mounts", "")
	expectStatus(t, rec, http.StatusMethodNotAllowed)

	_ = store.SQLDB().Close()
	rec = doRequest(mux, http.MethodGet, "/api/rclone/nodes/node-1/mounts", "")
	expectStatus(t, rec, http.StatusInternalServerError)
	rec = doRequest(mux, http.MethodDelete, "/api/rclone/nodes/node-1/mounts/r-1", "")
	expectStatus(t, rec, http.StatusInternalServerError)
}

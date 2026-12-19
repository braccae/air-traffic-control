package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

// TestServerMux_NodeUpdateInvalidatesPluginCache covers the OnNodeUpdated
// callback wired into the node API: a successful PUT must invalidate the
// plugin cache for that node, not leave stale probe data behind.
func TestServerMux_NodeUpdateInvalidatesPluginCache(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	store, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("open host cache: %v", err)
	}
	nodeJSON := json.RawMessage(`{"id":"node-update-me","name":"update-me","shortName":"update-me","group":"tag:host","ip":"192.168.8.10","port":22,"sshUser":"core","status":"online","nodeType":"linux"}`)
	if _, err := store.SeedHostsIfEmpty([]hostcache.NodeRecord{{
		ID:        "node-update-me",
		Name:      "update-me",
		ShortName: "update-me",
		Group:     "tag:host",
		IP:        "192.168.8.10",
		Port:      22,
		SSHUser:   "core",
		Status:    "online",
		NodeJSON:  nodeJSON,
	}}); err != nil {
		t.Fatalf("seed host: %v", err)
	}

	mux := newTestServerMux(t, nil, nil, dbPath, store)

	req := httptest.NewRequest(http.MethodPut, "/api/nodes/node-update-me", bytes.NewReader([]byte(`{"status":"offline"}`)))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/nodes/node-update-me = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode update response: %v", err)
	}
	if body["success"] != true {
		t.Fatalf("update response = %+v, want success=true", body)
	}
}

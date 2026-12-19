package readonlyapi

import (
	"encoding/json"
	"net/http"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

// TestContainersRouteErrorBranches pins the method, no-inventory and
// host-label fallback branches of the two containers route spellings.
func TestContainersRouteErrorBranches(t *testing.T) {
	api, _ := newHandlerAPI(t, &fakeRunner{})
	if rr := doRequest(t, api, http.MethodPost, "/api/podman/containers"); rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want 405", rr.Code)
	}

	rr := doRequest(t, &API{store: openEmptyStore(t)}, http.MethodGet, "/api/podman/containers")
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("no-inventory status = %d, want 503", rr.Code)
	}
	if body := decodeBody(t, rr); body["success"] != false {
		t.Fatalf("no-inventory envelope = %v", body)
	}

	// A host without a tailscale host name labels its pods "local".
	api, store := newHandlerAPI(t, &fakeRunner{})
	if err := store.UpsertHost(hostcache.NodeRecord{
		ID: "node-1", Name: "n1", ShortName: "n1",
		NodeJSON: json.RawMessage(`{"id":"node-1","name":"n1"}`),
	}); err != nil {
		t.Fatalf("seed host: %v", err)
	}
	body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/containers"))
	if body["fromCache"] != false {
		t.Fatalf("live envelope = %v", body)
	}
	if pods, _ := body["rootPods"].([]any); len(pods) != 0 {
		t.Fatalf("rootPods = %v", pods)
	}
}

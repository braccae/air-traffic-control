package readonlyapi

import (
	"net/http"
	"testing"
)

// TestNodeGlancesStoreError pins the store-read failure branch of the Glances
// handler: a closed handle yields an honest 502 envelope.
func TestNodeGlancesStoreError(t *testing.T) {
	store := openEmptyStore(t)
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	rr := doRequest(t, &API{store: store}, http.MethodGet, "/api/nodes/node-1/telemetry/glances")
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rr.Code)
	}
	body := decodeBody(t, rr)
	if body["success"] != false || body["error"] == "" {
		t.Fatalf("envelope = %v", body)
	}
}

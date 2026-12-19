package nodeapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHandleNodesRejectsUnsupportedMethod(t *testing.T) {
	api := &API{}
	rec := httptest.NewRecorder()
	api.HandleNodes(rec, httptest.NewRequest(http.MethodPut, "/api/nodes", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("PUT /api/nodes = %d, want 404", rec.Code)
	}
}

func TestHandleListEmptyStoreServesBaseline(t *testing.T) {
	store := openRefreshStore(t)
	api := &API{store: store}

	rec := httptest.NewRecorder()
	api.HandleList(rec, httptest.NewRequest(http.MethodGet, "/api/nodes", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var nodes []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &nodes); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(nodes) != len(LiveTailnetNodes) {
		t.Errorf("nodes = %d, want the %d baseline nodes", len(nodes), len(LiveTailnetNodes))
	}
}

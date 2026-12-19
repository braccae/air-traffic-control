package nodeapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

// corruptNodeJSONStore returns a record whose NodeJSON cannot be parsed.
type corruptNodeJSONStore struct {
	*hostcache.Store
}

func (s *corruptNodeJSONStore) GetHostByID(id string) (hostcache.NodeRecord, bool, error) {
	return hostcache.NodeRecord{ID: id, Name: id, NodeJSON: []byte("{corrupt")}, true, nil
}

// TestNodesSubtreeBoundProbeRejectsWrongMethod covers the 404 for a non-POST
// request to a bound probe-host route.
func TestNodesSubtreeBoundProbeRejectsWrongMethod(t *testing.T) {
	api := &API{}
	rec := httptest.NewRecorder()
	api.handleNodesSubtree(rec, httptest.NewRequest(http.MethodGet, "/api/nodes/node-1/probe-host", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET bound probe-host = %d, want 404", rec.Code)
	}
}

// TestHandleCreateRejectsWrongMethod covers the method guard on node creation.
func TestHandleCreateRejectsWrongMethod(t *testing.T) {
	store := openRefreshStore(t)
	api := &API{store: store}
	rec := httptest.NewRecorder()
	api.HandleCreate(rec, httptest.NewRequest(http.MethodGet, "/api/nodes", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET create = %d, want 404", rec.Code)
	}
}

// TestProbeHostUnboundCarriesVaultSecret covers the vaultSecretId assignment
// when the probed host is not yet in the inventory.
func TestProbeHostUnboundCarriesVaultSecret(t *testing.T) {
	store := openRefreshStore(t)
	api := &API{
		store: store,
		now:   fixedNow,
		runner: &stubRunner{runFn: func(context.Context, *Object, string, time.Duration) (string, error) {
			return "===ARCH===\narm64", nil
		}},
	}

	rec := httptest.NewRecorder()
	api.handleProbeHostUnbound(rec, httptest.NewRequest(http.MethodPost, "/api/nodes/probe-host",
		strings.NewReader(`{"host":"192.0.2.99","vaultSecretId":"vault-probe"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("probe-host = %d: %s", rec.Code, rec.Body.String())
	}
}

// TestProbeHostBoundRejectsCorruptNodeJSON covers the parse failure when the
// stored node blob is corrupt.
func TestProbeHostBoundRejectsCorruptNodeJSON(t *testing.T) {
	store := openRefreshStore(t)
	api := &API{store: &corruptNodeJSONStore{Store: store}}

	rec := httptest.NewRecorder()
	api.handleProbeHostBound(rec, httptest.NewRequest(http.MethodPost, "/api/nodes/node-corrupt/probe-host", nil), "node-corrupt")
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "corrupt node json") {
		t.Fatalf("bound probe corrupt json = %d %s", rec.Code, rec.Body.String())
	}
}

package terminal_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"air-traffic-control/backend/pkg/terminal"
)

// TestTerminalExec_EmptyHostResolvesBaselineNode exercises the empty-query
// branch of resolveFallbackNode: with no host and no nodeId the grounded
// baseline inventory must supply the localhost target instead of a nil node.
func TestTerminalExec_EmptyHostResolvesBaselineNode(t *testing.T) {
	api := terminal.NewAPI(nil, nil, nil)
	mux := http.NewServeMux()
	api.Register(mux)

	body := bytes.NewBufferString(`{"command": "printf 'baseline-node-ok'"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/terminal/exec", body)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	res := decodeExec(t, rec)
	if !res.Success || res.Output != "baseline-node-ok" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.NodeID == "" {
		t.Fatalf("expected a resolved node id, got %+v", res)
	}
}

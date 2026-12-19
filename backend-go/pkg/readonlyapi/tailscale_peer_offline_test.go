package readonlyapi

import (
	"context"
	"net/http"
	"testing"
)

// TestTailscalePeerEntryNotObject pins the type guard in the Peer loop: a
// non-object peer entry is skipped instead of panicking.
func TestTailscalePeerEntryNotObject(t *testing.T) {
	restore := execLocalCommand
	t.Cleanup(func() { execLocalCommand = restore })
	execLocalCommand = func(context.Context, string, ...string) ([]byte, error) {
		return []byte(`{"Self":{},"Peer":{"k":"not-an-object"}}`), nil
	}

	api, _ := newHandlerAPI(t, &fakeRunner{})
	body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/tailscale"))
	if body["success"] != false {
		t.Fatalf("envelope = %v, want no mesh match", body)
	}
}

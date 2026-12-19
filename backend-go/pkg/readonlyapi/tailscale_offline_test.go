package readonlyapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// TestTailscaleHandlersOffline stubs the local tailscale CLI through
// execLocalCommand so both handlers run their match/error branches offline.
func TestTailscaleHandlersOffline(t *testing.T) {
	restore := execLocalCommand
	t.Cleanup(func() { execLocalCommand = restore })

	type reply struct {
		out string
		err error
	}
	replies := []reply{
		{out: `{"Self":{"HostName":"n1","DNSName":"n1.ts.net.","Relay":"nyc"},"Peer":{}}`},
		{out: `{"Self":{"HostName":"other"},"Peer":{"k":{"HostName":"n1","DNSName":"n1.ts.net.","Relay":"fra"}}}`},
		{out: `{"Self":{"HostName":"other"},"Peer":{"k":{"HostName":"n1","DNSName":"n1.ts.net.","Relay":""}}}`},
		{out: `{"Self":{},"Peer":{}}`},
		{out: `not json`},
		{err: errors.New("tailscale: not installed")},
		{out: "netcheck report"},
		{out: "raw netcheck failure", err: errors.New("netcheck failed")},
	}
	execLocalCommand = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name != "tailscale" {
			t.Fatalf("unexpected local command %q", name)
		}
		r := replies[0]
		replies = replies[1:]
		return []byte(r.out), r.err
	}

	api, _ := newHandlerAPI(t, &fakeRunner{})

	// Self match: short name equal to Self.HostName.
	body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/tailscale"))
	if peer, _ := body["peer"].(map[string]any); body["success"] != true || peer["isSelf"] != true || peer["isDirect"] != true {
		t.Fatalf("self envelope = %v", body)
	}

	// Peer match with a relay.
	body = wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/tailscale"))
	if peer, _ := body["peer"].(map[string]any); peer["isSelf"] != false || peer["isDirect"] != false || peer["relay"] != "fra" {
		t.Fatalf("relay peer envelope = %v", body)
	}

	// Peer match with no relay is annotated as direct.
	body = wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/tailscale"))
	if peer, _ := body["peer"].(map[string]any); peer["isDirect"] != true || peer["relay"] != "direct" {
		t.Fatalf("direct peer envelope = %v", body)
	}

	// No mesh entry.
	body = wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/tailscale"))
	if body["success"] != false || !strings.Contains(body["message"].(string), "not found") {
		t.Fatalf("no-match envelope = %v", body)
	}

	// Malformed status JSON and a failing CLI both map to 500.
	for _, want := range []string{"invalid character", "tailscale: not installed"} {
		rr := doRequest(t, api, http.MethodGet, "/api/nodes/node-1/tailscale")
		if rr.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rr.Code)
		}
		if got := decodeBody(t, rr)["error"].(string); !strings.Contains(got, want) {
			t.Errorf("error = %q, want %q", got, want)
		}
	}

	// DERP map success then failure (the command output wins over err.Error()).
	body = wantOK(t, doRequest(t, api, http.MethodGet, "/api/tailscale/derp-map"))
	if body["success"] != true || body["netcheck"] != "netcheck report" {
		t.Fatalf("derp map envelope = %v", body)
	}
	body = wantOK(t, doRequest(t, api, http.MethodGet, "/api/tailscale/derp-map"))
	if body["success"] != false || body["error"] != "raw netcheck failure" {
		t.Fatalf("derp map failure envelope = %v", body)
	}

	for _, path := range []string{"/api/nodes/node-1/tailscale", "/api/tailscale/derp-map"} {
		if rr := doRequest(t, api, http.MethodPost, path); rr.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s status = %d, want 405", path, rr.Code)
		}
	}

	emptyStore := openEmptyStore(t)
	if rr := doRequest(t, &API{store: emptyStore}, http.MethodGet, "/api/nodes/x/tailscale"); rr.Code != http.StatusInternalServerError {
		t.Errorf("no-host status = %d, want 500", rr.Code)
	}
}

package readonlyapi

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

// TestTailscalePeerMatchingRequiresTarget pins the fix for hosts without a
// Tailscale identity: strings.HasPrefix(dnsName, "") is always true, so an
// empty target used to attach the first peer in map order to every host.
func TestTailscalePeerMatchingRequiresTarget(t *testing.T) {
	restore := execLocalCommand
	t.Cleanup(func() { execLocalCommand = restore })
	execLocalCommand = func(context.Context, string, ...string) ([]byte, error) {
		return []byte(`{"Self":{},"Peer":{"k":{"HostName":"n1","DNSName":"n1.ts.net.","Relay":""}}}`), nil
	}

	store := openEmptyStore(t)
	for _, rec := range []hostcache.NodeRecord{
		// No Tailscale identity at all: neither short name nor DNS name matches.
		{ID: "node-plain", Name: "vm1", ShortName: "vm1", IP: "10.8.10.231"},
		// A real Tailscale identity that only the DNS-name prefix can match.
		{ID: "node-mesh", Name: "vm2", ShortName: "vm2", TailscaleHost: "n1.ts.net"},
	} {
		if err := store.UpsertHost(rec); err != nil {
			t.Fatalf("seed host %s: %v", rec.ID, err)
		}
	}
	api := &API{store: store}

	t.Run("no identity matches no peer", func(t *testing.T) {
		body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-plain/tailscale"))
		if body["success"] != false {
			t.Fatalf("envelope = %v, want no mesh match", body)
		}
		if msg, _ := body["message"].(string); !strings.Contains(msg, "not found") {
			t.Fatalf("message = %q, want not found", msg)
		}
	})

	t.Run("tailscale host still matches by dns name", func(t *testing.T) {
		body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-mesh/tailscale"))
		if body["success"] != true {
			t.Fatalf("envelope = %v, want a mesh match", body)
		}
		peer, _ := body["peer"].(map[string]any)
		if peer["DNSName"] != "n1.ts.net." || peer["isDirect"] != true {
			t.Fatalf("peer = %v", peer)
		}
	})
}

package proxmox

import (
	"context"
	"net/http"
	"testing"
)

func TestResolveNodeNameMatchesAPIHostIP(t *testing.T) {
	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api2/json/cluster/status" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		// No member carries the local flag, so resolution must fall back to
		// matching the configured API host against the member IPs.
		writeEnvelope(w, []map[string]any{
			{"type": "cluster", "name": "leo-banjo"},
			{"type": "node", "name": "pong", "ip": "10.0.0.1"},
			{"type": "node", "name": "cold-war", "ip": "10.0.0.2"},
		})
	}), Config{})

	got, err := resolveNodeName(context.Background(), c, nil, Config{Host: "10.0.0.2"}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "cold-war" {
		t.Errorf("expected cold-war, got %q", got)
	}
}

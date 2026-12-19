package websocket

import (
	"context"
	"strings"
	"testing"

	sshclient "air-traffic-control/backend/pkg/ssh"
)

// TestOpenPTYLegacyPoolPathWithoutAddress reaches the SSH-pool branch of openPTY
// with a node that has no route at all: OpenSSHPTY rejects it before dialing, so
// no network is touched.
func TestOpenPTYLegacyPoolPathWithoutAddress(t *testing.T) {
	manager := sshclient.NewClientManager()
	t.Cleanup(func() { _ = manager.Pool().Close() })

	hub := NewHubWithOptions(HubOptions{
		SSHManager: manager,
		Resolver: &stubTerminalResolver{node: objectWith(map[string]string{
			"id":   "n1",
			"name": "remote-without-route",
		})},
	})
	c := newClientForTest(hub)

	res := c.openPTY(context.Background(), "s", "remote-without-route", 80, 24)

	if res.err == nil || !strings.Contains(res.err.Error(), "no host address available") {
		t.Fatalf("openPTY error = %v, want no host address available", res.err)
	}
}

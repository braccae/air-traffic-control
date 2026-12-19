package websocket

import (
	"context"
	"testing"

	"air-traffic-control/backend/pkg/ansqueue"
	"air-traffic-control/backend/pkg/clusterapi"
	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/nodeapi"
	sshclient "air-traffic-control/backend/pkg/ssh"
	"air-traffic-control/backend/pkg/terminal"
)

func TestIsLocalNode(t *testing.T) {
	nodeWith := func(key, value string) *nodeapi.Object {
		o := nodeapi.NewObject()
		o.SetString(key, value)
		return o
	}
	tests := []struct {
		name string
		node *nodeapi.Object
		want bool
	}{
		{"nil node", nil, false},
		{"loopback ip", nodeWith("ip", "127.0.0.1"), true},
		{"localhost ip", nodeWith("ip", "localhost"), true},
		{"ipv6 loopback", nodeWith("ip", "::1"), true},
		{"localhost short name", nodeWith("shortName", "localhost"), true},
		{"localhost name", nodeWith("name", "localhost"), true},
		{"remote node", nodeWith("ip", "100.64.0.7"), false},
		{"empty node", nodeapi.NewObject(), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isLocalNode(tt.node); got != tt.want {
				t.Errorf("isLocalNode() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSetOptions(t *testing.T) {
	hub := NewHub()
	store := &hostcache.Store{}
	queue := &ansqueue.Store{}
	connReg := clusterapi.NewConnectionRegistry()
	logStore := clusterapi.NewLogStore()
	sshMgr := sshclient.NewClientManager()
	resolver := &stubTerminalResolver{}
	facts := &stubFactsResolver{}
	openPTY := func(ctx context.Context, target string, cols, rows int) (terminal.PTYSession, error) {
		return nil, nil
	}

	hub.SetOptions(HubOptions{
		Store:         store,
		QueueStore:    queue,
		ConnReg:       connReg,
		LogStore:      logStore,
		SSHManager:    sshMgr,
		Resolver:      resolver,
		FactsResolver: facts,
		OpenPTY:       openPTY,
	})

	if hub.store != store || hub.queueStore != queue || hub.connReg != connReg ||
		hub.logStore != logStore || hub.sshManager != sshMgr || hub.resolver != resolver ||
		hub.factsResolver != facts || hub.openPTY == nil {
		t.Fatal("SetOptions did not install every non-nil option")
	}

	// An empty update must keep the existing dependencies.
	hub.SetOptions(HubOptions{})
	if hub.store != store || hub.queueStore != queue || hub.connReg != connReg ||
		hub.logStore != logStore || hub.sshManager != sshMgr || hub.resolver != resolver ||
		hub.factsResolver != facts || hub.openPTY == nil {
		t.Fatal("SetOptions with an empty update overwrote existing dependencies")
	}
}

package ansqueue

import (
	"net"
	"testing"
)

func TestIsTailnetAddress(t *testing.T) {
	cases := map[string]bool{
		"":                      false,
		"node.leo-banjo.ts.net": true,
		"100.64.0.1":            true,
		"100.127.255.254":       true,
		" 100.64.0.1 ":          true,
		"100.63.0.1":            false,
		"100.128.0.1":           false,
		"100.64.0":              false,
		"100.x.0.1":             false,
		"192.168.1.1":           false,
	}
	for host, want := range cases {
		if got := isTailnetAddress(host); got != want {
			t.Errorf("isTailnetAddress(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestTrackRejectsAfterClose(t *testing.T) {
	f := &loopbackForwarder{conns: map[net.Conn]struct{}{}, closed: true}
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()

	if f.track(client) {
		t.Fatal("track must reject a connection once shutdown has begun")
	}
	if len(f.conns) != 0 {
		t.Fatalf("rejected connection was tracked: %v", f.conns)
	}
}

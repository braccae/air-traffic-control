package proxy

import (
	"context"
	"net"
	"testing"
)

// TestStdDialerDialsLoopback exercises the success path of the default dialer
// against an in-process loopback listener, complementing the invalid-port
// failure covered through Run.
func TestStdDialerDialsLoopback(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen on loopback: %v", err)
	}
	defer ln.Close()

	go func() {
		conn, err := ln.Accept()
		if err == nil {
			_ = conn.Close()
		}
	}()

	conn, err := (&stdDialer{}).Dial(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("Dial(%q) = %v, want a connection", ln.Addr(), err)
	}
	defer conn.Close()

	if got, want := conn.RemoteAddr().String(), ln.Addr().String(); got != want {
		t.Fatalf("remote address = %q, want %q", got, want)
	}
}

package ansqueue

import (
	"context"
	"errors"
	"net"
	"strconv"
	"testing"
	"time"
)

// TestServeClosesConnectionAcceptedAfterShutdown covers the Accept/Close race:
// a connection accepted after shutdown began is untracked and must be closed
// immediately rather than leaked.
func TestServeClosesConnectionAcceptedAfterShutdown(t *testing.T) {
	f := startTestForwarder(t, dialerFunc(func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("no upstream")
	}))

	// Simulate Close having flipped the shutdown flag but not yet closed the
	// listener, so the pending Accept completes with a fresh connection.
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()

	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(f.port)), 5*time.Second)
	if err != nil {
		t.Fatalf("dial forwarder: %v", err)
	}
	defer conn.Close()

	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("a connection accepted after shutdown must be closed by serve")
	}

	f.Close()
}

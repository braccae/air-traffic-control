package websocket

import (
	"io"
	"sync"
	"testing"
	"time"
)

// blockingClosePTY parks its Close until the test releases it, so the Run loop
// can be held inside a client shutdown while the hub itself is closed.
type blockingClosePTY struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func newBlockingClosePTY() *blockingClosePTY {
	return &blockingClosePTY{started: make(chan struct{}), release: make(chan struct{})}
}

func (p *blockingClosePTY) Read([]byte) (int, error)    { return 0, io.EOF }
func (p *blockingClosePTY) Write(b []byte) (int, error) { return len(b), nil }
func (p *blockingClosePTY) Resize(int, int) error       { return nil }
func (p *blockingClosePTY) Close() error {
	p.once.Do(func() { close(p.started) })
	<-p.release
	return nil
}

// TestRunShutsDownWhenUnregisterArrivesAfterClose drives the Run branch that
// handles an unregister racing with hub shutdown: the client's PTY Close parks
// the loop, the hub is closed in the meantime, and Run must shut the remaining
// clients down and return once the unregister finishes.
func TestRunShutsDownWhenUnregisterArrivesAfterClose(t *testing.T) {
	h := NewHub()
	go h.Run()

	pty := newBlockingClosePTY()
	c := newClientForTest(h)
	c.ptySessions["s"] = pty
	h.metrics.ActiveConnections.Add(1)
	h.metrics.ActivePTYSessions.Add(1)

	go func() { h.unregister <- c }()

	select {
	case <-pty.started:
	case <-time.After(3 * time.Second):
		t.Fatal("unregister never reached the client shutdown")
	}

	closed := make(chan struct{})
	go func() {
		h.Close()
		close(closed)
	}()
	waitForCondition(t, 3*time.Second, h.isClosed, "hub did not observe Close")
	close(pty.release)

	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not exit after the unregister case observed the closed hub")
	}

	if got := h.metrics.ActivePTYSessions.Load(); got != 0 {
		t.Fatalf("active_pty_sessions = %d after shutdown, want 0", got)
	}
	if got := h.metrics.ActiveConnections.Load(); got != 0 {
		t.Fatalf("active_connections = %d after shutdown, want 0", got)
	}
}

// TestRunShutsDownWhenBroadcastArrivesAfterClose drives the broadcast branch of
// the same shutdown race: a client lock parks the broadcast fan-out, the hub is
// closed, and Run must shut down once the fan-out completes.
func TestRunShutsDownWhenBroadcastArrivesAfterClose(t *testing.T) {
	h := NewHub()
	// Unbuffered so the send below completes only when Run has received it,
	// proving the loop is inside the broadcast case.
	h.broadcast = make(chan []byte)
	go h.Run()

	c := newClientForTest(h)
	h.mu.Lock()
	h.clients[c] = true
	h.mu.Unlock()
	h.metrics.ActiveConnections.Add(1)

	c.mu.Lock() // park Run inside broadcastMessage
	sent := make(chan struct{})
	go func() {
		h.broadcast <- []byte(`{"type":"parked"}`)
		close(sent)
	}()
	select {
	case <-sent:
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not receive the broadcast")
	}

	closed := make(chan struct{})
	go func() {
		h.Close()
		close(closed)
	}()
	waitForCondition(t, 3*time.Second, h.isClosed, "hub did not observe Close")
	c.mu.Unlock()

	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not exit after the broadcast case observed the closed hub")
	}

	if got := h.metrics.ActiveConnections.Load(); got != 0 {
		t.Fatalf("active_connections = %d after shutdown, want 0", got)
	}
}

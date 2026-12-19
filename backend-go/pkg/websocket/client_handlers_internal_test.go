package websocket

import (
	"testing"

	"air-traffic-control/backend/pkg/nodeapi"
)

func TestClientHandleTerminalData(t *testing.T) {
	c := newClientForTest(NewHub())
	session := newStubPTY()
	c.ptySessions["s1"] = session

	c.handleTerminalData(ClientWSMessage{SessionID: "s1", Data: "hello"})
	if got := session.writtenString(); got != "hello" {
		t.Fatalf("PTY received %q, want %q", got, "hello")
	}

	c.handleTerminalData(ClientWSMessage{SessionID: "unknown", Data: "ignored"})
	if got := session.writtenString(); got != "hello" {
		t.Fatalf("unknown session wrote %q to the PTY", got)
	}
}

func TestClientHandleTerminalInput(t *testing.T) {
	c := newClientForTest(NewHub())
	session := newStubPTY()
	c.ptySessions["s1"] = session

	c.handleTerminalInput(ClientWSMessage{SessionID: "s1", Data: "abc"})
	// Single active session fallback when the id does not match.
	c.handleTerminalInput(ClientWSMessage{SessionID: "stale", Data: "def"})
	if got := session.writtenString(); got != "abcdef" {
		t.Fatalf("PTY received %q, want %q", got, "abcdef")
	}
}

func TestClientHandleTerminalInputLegacyCommandResolvesLocalNode(t *testing.T) {
	node := nodeapi.NewObject()
	node.SetString("ip", "127.0.0.1")
	c := newClientForTest(NewHubWithOptions(HubOptions{Resolver: &stubTerminalResolver{node: node}}))

	c.handleTerminalInput(ClientWSMessage{Command: "uname -a", NodeID: "box"})

	frame := nextFrame(t, c)
	if frame["type"] != "terminal_output" {
		t.Fatalf("frame type = %v, want terminal_output", frame["type"])
	}
}

func TestClientHandleTerminalClose(t *testing.T) {
	c := newClientForTest(NewHub())
	session := newStubPTY()
	c.ptySessions["s1"] = session
	c.hub.metrics.ActivePTYSessions.Add(1)

	c.handleTerminalClose(ClientWSMessage{SessionID: "s1"})
	if !session.isClosed() {
		t.Fatal("terminal_close did not close the PTY session")
	}
	if got := c.hub.metrics.ActivePTYSessions.Load(); got != 0 {
		t.Fatalf("active_pty_sessions = %d, want 0", got)
	}

	// A second close for the same id is a no-op and must not decrement again.
	c.handleTerminalClose(ClientWSMessage{SessionID: "s1"})
	if got := c.hub.metrics.ActivePTYSessions.Load(); got != 0 {
		t.Fatalf("active_pty_sessions = %d after duplicate close, want 0", got)
	}
}

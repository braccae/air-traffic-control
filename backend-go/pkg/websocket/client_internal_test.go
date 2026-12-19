package websocket

import "testing"

func TestClientSendJSONMarshalErrorDropsFrame(t *testing.T) {
	c := newClientForTest(NewHub())

	c.sendJSON(func() {}) // funcs are not JSON-marshalable.

	if got := len(c.send); got != 0 {
		t.Fatalf("send queue length = %d, want 0 after a marshal error", got)
	}
}

func TestClientTrySendAfterShutdown(t *testing.T) {
	c := newClientForTest(NewHub())
	c.hub.metrics.ActiveConnections.Add(1) // balance the release done by shutdown
	c.shutdown()

	c.trySend([]byte(`{"type":"late"}`)) // must not panic on the closed channel.
}

func TestClientReleasePTY(t *testing.T) {
	c := newClientForTest(NewHub())
	registered := newStubPTY()
	other := newStubPTY()
	c.ptySessions["s1"] = registered
	c.hub.metrics.ActivePTYSessions.Add(1)

	if c.releasePTY("s1", other) {
		t.Fatal("releasePTY reported ownership for a different session")
	}
	if c.releasePTY("missing", registered) {
		t.Fatal("releasePTY reported ownership for an unregistered id")
	}
	if c.hub.metrics.ActivePTYSessions.Load() != 1 {
		t.Fatal("releasePTY changed the gauge for a non-owned session")
	}

	if !c.releasePTY("s1", registered) {
		t.Fatal("releasePTY did not report ownership for the registered session")
	}
	if _, ok := c.ptySessions["s1"]; ok {
		t.Fatal("releasePTY left the session registered")
	}
	if got := c.hub.metrics.ActivePTYSessions.Load(); got != 0 {
		t.Fatalf("active_pty_sessions = %d, want 0", got)
	}
}

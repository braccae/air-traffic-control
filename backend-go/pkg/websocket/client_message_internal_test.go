package websocket

import "testing"

func TestHandleMessageIgnoresInvalidJSON(t *testing.T) {
	c := newClientForTest(NewHub())

	c.handleMessage([]byte("{not json"))

	if got := len(c.send); got != 0 {
		t.Fatalf("send queue length = %d, want 0 after an invalid frame", got)
	}
}

func TestHandleMessageDispatchesTerminalData(t *testing.T) {
	c := newClientForTest(NewHub())
	session := newStubPTY()
	c.ptySessions["s1"] = session

	c.handleMessage([]byte(`{"type":"terminal_data","sessionId":"s1","data":"via-message"}`))

	if got := session.writtenString(); got != "via-message" {
		t.Fatalf("PTY received %q, want %q", got, "via-message")
	}
}

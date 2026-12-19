package websocket

import "testing"

func TestBroadcastJSONDropsUnmarshalablePayload(t *testing.T) {
	h := NewHub()

	h.BroadcastJSON(func() {}) // funcs are not JSON-marshalable.

	if got := len(h.broadcast); got != 0 {
		t.Fatalf("broadcast queue length = %d, want 0 after a marshal error", got)
	}
}

func TestBroadcastJSONAfterCloseDropsMessage(t *testing.T) {
	h := NewHub()
	h.Close()

	h.BroadcastJSON(map[string]any{"type": "late"})

	if got := len(h.broadcast); got != 0 {
		t.Fatalf("broadcast queue length = %d, want 0 after Close", got)
	}
}

func TestBroadcastJSONFullQueueDropsMessage(t *testing.T) {
	h := NewHub()
	for len(h.broadcast) < cap(h.broadcast) {
		h.broadcast <- []byte("filler")
	}

	h.BroadcastJSON(map[string]any{"type": "dropped"})

	if got, want := len(h.broadcast), cap(h.broadcast); got != want {
		t.Fatalf("broadcast queue length = %d, want %d: a full queue must drop, not block or grow", got, want)
	}
}

func TestBroadcastConnectionUpdateWithoutRegistryIsNoop(t *testing.T) {
	h := NewHub()

	h.BroadcastConnectionUpdate()

	if h.connBroadcastTimer != nil {
		t.Fatal("BroadcastConnectionUpdate scheduled a timer without a connection registry")
	}
}

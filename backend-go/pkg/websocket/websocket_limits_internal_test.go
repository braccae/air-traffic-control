package websocket

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gorilla "github.com/gorilla/websocket"
)

func newTestWSServer(t *testing.T, h *Hub, ac AccessControl) string {
	t.Helper()
	go h.Run()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeWSWithAccess(w, r, ac)
	}))
	t.Cleanup(func() {
		server.Close()
		h.Close()
	})
	return "ws" + strings.TrimPrefix(server.URL, "http")
}

func readFrame(t *testing.T, ws *gorilla.Conn) map[string]any {
	t.Helper()
	if err := ws.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	_, raw, err := ws.ReadMessage()
	if err != nil {
		t.Fatalf("read message: %v", err)
	}
	var frame map[string]any
	if err := json.Unmarshal(raw, &frame); err != nil {
		t.Fatalf("frame is not JSON: %v", err)
	}
	return frame
}

// waitForFrame reads frames until one matches wantType, skipping initial state.
func waitForFrame(t *testing.T, ws *gorilla.Conn, wantType string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		frame := readFrame(t, ws)
		if frame["type"] == wantType {
			return frame
		}
	}
	t.Fatalf("did not receive frame type %q", wantType)
	return nil
}

func TestReadPumpRejectsOversizedFrame(t *testing.T) {
	h := NewHub()
	url := newTestWSServer(t, h, fixedAccess(false))
	ws, _, err := gorilla.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	// Exceed the inbound limit; the server must close the connection instead
	// of allocating the frame.
	_ = ws.WriteMessage(gorilla.TextMessage, make([]byte, wsMaxMessageBytes+1024))

	// Drain initial-state frames until the server closes the connection.
	var readErr error
	for i := 0; i < 100; i++ {
		_ = ws.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, _, readErr = ws.ReadMessage(); readErr != nil {
			break
		}
	}
	if readErr == nil {
		t.Fatal("expected the oversized frame to terminate the connection")
	}
	if !gorilla.IsCloseError(readErr, gorilla.CloseMessageTooBig) &&
		!strings.Contains(readErr.Error(), "close") &&
		!strings.Contains(readErr.Error(), "reset") &&
		!strings.Contains(readErr.Error(), "EOF") {
		t.Fatalf("unexpected oversized frame read error: %v", readErr)
	}
	_ = ws.Close()

	waitForCondition(t, 3*time.Second, func() bool {
		return h.GetMetrics()["active_connections"].(int64) == 0
	}, "active_connections did not return to zero after oversized frame")

	// The hub must still accept and route a normal client.
	ws2, _, err := gorilla.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial after oversized frame: %v", err)
	}
	defer ws2.Close()
	if err := ws2.WriteMessage(gorilla.TextMessage, []byte(`{"type":"terminal_start","sessionId":"s1"}`)); err != nil {
		t.Fatalf("write small control message: %v", err)
	}
	frame := waitForFrame(t, ws2, "terminal_exit")
	if frame["code"] != float64(1) {
		t.Fatalf("terminal_exit code = %v, want 1", frame["code"])
	}
}

func TestReadPumpRoutesSmallControlMessage(t *testing.T) {
	h := NewHub()
	url := newTestWSServer(t, h, fixedAccess(false))
	ws, _, err := gorilla.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer ws.Close()

	msg := `{"type":"terminal_start","sessionId":"s1"}`
	if len(msg) >= wsMaxMessageBytes {
		t.Fatalf("test message unexpectedly large: %d", len(msg))
	}
	if err := ws.WriteMessage(gorilla.TextMessage, []byte(msg)); err != nil {
		t.Fatalf("write: %v", err)
	}

	expected := []string{"terminal_data", "terminal_exit"}
	for _, want := range expected {
		frame := waitForFrame(t, ws, want)
		if want == "terminal_exit" && frame["code"] != float64(1) {
			t.Fatalf("terminal_exit code = %v, want 1", frame["code"])
		}
	}
}

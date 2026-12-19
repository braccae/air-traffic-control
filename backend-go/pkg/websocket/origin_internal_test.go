package websocket

import (
	"net/http/httptest"
	"testing"
)

func TestCheckOriginAllowsOriginPortMatchingRequestPort(t *testing.T) {
	// Origin host differs from the request host, so the same-origin shortcut
	// does not apply; the dev-port check then falls through to comparing the
	// origin port with the request's own port.
	req := httptest.NewRequest("GET", "http://127.0.0.1:9000/ws", nil)
	req.Host = "127.0.0.1:9000"
	req.Header.Set("Origin", "http://localhost:9000")

	if !CheckOrigin(req) {
		t.Fatal("CheckOrigin rejected a localhost origin on the request's own non-dev port")
	}
}

func TestCheckOriginRejectsOriginPortMismatch(t *testing.T) {
	req := httptest.NewRequest("GET", "http://127.0.0.1:9000/ws", nil)
	req.Host = "127.0.0.1:9000"
	req.Header.Set("Origin", "http://localhost:9001")

	if CheckOrigin(req) {
		t.Fatal("CheckOrigin accepted a localhost origin on a different non-dev port")
	}
}

package websocket

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gorilla "github.com/gorilla/websocket"

	"air-traffic-control/backend/pkg/clusterapi"
)

func TestServeWSUpgradeFailureCountsMetrics(t *testing.T) {
	h := NewHub()

	// A plain HTTP request cannot be upgraded: the failure must be counted and
	// must not leave a connection slot taken.
	h.ServeWS(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://localhost:8080/ws", nil))

	m := h.GetMetrics()
	if got := m["failed_upgrades"].(int64); got != 1 {
		t.Fatalf("failed_upgrades = %d, want 1", got)
	}
	if got := m["connection_errors"].(int64); got != 1 {
		t.Fatalf("connection_errors = %d, want 1", got)
	}
	if got := m["active_connections"].(int64); got != 0 {
		t.Fatalf("active_connections = %d, want 0 after a failed upgrade", got)
	}
}

func TestServeWSReleasesClientWhenHubClosesBeforeRegistration(t *testing.T) {
	connReg := clusterapi.NewConnectionRegistry()
	h := NewHubWithOptions(HubOptions{ConnReg: connReg})
	// Run is deliberately not started: the upgraded client blocks on the
	// register channel, so closing the hub deterministically takes the done
	// branch instead of registering it.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeWS(w, r)
	}))
	defer server.Close()

	header := http.Header{}
	header.Set("Origin", "http://localhost:5173")
	ws, _, err := gorilla.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), header)
	if err != nil {
		t.Fatalf("dial websocket: %v", err)
	}
	defer ws.Close()

	h.Close()

	waitForCondition(t, 3*time.Second, func() bool {
		return h.GetMetrics()["active_connections"].(int64) == 0
	}, "active_connections did not return to zero after Close")
	waitForCondition(t, 3*time.Second, func() bool {
		return connReg.Snapshot().Total == 0
	}, "connection registry entry was not released after Close")
}

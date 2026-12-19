package websocket

import (
	"context"
	"sync"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/clusterapi"
	"air-traffic-control/backend/pkg/terminal"
)

func TestClientHandleTerminalStartDefaultsAndReplacement(t *testing.T) {
	first := newStubPTY()
	second := newStubPTY()
	sessions := []*stubPTY{first, second}
	var mu sync.Mutex
	var gotCols, gotRows []int
	next := 0

	hub := NewHubWithOptions(HubOptions{
		OpenPTY: func(ctx context.Context, target string, cols, rows int) (terminal.PTYSession, error) {
			mu.Lock()
			defer mu.Unlock()
			gotCols = append(gotCols, cols)
			gotRows = append(gotRows, rows)
			session := sessions[next]
			next++
			return session, nil
		},
	})
	c := newClientForTest(hub)
	c.ctx = context.Background()

	c.handleTerminalStart(ClientWSMessage{SessionID: "s", Host: "target"})
	waitForCondition(t, 3*time.Second, func() bool {
		m := hub.GetMetrics()
		return m["active_pty_sessions"].(int64) == 1 && m["total_pty_sessions"].(int64) == 1
	}, "first PTY session was not registered")

	// Same session id: the previous session must be replaced, not double-counted.
	c.handleTerminalStart(ClientWSMessage{SessionID: "s", Host: "target", Cols: 120, Rows: 40})
	waitForCondition(t, 3*time.Second, func() bool {
		return hub.GetMetrics()["total_pty_sessions"].(int64) == 2
	}, "second PTY session was not registered")
	if !first.isClosed() {
		t.Fatal("replaced PTY session was not closed")
	}
	if got := hub.GetMetrics()["active_pty_sessions"].(int64); got != 1 {
		t.Fatalf("active_pty_sessions = %d after replacement, want 1", got)
	}

	mu.Lock()
	cols, rows := append([]int(nil), gotCols...), append([]int(nil), gotRows...)
	mu.Unlock()
	if len(cols) != 2 || cols[0] != 80 || rows[0] != 24 || cols[1] != 120 || rows[1] != 40 {
		t.Fatalf("PTY dimensions = cols %v rows %v, want cols [80 120] rows [24 40]", cols, rows)
	}

	c.handleTerminalClose(ClientWSMessage{SessionID: "s"})
	waitForCondition(t, 3*time.Second, func() bool {
		return hub.GetMetrics()["active_pty_sessions"].(int64) == 0
	}, "active PTY gauge did not return to zero")
}

func TestClientHandleTerminalStartClosedClientClosesLateSession(t *testing.T) {
	session := newStubPTY()
	hub := NewHubWithOptions(HubOptions{
		OpenPTY: func(ctx context.Context, target string, cols, rows int) (terminal.PTYSession, error) {
			return session, nil
		},
	})
	hub.metrics.ActiveConnections.Add(1) // balance the release done by shutdown
	c := newClientForTest(hub)
	c.ctx = context.Background()
	c.shutdown()

	c.handleTerminalStart(ClientWSMessage{SessionID: "s", NodeID: "localhost"})

	if !session.isClosed() {
		t.Fatal("session created after client shutdown was not closed")
	}
	if got := hub.GetMetrics()["active_pty_sessions"].(int64); got != 0 {
		t.Fatalf("active_pty_sessions = %d, want 0", got)
	}
}

func TestClientStreamPTYReleasesConnectionRegistry(t *testing.T) {
	connReg := clusterapi.NewConnectionRegistry()
	hub := NewHubWithOptions(HubOptions{
		ConnReg: connReg,
		OpenPTY: func(ctx context.Context, target string, cols, rows int) (terminal.PTYSession, error) {
			return newStubPTY(), nil
		},
	})
	c := newClientForTest(hub)
	c.ctx = context.Background()

	c.handleTerminalStart(ClientWSMessage{SessionID: "s", NodeID: "node-1"})
	waitForCondition(t, 3*time.Second, func() bool {
		return connReg.Snapshot().Total == 1
	}, "PTY connection was not registered")

	c.handleTerminalClose(ClientWSMessage{SessionID: "s"})
	waitForCondition(t, 3*time.Second, func() bool {
		return connReg.Snapshot().Total == 0
	}, "PTY connection was not released")
}

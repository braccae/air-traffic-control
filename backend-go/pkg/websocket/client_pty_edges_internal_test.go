package websocket

import (
	"context"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/terminal"
)

// recordingPTY records Resize calls so handler fallbacks can be asserted
// without a real terminal.
type recordingPTY struct {
	*stubPTY
	cols int
	rows int
}

func (r *recordingPTY) Resize(cols, rows int) error {
	r.cols, r.rows = cols, rows
	return nil
}

func TestHandleTerminalStartGeneratesSessionID(t *testing.T) {
	session := newStubPTY()
	hub := NewHubWithOptions(HubOptions{
		OpenPTY: func(ctx context.Context, target string, cols, rows int) (terminal.PTYSession, error) {
			return session, nil
		},
	})
	c := newClientForTest(hub) // ctx stays nil: the handler must fall back to Background.

	c.handleTerminalStart(ClientWSMessage{Host: "target"})

	waitForCondition(t, 3*time.Second, func() bool {
		return hub.GetMetrics()["active_pty_sessions"].(int64) == 1
	}, "PTY session was not registered")

	c.mu.Lock()
	ids := make([]string, 0, len(c.ptySessions))
	for id := range c.ptySessions {
		ids = append(ids, id)
	}
	c.mu.Unlock()
	if len(ids) != 1 || !strings.HasPrefix(ids[0], "pty-") {
		t.Fatalf("session ids = %v, want one generated id with the pty- prefix", ids)
	}

	_ = session.Close()
	waitForCondition(t, 3*time.Second, func() bool {
		return hub.GetMetrics()["active_pty_sessions"].(int64) == 0
	}, "active_pty_sessions did not return to zero")
}

func TestHandleTerminalStartNilSessionReportsError(t *testing.T) {
	hub := NewHubWithOptions(HubOptions{
		OpenPTY: func(ctx context.Context, target string, cols, rows int) (terminal.PTYSession, error) {
			return nil, nil // a spawn that "succeeds" without a session is still an error.
		},
	})
	c := newClientForTest(hub)
	c.ctx = context.Background()

	c.handleTerminalStart(ClientWSMessage{SessionID: "s", Host: "ghost", NodeID: "n1"})

	for _, want := range []string{"terminal_data", "terminal_output", "terminal_exit"} {
		if got := nextFrame(t, c)["type"]; got != want {
			t.Fatalf("frame type = %v, want %s", got, want)
		}
	}
	if got := hub.GetMetrics()["failed_pty_spawns"].(int64); got != 1 {
		t.Fatalf("failed_pty_spawns = %d, want 1", got)
	}
	if got := hub.GetMetrics()["active_pty_sessions"].(int64); got != 0 {
		t.Fatalf("active_pty_sessions = %d, want 0", got)
	}
}

func TestStreamPTYClosesSessionStillRegistered(t *testing.T) {
	session := newStubPTY()
	hub := NewHubWithOptions(HubOptions{
		OpenPTY: func(ctx context.Context, target string, cols, rows int) (terminal.PTYSession, error) {
			return session, nil
		},
	})
	c := newClientForTest(hub)
	c.ctx = context.Background()

	c.handleTerminalStart(ClientWSMessage{SessionID: "s", Host: "target"})
	waitForCondition(t, 3*time.Second, func() bool {
		return hub.GetMetrics()["active_pty_sessions"].(int64) == 1
	}, "PTY session was not registered")

	// The stream ends on its own (EOF) while the session is still registered:
	// the streaming goroutine must release and close it exactly once.
	_ = session.Close()

	waitForCondition(t, 3*time.Second, func() bool {
		return hub.GetMetrics()["active_pty_sessions"].(int64) == 0
	}, "active_pty_sessions did not return to zero after stream EOF")
	waitForCondition(t, 3*time.Second, func() bool {
		return len(c.send) > 0
	}, "streamPTY did not queue terminal_exit on EOF")
	if got := nextFrame(t, c)["type"]; got != "terminal_exit" {
		t.Fatalf("frame type = %v, want terminal_exit", got)
	}
}

func TestHandleTerminalResizeSingleSessionFallback(t *testing.T) {
	c := newClientForTest(NewHub())
	session := &recordingPTY{stubPTY: newStubPTY()}
	c.ptySessions["s1"] = session

	// Unknown id with exactly one active session: resize that session.
	c.handleTerminalResize(ClientWSMessage{SessionID: "stale", Cols: 132, Rows: 43})
	if session.cols != 132 || session.rows != 43 {
		t.Fatalf("resize = %dx%d, want 132x43", session.cols, session.rows)
	}

	// Non-positive dimensions are ignored.
	c.handleTerminalResize(ClientWSMessage{SessionID: "s1", Cols: 0, Rows: 0})
	if session.cols != 132 || session.rows != 43 {
		t.Fatalf("resize with zero dimensions changed the session to %dx%d", session.cols, session.rows)
	}
}

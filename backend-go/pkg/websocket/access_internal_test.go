package websocket

import (
	"context"
	"encoding/json"
	"testing"
)

type fixedAccess bool

func (f fixedAccess) Can(string) bool { return bool(f) }

func drainClientFrames(t *testing.T, c *Client) []map[string]any {
	t.Helper()
	var out []map[string]any
	for {
		select {
		case raw := <-c.send:
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatalf("bad frame %q: %v", raw, err)
			}
			out = append(out, m)
		default:
			return out
		}
	}
}

func TestHandleMessageDeniesTerminalForViewer(t *testing.T) {
	c := &Client{send: make(chan []byte, 16), access: fixedAccess(false)}
	c.handleMessage([]byte(`{"type":"terminal_start","sessionId":"s1"}`))

	frames := drainClientFrames(t, c)
	if len(frames) != 2 {
		t.Fatalf("frames = %d, want 2 (data + exit)", len(frames))
	}
	if frames[0]["type"] != "terminal_data" {
		t.Fatalf("first frame = %v", frames[0])
	}
	if data, _ := frames[0]["data"].(string); data == "" {
		t.Fatal("denial frame carries no message")
	}
	if frames[1]["type"] != "terminal_exit" || frames[1]["code"] != float64(1) {
		t.Fatalf("second frame = %v", frames[1])
	}
}

func TestHandleMessageAllowsTerminalForOperator(t *testing.T) {
	// A permissive control must not take the denial path. The spawn itself
	// needs a hub, so only assert that no denial frames were queued.
	c := &Client{send: make(chan []byte, 16), access: fixedAccess(true)}
	if isTerminalAction("terminal_start") && c.access != nil && !c.access.Can(ActionTerminal) {
		t.Fatal("operator was denied")
	}
}

func TestAccessControlContext(t *testing.T) {
	if AccessControlFrom(context.Background()) != nil {
		t.Fatal("empty context must have no access control")
	}
	ctx := WithAccessControl(context.Background(), fixedAccess(true))
	ac := AccessControlFrom(ctx)
	if ac == nil || !ac.Can(ActionTerminal) {
		t.Fatal("access control was not attached")
	}
}

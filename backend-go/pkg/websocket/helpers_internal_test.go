package websocket

import (
	"bytes"
	"encoding/json"
	"io"
	"sync"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/nodeapi"
	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/terminal"
)

// stubPTY is an in-process terminal.PTYSession used by the internal tests. Its
// Read blocks until Close so a streaming goroutine can be parked and released
// deterministically.
type stubPTY struct {
	mu      sync.Mutex
	written bytes.Buffer
	closed  chan struct{}
	once    sync.Once
}

func newStubPTY() *stubPTY {
	return &stubPTY{closed: make(chan struct{})}
}

func (s *stubPTY) Read(p []byte) (int, error) {
	<-s.closed
	return 0, io.EOF
}

func (s *stubPTY) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.written.Write(p)
}

func (s *stubPTY) Resize(cols, rows int) error { return nil }

func (s *stubPTY) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

func (s *stubPTY) isClosed() bool {
	select {
	case <-s.closed:
		return true
	default:
		return false
	}
}

func (s *stubPTY) writtenString() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.written.String()
}

// stubTerminalResolver implements terminal.NodeResolver.
type stubTerminalResolver struct {
	node    *nodeapi.Object
	err     error
	queries []string
}

func (s *stubTerminalResolver) FindNode(query string) (*nodeapi.Object, error) {
	s.queries = append(s.queries, query)
	return s.node, s.err
}

// stubFactsResolver implements plugin.NodeResolver.
type stubFactsResolver struct {
	facts plugin.HostFacts
	found bool
	err   error
}

func (s stubFactsResolver) ResolveNode(string) (plugin.HostFacts, bool, error) {
	return s.facts, s.found, s.err
}

// newClientForTest builds a Client with the minimal in-memory plumbing the
// handler tests need, without a websocket connection.
func newClientForTest(h *Hub) *Client {
	return &Client{
		hub:         h,
		send:        make(chan []byte, 64),
		ptySessions: make(map[string]terminal.PTYSession),
	}
}

// waitForCondition polls cond on a short tick until it reports true and fails
// once timeout expires. The deadline is the bound; the tick only controls how
// often the condition is re-checked.
func waitForCondition(t *testing.T, timeout time.Duration, cond func() bool, format string, args ...any) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		if cond() {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatalf(format, args...)
		}
		<-ticker.C
	}
}

// nextFrame pops one queued JSON frame from the client's send channel.
func nextFrame(t *testing.T, c *Client) map[string]any {
	t.Helper()
	select {
	case raw := <-c.send:
		var frame map[string]any
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatalf("queued frame is not JSON: %v", err)
		}
		return frame
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for a queued frame")
		return nil
	}
}

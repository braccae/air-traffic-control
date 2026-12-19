package websocket_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	gorilla "github.com/gorilla/websocket"

	"air-traffic-control/backend/pkg/clusterapi"
	"air-traffic-control/backend/pkg/terminal"
	"air-traffic-control/backend/pkg/websocket"
)

func TestCheckOrigin(t *testing.T) {
	tests := []struct {
		name    string
		host    string
		origin  string
		allowed bool
	}{
		{
			name:    "empty origin (CLI/tests)",
			host:    "localhost:8080",
			origin:  "",
			allowed: true,
		},
		{
			name:    "same-origin exact match",
			host:    "100.97.159.101:8080",
			origin:  "http://100.97.159.101:8080",
			allowed: true,
		},
		{
			name:    "tailscale domain .ts.net",
			host:    "100.97.159.101:8080",
			origin:  "https://dev-pc.leo-banjo.ts.net",
			allowed: true,
		},
		{
			name:    "tailscale subdomain with dev port",
			host:    "100.97.159.101:8080",
			origin:  "http://dev-pc.leo-banjo.ts.net:5173",
			allowed: true,
		},
		{
			name:    "localhost dev port 5173",
			host:    "localhost:8080",
			origin:  "http://localhost:5173",
			allowed: true,
		},
		{
			name:    "127.0.0.1 dev port 3000",
			host:    "127.0.0.1:8080",
			origin:  "http://127.0.0.1:3000",
			allowed: true,
		},
		{
			name:    "127.0.0.1 dev port 18090",
			host:    "127.0.0.1:18090",
			origin:  "http://127.0.0.1:18090",
			allowed: true,
		},
		{
			name:    "unauthorized external origin",
			host:    "localhost:8080",
			origin:  "http://evil-attacker.com",
			allowed: false,
		},
		{
			name:    "malformed origin",
			host:    "localhost:8080",
			origin:  "://bad",
			allowed: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodGet, "http://"+tt.host+"/ws", nil)
			req.Host = tt.host
			if tt.origin != "" {
				req.Header.Set("Origin", tt.origin)
			}
			got := websocket.CheckOrigin(req)
			if got != tt.allowed {
				t.Errorf("CheckOrigin() = %v, want %v (origin=%s, host=%s)", got, tt.allowed, tt.origin, tt.host)
			}
		})
	}
}

func TestHub_ConnectAndInitialState(t *testing.T) {
	connReg := clusterapi.NewConnectionRegistry()
	logStore := clusterapi.NewLogStore()
	logStore.Record(clusterapi.LogEntry{
		Kind:    clusterapi.KindApp,
		Level:   "info",
		Message: "test coordinator startup",
	})

	hub := websocket.NewHubWithOptions(websocket.HubOptions{
		ConnReg:  connReg,
		LogStore: logStore,
	})
	go hub.Run()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.ServeWS(w, r)
	}))
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws"
	header := http.Header{}
	header.Set("Origin", "http://localhost:5173")

	ws, _, err := gorilla.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		t.Fatalf("failed to dial websocket: %v", err)
	}
	defer ws.Close()

	// Wait and read messages sent upon connection
	receivedInit := false
	receivedInitialState := false
	receivedClusterLog := false
	receivedConns := false

	_ = ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	for i := 0; i < 6; i++ {
		_, msgBytes, err := ws.ReadMessage()
		if err != nil {
			break
		}
		var frame map[string]any
		if err := json.Unmarshal(msgBytes, &frame); err == nil {
			msgType, _ := frame["type"].(string)
			switch msgType {
			case "init":
				receivedInit = true
			case "initial_state":
				receivedInitialState = true
			case "cluster_log_batch":
				receivedClusterLog = true
			case "connections_updated":
				receivedConns = true
			}
		}
		if receivedInit && receivedInitialState && receivedClusterLog && receivedConns {
			break
		}
	}

	if !receivedInit {
		t.Errorf("expected 'init' message on connection")
	}
	if !receivedInitialState {
		t.Errorf("expected 'initial_state' message on connection")
	}
	if !receivedClusterLog {
		t.Errorf("expected 'cluster_log_batch' message on connection")
	}
	if !receivedConns {
		t.Errorf("expected 'connections_updated' message on connection")
	}
}

func TestHub_TerminalPTYLifecycle(t *testing.T) {
	hub := websocket.NewHub()
	go hub.Run()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.ServeWS(w, r)
	}))
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws"
	header := http.Header{}
	header.Set("Origin", "http://localhost:5173")

	ws, _, err := gorilla.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		t.Fatalf("failed to dial websocket: %v", err)
	}
	defer ws.Close()

	// Drain init frames: read until we see initial_state
	_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		_, msgBytes, err := ws.ReadMessage()
		if err != nil {
			break
		}
		var frame map[string]any
		if err := json.Unmarshal(msgBytes, &frame); err == nil {
			if frame["type"] == "init" || frame["type"] == "initial_state" {
				break
			}
		}
	}

	// 1. Send terminal_init / terminal_start
	sessionID := "test-session-1"
	initReq := map[string]any{
		"type":      "terminal_init",
		"sessionId": sessionID,
		"nodeId":    "localhost",
		"cols":      80,
		"rows":      24,
	}
	if err := ws.WriteJSON(initReq); err != nil {
		t.Fatalf("failed to send terminal_init: %v", err)
	}

	// 2. Read output from spawned PTY shell
	gotOutput := false
	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	for i := 0; i < 20; i++ {
		_, msgBytes, err := ws.ReadMessage()
		if err != nil {
			t.Logf("ReadMessage err: %v", err)
			break
		}
		var frame map[string]any
		if err := json.Unmarshal(msgBytes, &frame); err == nil {
			t.Logf("Got frame: type=%v", frame["type"])
			if frame["type"] == "terminal_data" || frame["type"] == "terminal_output" {
				gotOutput = true
				break
			}
		}
	}
	if !gotOutput {
		t.Errorf("expected terminal_data or terminal_output frame from PTY")
	}

	// 3. Send terminal_resize
	resizeReq := map[string]any{
		"type":      "terminal_resize",
		"sessionId": sessionID,
		"cols":      100,
		"rows":      30,
	}
	if err := ws.WriteJSON(resizeReq); err != nil {
		t.Fatalf("failed to send terminal_resize: %v", err)
	}

	// 4. Send terminal_input
	inputReq := map[string]any{
		"type":      "terminal_input",
		"sessionId": sessionID,
		"data":      "echo test-input\n",
	}
	if err := ws.WriteJSON(inputReq); err != nil {
		t.Fatalf("failed to send terminal_input: %v", err)
	}

	// 5. Send terminal_close
	closeReq := map[string]any{
		"type":      "terminal_close",
		"sessionId": sessionID,
	}
	if err := ws.WriteJSON(closeReq); err != nil {
		t.Fatalf("failed to send terminal_close: %v", err)
	}
}

func TestHub_BroadcastStreams(t *testing.T) {
	hub := websocket.NewHub()
	go hub.Run()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.ServeWS(w, r)
	}))
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws"
	header := http.Header{}
	header.Set("Origin", "http://localhost:5173")

	ws, _, err := gorilla.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		t.Fatalf("failed to dial websocket: %v", err)
	}
	defer ws.Close()

	// Drain initial frames
	_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		_, msgBytes, err := ws.ReadMessage()
		if err != nil {
			break
		}
		var frame map[string]any
		if err := json.Unmarshal(msgBytes, &frame); err == nil {
			if frame["type"] == "init" || frame["type"] == "initial_state" {
				break
			}
		}
	}

	// Broadcast tasks_update
	hub.BroadcastJSON(map[string]any{
		"type":   "tasks_update",
		"taskId": "task-test-1",
	})

	// Broadcast playbook_log
	hub.BroadcastJSON(map[string]any{
		"type":   "playbook_log",
		"taskId": "task-test-1",
		"output": "ok: [localhost]",
	})

	// Broadcast cluster_log
	hub.BroadcastJSON(map[string]any{
		"type":    "cluster_log",
		"message": "test cluster log",
	})

	// Broadcast connections_update
	hub.BroadcastJSON(map[string]any{
		"type":  "connections_update",
		"total": 5,
	})

	receivedTasks := false
	receivedPlaybook := false
	receivedClusterLog := false
	receivedConnections := false

	_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
	for i := 0; i < 10; i++ {
		_, msgBytes, err := ws.ReadMessage()
		if err != nil {
			break
		}
		var frame map[string]any
		if err := json.Unmarshal(msgBytes, &frame); err == nil {
			switch frame["type"] {
			case "tasks_update":
				receivedTasks = true
			case "playbook_log":
				receivedPlaybook = true
			case "cluster_log":
				receivedClusterLog = true
			case "connections_update":
				receivedConnections = true
			}
		}
		if receivedTasks && receivedPlaybook && receivedClusterLog && receivedConnections {
			break
		}
	}

	if !receivedTasks {
		t.Errorf("expected tasks_update broadcast")
	}
	if !receivedPlaybook {
		t.Errorf("expected playbook_log broadcast")
	}
	if !receivedClusterLog {
		t.Errorf("expected cluster_log broadcast")
	}
	if !receivedConnections {
		t.Errorf("expected connections_update broadcast")
	}
}

func TestHub_Metrics(t *testing.T) {
	hub := websocket.NewHub()
	go hub.Run()

	// Initial metrics should be zero
	metrics := hub.GetMetrics()
	if metrics["total_connections"].(int64) != 0 {
		t.Errorf("expected total_connections=0, got %v", metrics["total_connections"])
	}
	if metrics["active_connections"].(int64) != 0 {
		t.Errorf("expected active_connections=0, got %v", metrics["active_connections"])
	}
	if metrics["total_pty_sessions"].(int64) != 0 {
		t.Errorf("expected total_pty_sessions=0, got %v", metrics["total_pty_sessions"])
	}
	if metrics["active_pty_sessions"].(int64) != 0 {
		t.Errorf("expected active_pty_sessions=0, got %v", metrics["active_pty_sessions"])
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.ServeWS(w, r)
	}))
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws"
	header := http.Header{}
	header.Set("Origin", "http://localhost:5173")

	ws, _, err := gorilla.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		t.Fatalf("failed to dial websocket: %v", err)
	}
	defer ws.Close()

	// Wait for connection to register
	time.Sleep(50 * time.Millisecond)

	metrics = hub.GetMetrics()
	if metrics["total_connections"].(int64) != 1 {
		t.Errorf("expected total_connections=1 after connect, got %v", metrics["total_connections"])
	}
	if metrics["active_connections"].(int64) != 1 {
		t.Errorf("expected active_connections=1 after connect, got %v", metrics["active_connections"])
	}

	// Send terminal_init to spawn PTY
	sessionID := "metrics-test-session"
	initReq := map[string]any{
		"type":      "terminal_init",
		"sessionId": sessionID,
		"nodeId":    "localhost",
		"cols":      80,
		"rows":      24,
	}
	if err := ws.WriteJSON(initReq); err != nil {
		t.Fatalf("failed to send terminal_init: %v", err)
	}

	// Wait for PTY to spawn
	time.Sleep(100 * time.Millisecond)

	metrics = hub.GetMetrics()
	if metrics["total_pty_sessions"].(int64) != 1 {
		t.Errorf("expected total_pty_sessions=1 after PTY spawn, got %v", metrics["total_pty_sessions"])
	}
	if metrics["active_pty_sessions"].(int64) != 1 {
		t.Errorf("expected active_pty_sessions=1 after PTY spawn, got %v", metrics["active_pty_sessions"])
	}

	// Close websocket
	ws.Close()
	time.Sleep(50 * time.Millisecond)

	metrics = hub.GetMetrics()
	if metrics["active_connections"].(int64) != 0 {
		t.Errorf("expected active_connections=0 after disconnect, got %v", metrics["active_connections"])
	}
	if metrics["active_pty_sessions"].(int64) != 0 {
		t.Errorf("expected active_pty_sessions=0 after disconnect, got %v", metrics["active_pty_sessions"])
	}
}

// --- lifecycle regression tests ---

// fakePTYSession is a terminal.PTYSession whose Read blocks until Close.
type fakePTYSession struct {
	closed chan struct{}
	once   sync.Once
}

func newFakePTYSession() *fakePTYSession {
	return &fakePTYSession{closed: make(chan struct{})}
}

func (f *fakePTYSession) Read(p []byte) (int, error) {
	<-f.closed
	return 0, io.EOF
}

func (f *fakePTYSession) Write(p []byte) (int, error) { return len(p), nil }

func (f *fakePTYSession) Resize(cols, rows int) error { return nil }

func (f *fakePTYSession) Close() error {
	f.once.Do(func() { close(f.closed) })
	return nil
}

func (f *fakePTYSession) isClosed() bool {
	select {
	case <-f.closed:
		return true
	default:
		return false
	}
}

// dialTestHub starts hub, serves it over httptest and returns a connected
// websocket client. Everything is torn down with the test.
func dialTestHub(t *testing.T, hub *websocket.Hub) *gorilla.Conn {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.ServeWS(w, r)
	}))
	t.Cleanup(server.Close)

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws"
	header := http.Header{}
	header.Set("Origin", "http://localhost:5173")
	ws, _, err := gorilla.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		t.Fatalf("failed to dial websocket: %v", err)
	}
	t.Cleanup(func() { ws.Close() })
	return ws
}

func sendTerminalInit(t *testing.T, ws *gorilla.Conn, sessionID string) {
	t.Helper()
	if err := ws.WriteJSON(map[string]any{
		"type":      "terminal_init",
		"sessionId": sessionID,
		"nodeId":    "localhost",
		"cols":      80,
		"rows":      24,
	}); err != nil {
		t.Fatalf("failed to send terminal_init: %v", err)
	}
}

func waitForMetric(t *testing.T, hub *websocket.Hub, key string, want int64) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if got, ok := hub.GetMetrics()[key].(int64); ok && got == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("metric %s = %v, want %d", key, hub.GetMetrics()[key], want)
}

// waitForActiveConnections waits (bounded) for the connection gauge to reach
// want and fails if it ever goes negative. Hub.Close intentionally does not
// wait for per-client goroutines, so the final release of an accepted client
// can land just after Close returns; it then verifies the gauge stays at want
// while any late release settles.
func waitForActiveConnections(t *testing.T, hub *websocket.Hub, want int64) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		got := hub.GetMetrics()["active_connections"].(int64)
		if got < 0 {
			t.Fatalf("active_connections = %d, must never be negative", got)
		}
		if got == want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("active_connections = %d, want %d", got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
	settleUntil := time.Now().Add(100 * time.Millisecond)
	for time.Now().Before(settleUntil) {
		if got := hub.GetMetrics()["active_connections"].(int64); got != want {
			t.Fatalf("active_connections = %d after settling, want %d (must never be negative)", got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func closeWithin(t *testing.T, hub *websocket.Hub) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		hub.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Hub.Close did not return within 5s")
	}
}

func TestHub_Close_IdleClient(t *testing.T) {
	hub := websocket.NewHub()
	go hub.Run()
	ws := dialTestHub(t, hub)
	waitForMetric(t, hub, "active_connections", 1)

	closeWithin(t, hub)

	// The client connection must actually be closed: reading eventually fails
	// with something other than a deadline timeout.
	_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		_, _, err := ws.ReadMessage()
		if err == nil {
			continue
		}
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			t.Fatalf("websocket connection was not closed by Hub.Close: %v", err)
		}
		break
	}

	waitForActiveConnections(t, hub, 0)
}

func TestHub_Close_ClosesPTYSession(t *testing.T) {
	fake := newFakePTYSession()
	hub := websocket.NewHubWithOptions(websocket.HubOptions{
		OpenPTY: func(ctx context.Context, target string, cols, rows int) (terminal.PTYSession, error) {
			return fake, nil
		},
	})
	go hub.Run()
	ws := dialTestHub(t, hub)
	sendTerminalInit(t, ws, "close-pty")
	waitForMetric(t, hub, "active_pty_sessions", 1)

	closeWithin(t, hub)

	if !fake.isClosed() {
		t.Fatal("Hub.Close did not close the PTY session")
	}
	if got := hub.GetMetrics()["active_pty_sessions"].(int64); got != 0 {
		t.Errorf("active_pty_sessions = %d, want 0 after Close", got)
	}
}

func TestHub_Close_CancelsBlockedPTYSpawn(t *testing.T) {
	started := make(chan struct{})
	returned := make(chan struct{})
	hub := websocket.NewHubWithOptions(websocket.HubOptions{
		OpenPTY: func(ctx context.Context, target string, cols, rows int) (terminal.PTYSession, error) {
			close(started)
			<-ctx.Done()
			close(returned)
			return nil, ctx.Err()
		},
	})
	go hub.Run()
	ws := dialTestHub(t, hub)
	sendTerminalInit(t, ws, "blocked-spawn")

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("PTY spawn was never invoked")
	}

	closeWithin(t, hub)

	select {
	case <-returned:
	case <-time.After(3 * time.Second):
		t.Fatal("blocked PTY spawn did not return after Hub.Close")
	}
}

func TestHub_Close_LateSpawnDoesNotLeakSession(t *testing.T) {
	late := newFakePTYSession()
	started := make(chan struct{})
	release := make(chan struct{})
	hub := websocket.NewHubWithOptions(websocket.HubOptions{
		OpenPTY: func(ctx context.Context, target string, cols, rows int) (terminal.PTYSession, error) {
			close(started)
			<-release // deliberately ignores ctx to simulate an uncancellable dial
			return late, nil
		},
	})
	go hub.Run()
	ws := dialTestHub(t, hub)
	sendTerminalInit(t, ws, "late-spawn")

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("PTY spawn was never invoked")
	}

	closeWithin(t, hub)
	close(release)

	deadline := time.Now().Add(3 * time.Second)
	for !late.isClosed() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !late.isClosed() {
		t.Fatal("session created after Hub.Close was not closed")
	}
	if got := hub.GetMetrics()["active_pty_sessions"].(int64); got != 0 {
		t.Errorf("active_pty_sessions = %d, want 0 (late session must not register)", got)
	}
}

func TestHub_FailedPTYSpawnReportsExit(t *testing.T) {
	hub := websocket.NewHubWithOptions(websocket.HubOptions{
		OpenPTY: func(ctx context.Context, target string, cols, rows int) (terminal.PTYSession, error) {
			return nil, errors.New("dial refused")
		},
	})
	go hub.Run()
	ws := dialTestHub(t, hub)
	sendTerminalInit(t, ws, "failed-spawn")

	_ = ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	gotExit := false
	for i := 0; i < 20 && !gotExit; i++ {
		_, raw, err := ws.ReadMessage()
		if err != nil {
			t.Fatalf("reading frames after failed spawn: %v", err)
		}
		var frame map[string]any
		if json.Unmarshal(raw, &frame) == nil && frame["type"] == "terminal_exit" {
			gotExit = true
		}
	}
	if !gotExit {
		t.Error("expected terminal_exit frame after failed PTY spawn")
	}
	if got := hub.GetMetrics()["active_pty_sessions"].(int64); got != 0 {
		t.Errorf("active_pty_sessions = %d, want 0 after failed spawn", got)
	}
	if got := hub.GetMetrics()["failed_pty_spawns"].(int64); got != 1 {
		t.Errorf("failed_pty_spawns = %d, want 1", got)
	}
}

func TestHub_ServeWSAfterCloseRejected(t *testing.T) {
	hub := websocket.NewHub()
	go hub.Run()
	closeWithin(t, hub)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.ServeWS(w, r)
	}))
	defer server.Close()

	resp, err := http.Get(server.URL)
	if err != nil {
		t.Fatalf("GET after Close: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("status after Close = %d, want %d", resp.StatusCode, http.StatusServiceUnavailable)
	}
	metrics := hub.GetMetrics()
	if got := metrics["active_connections"].(int64); got != 0 {
		t.Errorf("active_connections = %d, want 0", got)
	}
	if got := metrics["total_connections"].(int64); got != 0 {
		t.Errorf("total_connections = %d, want 0 (rejected before upgrade)", got)
	}
}

func TestHub_Close_Idempotent(t *testing.T) {
	hub := websocket.NewHub()
	go hub.Run()
	_ = dialTestHub(t, hub)
	waitForMetric(t, hub, "active_connections", 1)

	closeWithin(t, hub)
	closeWithin(t, hub)

	waitForActiveConnections(t, hub, 0)
}

// hijackWriter lets ServeWS upgrade over a net.Pipe, so the test controls the
// peer connection directly.
type hijackWriter struct {
	header http.Header
	conn   net.Conn
	rw     *bufio.ReadWriter
}

func (w *hijackWriter) Header() http.Header         { return w.header }
func (w *hijackWriter) Write(p []byte) (int, error) { return w.rw.Write(p) }
func (w *hijackWriter) WriteHeader(statusCode int)  {}
func (w *hijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.conn, w.rw, nil
}

func TestHub_BroadcastDropsSlowClient(t *testing.T) {
	hub := websocket.NewHub()
	go hub.Run()

	serverConn, clientConn := net.Pipe()
	defer clientConn.Close()

	// The gorilla client performs the handshake over the pipe and then stops
	// reading, which blocks the server writePump and fills the send queue.
	type clientResult struct {
		ws  *gorilla.Conn
		err error
	}
	clientCh := make(chan clientResult, 1)
	go func() {
		u, _ := url.Parse("ws://pipe.local/ws")
		ws, _, err := gorilla.NewClient(clientConn, u, nil, 0, 0)
		clientCh <- clientResult{ws: ws, err: err}
	}()

	br := bufio.NewReader(serverConn)
	req, err := http.ReadRequest(br)
	if err != nil {
		t.Fatalf("reading handshake request: %v", err)
	}
	rw := bufio.NewReadWriter(br, bufio.NewWriter(serverConn))
	go hub.ServeWS(&hijackWriter{header: http.Header{}, conn: serverConn, rw: rw}, req)

	var ws *gorilla.Conn
	select {
	case res := <-clientCh:
		if res.err != nil {
			t.Fatalf("websocket handshake failed: %v", res.err)
		}
		ws = res.ws
	case <-time.After(3 * time.Second):
		t.Fatal("timed out during websocket handshake")
	}
	defer ws.Close()

	waitForMetric(t, hub, "active_connections", 1)

	// Flood the hub: the client never reads, so writePump blocks and the
	// outbound queue overflows, making broadcast drop the client.
	for i := 0; i < 600; i++ {
		hub.BroadcastJSON(map[string]any{"type": "flood", "i": i})
	}
	// The drop closed the connection, so readPump unregisters next. The
	// guarded release must not decrement a second time (which would give -1).
	waitForActiveConnections(t, hub, 0)
}

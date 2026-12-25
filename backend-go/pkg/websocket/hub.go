package websocket

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"air-traffic-control/backend/pkg/ansqueue"
	"air-traffic-control/backend/pkg/clusterapi"
	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/nodeapi"
	"air-traffic-control/backend/pkg/plugin"
	sshclient "air-traffic-control/backend/pkg/ssh"
	"air-traffic-control/backend/pkg/terminal"
)

// isLocalNode checks if a node represents the local machine (localhost).
// Mirrors the logic in terminal.OpenSSHPTY for consistency.
func isLocalNode(node *nodeapi.Object) bool {
	if node == nil {
		return false
	}
	ip, _ := node.GetString("ip")
	shortName, _ := node.GetString("shortName")
	name, _ := node.GetString("name")
	return ip == "127.0.0.1" ||
		ip == "localhost" ||
		ip == "::1" ||
		shortName == "localhost" ||
		name == "localhost"
}

// isLocalQuery checks if a query string (host/nodeId) explicitly refers to localhost.
func isLocalQuery(query string) bool {
	return query == "localhost" || query == "127.0.0.1" || query == "::1"
}

// ConnectionMetrics holds connection statistics for monitoring
type ConnectionMetrics struct {
	TotalConnections   atomic.Int64
	ActiveConnections  atomic.Int64
	TotalPTYSessions   atomic.Int64
	ActivePTYSessions  atomic.Int64
	FailedUpgrades     atomic.Int64
	FailedPTYSpawns    atomic.Int64
	BytesReceived      atomic.Int64
	BytesSent          atomic.Int64
	ConnectionErrors   atomic.Int64
	LastConnectionTime atomic.Int64 // Unix timestamp
	LastDisconnectTime atomic.Int64 // Unix timestamp
}

// GetSnapshot returns a copy of current metrics
func (m *ConnectionMetrics) GetSnapshot() map[string]any {
	return map[string]any{
		"total_connections":   m.TotalConnections.Load(),
		"active_connections":  m.ActiveConnections.Load(),
		"total_pty_sessions":  m.TotalPTYSessions.Load(),
		"active_pty_sessions": m.ActivePTYSessions.Load(),
		"failed_upgrades":     m.FailedUpgrades.Load(),
		"failed_pty_spawns":   m.FailedPTYSpawns.Load(),
		"bytes_received":      m.BytesReceived.Load(),
		"bytes_sent":          m.BytesSent.Load(),
		"connection_errors":   m.ConnectionErrors.Load(),
		"last_connection":     m.LastConnectionTime.Load(),
		"last_disconnect":     m.LastDisconnectTime.Load(),
	}
}

// AllowedPort checks if a port is in the allowed dev ports list.
var allowedDevPorts = map[string]bool{
	"5173":  true,
	"3000":  true,
	"18090": true,
	"8080":  true,
}

// CheckOrigin validates WebSocket request origins according to security requirements:
// allows same-origin (r.Host), localhost / 127.0.0.1 / [::1] dev origins (:5173, :3000, :18090, :8080),
// .ts.net tailnet origins, or requests without an Origin header (CLI/testing).
func CheckOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true // CLI / non-browser testing
	}

	u, err := url.Parse(origin)
	if err != nil {
		return false
	}

	hostName := u.Hostname()
	port := u.Port()

	// Same-origin check
	reqHost := r.Host
	if rHost, _, err := net.SplitHostPort(r.Host); err == nil {
		reqHost = rHost
	}
	if strings.EqualFold(hostName, reqHost) {
		return true
	}

	// Tailscale mesh check (.ts.net)
	if strings.HasSuffix(strings.ToLower(hostName), ".ts.net") {
		return true
	}

	// Dev host check (localhost / 127.0.0.1 / ::1)
	if hostName == "localhost" || hostName == "127.0.0.1" || hostName == "::1" {
		if port == "" || allowedDevPorts[port] {
			return true
		}
		// Also allow if port matches request host port
		if _, rPort, err := net.SplitHostPort(r.Host); err == nil && rPort == port {
			return true
		}
	}

	return false
}

var upgrader = websocket.Upgrader{
	CheckOrigin: CheckOrigin,
}

const (
	// wsMaxMessageBytes bounds inbound frames so a client cannot force
	// unbounded allocation by sending an arbitrarily large message.
	wsMaxMessageBytes = 1 << 20 // 1 MiB
	// wsWriteWait bounds a single message write so a stalled peer cannot
	// block writePump indefinitely.
	wsWriteWait = 10 * time.Second
)

type Client struct {
	hub         *Hub
	conn        *websocket.Conn
	send        chan []byte
	ptySessions map[string]terminal.PTYSession
	access      AccessControl
	closed      bool
	released    bool
	ctx         context.Context
	cancel      context.CancelFunc
	mu          sync.Mutex
}

// HubOptions configures data dependencies for initial state & streaming.
type HubOptions struct {
	Store      *hostcache.Store
	QueueStore *ansqueue.Store
	ConnReg    *clusterapi.ConnectionRegistry
	LogStore   *clusterapi.LogStore
	SSHManager *sshclient.ClientManager
	Resolver   terminal.NodeResolver
	// FactsResolver resolves inventory nodes to plugin HostFacts so interactive
	// PTY sessions can dial through the same connection-plugin transport
	// (tsnet mesh) as command runners instead of bare TCP.
	FactsResolver plugin.NodeResolver
	// OpenPTY, when non-nil, replaces interactive PTY creation. It receives the
	// client lifecycle context, which is cancelled when the client or hub shuts
	// down, and must return once ctx is done. Tests use it to simulate dials.
	OpenPTY func(ctx context.Context, target string, cols, rows int) (terminal.PTYSession, error)
	// WindowsShell, when non-nil, opens an interactive PowerShell session for a
	// Windows node reached over WinRM, given the node's plugin HostFacts. A
	// Windows terminal request without it fails loudly: the hub never
	// substitutes a local shell for a Windows host.
	WindowsShell func(ctx context.Context, facts plugin.HostFacts) (terminal.PTYSession, error)
}

type Hub struct {
	clients    map[*Client]bool
	broadcast  chan []byte
	register   chan *Client
	unregister chan *Client
	mu         sync.Mutex

	// Lifecycle: done is closed by Close, runDone by Run on exit. ctx is
	// cancelled by Close so in-flight PTY dials stop.
	done        chan struct{}
	runDone     chan struct{}
	closeOnce   sync.Once
	runDoneOnce sync.Once
	runStarted  atomic.Bool
	ctx         context.Context
	cancel      context.CancelFunc

	store         *hostcache.Store
	queueStore    *ansqueue.Store
	connReg       *clusterapi.ConnectionRegistry
	logStore      *clusterapi.LogStore
	sshManager    *sshclient.ClientManager
	resolver      terminal.NodeResolver
	factsResolver plugin.NodeResolver
	openPTY       func(ctx context.Context, target string, cols, rows int) (terminal.PTYSession, error)
	windowsShell  func(ctx context.Context, facts plugin.HostFacts) (terminal.PTYSession, error)

	connBroadcastTimer *time.Timer
	connTimerMu        sync.Mutex

	metrics ConnectionMetrics
}

func NewHub() *Hub {
	return NewHubWithOptions(HubOptions{})
}

func NewHubWithOptions(opts HubOptions) *Hub {
	ctx, cancel := context.WithCancel(context.Background())
	return &Hub{
		broadcast:     make(chan []byte, 1024),
		register:      make(chan *Client),
		unregister:    make(chan *Client),
		clients:       make(map[*Client]bool),
		done:          make(chan struct{}),
		runDone:       make(chan struct{}),
		ctx:           ctx,
		cancel:        cancel,
		store:         opts.Store,
		queueStore:    opts.QueueStore,
		connReg:       opts.ConnReg,
		logStore:      opts.LogStore,
		sshManager:    opts.SSHManager,
		resolver:      opts.Resolver,
		factsResolver: opts.FactsResolver,
		openPTY:       opts.OpenPTY,
		windowsShell:  opts.WindowsShell,
	}
}

func (h *Hub) SetOptions(opts HubOptions) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if opts.Store != nil {
		h.store = opts.Store
	}
	if opts.QueueStore != nil {
		h.queueStore = opts.QueueStore
	}
	if opts.ConnReg != nil {
		h.connReg = opts.ConnReg
	}
	if opts.LogStore != nil {
		h.logStore = opts.LogStore
	}
	if opts.SSHManager != nil {
		h.sshManager = opts.SSHManager
	}
	if opts.Resolver != nil {
		h.resolver = opts.Resolver
	}
	if opts.FactsResolver != nil {
		h.factsResolver = opts.FactsResolver
	}
	if opts.OpenPTY != nil {
		h.openPTY = opts.OpenPTY
	}
	if opts.WindowsShell != nil {
		h.windowsShell = opts.WindowsShell
	}
}

// GetMetrics returns a snapshot of current connection metrics
func (h *Hub) GetMetrics() map[string]any {
	return h.metrics.GetSnapshot()
}

// isClosed reports whether Close has been called.
func (h *Hub) isClosed() bool {
	select {
	case <-h.done:
		return true
	default:
		return false
	}
}

// Close stops the hub: it cancels in-flight PTY dials, makes Run return, and
// tears down every registered client (connection, send channel, PTY sessions).
// It is idempotent and waits for Run to exit, but never for the per-client
// read/write goroutines, which are expected to unwind on their own once their
// connection and PTY sessions are closed.
func (h *Hub) Close() {
	h.closeOnce.Do(func() {
		h.cancel()
		close(h.done)
	})
	if h.runStarted.Load() {
		<-h.runDone
	}
}

func (h *Hub) Run() {
	h.runStarted.Store(true)
	defer h.runDoneOnce.Do(func() { close(h.runDone) })

	for {
		if h.isClosed() {
			h.shutdownClients()
			return
		}
		select {
		case <-h.done:
			h.shutdownClients()
			return

		case client := <-h.register:
			if h.isClosed() {
				// Accepted by ServeWS but the hub closed before registration:
				// undo the accept without touching the clients map.
				client.shutdown()
				continue
			}
			h.registerClient(client)

		case client := <-h.unregister:
			h.unregisterClient(client)
			if h.isClosed() {
				h.shutdownClients()
				return
			}

		case message := <-h.broadcast:
			if h.isClosed() {
				h.shutdownClients()
				return
			}
			h.broadcastMessage(message)
		}
	}
}

func (h *Hub) registerClient(client *Client) {
	h.mu.Lock()
	h.clients[client] = true
	h.mu.Unlock()
	h.RecordClusterLog(clusterapi.LogEntry{
		Kind:    clusterapi.KindApp,
		Level:   "info",
		Source:  "atc/coordinator",
		Message: fmt.Sprintf("websocket client connected (%s)", client.conn.RemoteAddr().String()),
	})
	h.sendInitialState(client)
}

func (h *Hub) unregisterClient(client *Client) {
	h.mu.Lock()
	delete(h.clients, client)
	h.mu.Unlock()
	client.shutdown()
}

func (h *Hub) broadcastMessage(message []byte) {
	var dropped []*Client
	h.mu.Lock()
	for client := range h.clients {
		client.mu.Lock()
		if !client.closed {
			select {
			case client.send <- message:
			default:
				client.closed = true
				close(client.send)
				delete(h.clients, client)
				dropped = append(dropped, client)
			}
		}
		client.mu.Unlock()
	}
	h.mu.Unlock()
	for _, client := range dropped {
		// Slow client: stop its pumps and release its slot exactly once. The
		// later unregister is a no-op thanks to Client.shutdown's guards.
		client.shutdown()
	}
}

// shutdownClients closes every client still registered with the hub.
func (h *Hub) shutdownClients() {
	h.mu.Lock()
	clients := make([]*Client, 0, len(h.clients))
	for client := range h.clients {
		delete(h.clients, client)
		clients = append(clients, client)
	}
	h.mu.Unlock()
	for _, client := range clients {
		client.shutdown()
	}
}

func (h *Hub) BroadcastJSON(v interface{}) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	select {
	case <-h.done:
		return
	default:
	}
	select {
	case h.broadcast <- data:
	default:
		log.Println("websocket hub broadcast channel full, dropping message")
	}
}

// boolPtr returns a pointer to b, for LogEntry.OK fields.
func boolPtr(b bool) *bool { return &b }

// RecordClusterLog persists an entry to the cluster log store and broadcasts it
// to connected clients so the Cluster Syslog tab stays live.
func (h *Hub) RecordClusterLog(entry clusterapi.LogEntry) {
	if h.logStore == nil {
		return
	}
	e := h.logStore.Record(entry)
	h.BroadcastJSON(map[string]any{
		"type":    "cluster_log_batch",
		"entries": []clusterapi.LogEntry{e},
	})
}

// BroadcastConnectionUpdate debounces and broadcasts connection snapshot.
func (h *Hub) BroadcastConnectionUpdate() {
	h.connTimerMu.Lock()
	defer h.connTimerMu.Unlock()

	if h.connReg == nil {
		return
	}

	if h.connBroadcastTimer != nil {
		return
	}

	h.connBroadcastTimer = time.AfterFunc(250*time.Millisecond, func() {
		h.connTimerMu.Lock()
		h.connBroadcastTimer = nil
		h.connTimerMu.Unlock()

		snap := h.connReg.Snapshot()
		h.BroadcastJSON(map[string]any{
			"type":        "connections_updated",
			"connections": snap,
		})
	})
}

func (h *Hub) sendInitialState(c *Client) {
	// 1. Initial State (tasks, connections) + full init payload matching server.ts lines 2613-2615
	var tasks []hostcache.Task
	if h.store != nil {
		if t, err := h.store.GetAllTasks(100); err == nil {
			tasks = t
		}
	}

	var queue any
	if h.queueStore != nil {
		queue = h.queueStore.Snapshot()
	}

	var nodes any = nodeapi.BaselineNodeObjects()
	if h.store != nil {
		if hosts, err := h.store.GetAllHosts(); err == nil && len(hosts) > 0 {
			var parsedNodes []any
			for _, host := range hosts {
				var obj map[string]any
				if err := json.Unmarshal(host.NodeJSON, &obj); err == nil {
					parsedNodes = append(parsedNodes, obj)
				}
			}
			if len(parsedNodes) > 0 {
				nodes = parsedNodes
			}
		}
	}

	var connSnap any
	if h.connReg != nil {
		connSnap = h.connReg.Snapshot()
	}

	initPayload := map[string]any{
		"type":        "init",
		"tasks":       tasks,
		"nodes":       nodes,
		"queue":       queue,
		"connections": connSnap,
	}
	data, err := json.Marshal(initPayload)
	if err == nil {
		c.trySend(data)
	}

	// 2. Also send "initial_state" for requirements compatibility
	initialStatePayload := map[string]any{
		"type":        "initial_state",
		"tasks":       tasks,
		"connections": connSnap,
	}
	if b, err := json.Marshal(initialStatePayload); err == nil {
		c.trySend(b)
	}

	// 3. Cluster logs batch
	if h.logStore != nil {
		entries := h.logStore.List(200, "", "", 0)
		logBatch := map[string]any{
			"type":    "cluster_log_batch",
			"entries": entries,
		}
		if b, err := json.Marshal(logBatch); err == nil {
			c.trySend(b)
		}
	}

	// 4. Connections updated
	if connSnap != nil {
		connsPayload := map[string]any{
			"type":        "connections_updated",
			"connections": connSnap,
		}
		if b, err := json.Marshal(connsPayload); err == nil {
			c.trySend(b)
		}
	}
}

func (h *Hub) ServeWS(w http.ResponseWriter, r *http.Request) {
	h.ServeWSWithAccess(w, r, AccessControlFrom(r.Context()))
}

// ServeWSWithAccess upgrades the connection like ServeWS and gates privileged
// frames (terminal PTYs) through ac. A nil ac allows every action.
func (h *Hub) ServeWSWithAccess(w http.ResponseWriter, r *http.Request, ac AccessControl) {
	if h.isClosed() {
		http.Error(w, "websocket hub is shutting down", http.StatusServiceUnavailable)
		return
	}

	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		h.metrics.FailedUpgrades.Add(1)
		h.metrics.ConnectionErrors.Add(1)
		log.Printf("websocket upgrade error: %v (remote=%s, origin=%s)", err, r.RemoteAddr, r.Header.Get("Origin"))
		return
	}

	h.metrics.TotalConnections.Add(1)
	h.metrics.ActiveConnections.Add(1)
	h.metrics.LastConnectionTime.Store(time.Now().Unix())
	log.Printf("websocket connected: remote=%s origin=%s active=%d", r.RemoteAddr, r.Header.Get("Origin"), h.metrics.ActiveConnections.Load())

	var releaseConn func()
	if h.connReg != nil {
		releaseConn = h.connReg.Begin("websocket", "ws /ws")
		h.BroadcastConnectionUpdate()
	}

	ctx, cancel := context.WithCancel(h.ctx)
	client := &Client{
		hub:         h,
		conn:        conn,
		send:        make(chan []byte, 256),
		ptySessions: make(map[string]terminal.PTYSession),
		access:      ac,
		ctx:         ctx,
		cancel:      cancel,
	}

	select {
	case h.register <- client:
	case <-h.done:
		// Hub closed between the upgrade and registration: reject without
		// starting any pump goroutines.
		client.shutdown()
		if releaseConn != nil {
			releaseConn()
		}
		return
	}

	go func() {
		defer func() {
			if releaseConn != nil {
				releaseConn()
				h.BroadcastConnectionUpdate()
			}
		}()
		client.writePump()
	}()

	go client.readPump()
}

// ClientWSMessage unmarshals incoming JSON frames from WebSocket clients.
type ClientWSMessage struct {
	Type      string `json:"type"`
	SessionID string `json:"sessionId"`
	NodeID    string `json:"nodeId"`
	Host      string `json:"host"`
	Cols      int    `json:"cols"`
	Rows      int    `json:"rows"`
	Data      string `json:"data"`
	Command   string `json:"command"`
}

func (c *Client) readPump() {
	defer func() {
		select {
		case c.hub.unregister <- c:
		case <-c.hub.done:
			c.shutdown()
		}
		c.conn.Close()
	}()

	c.conn.SetReadLimit(wsMaxMessageBytes)

	for {
		_, message, err := c.conn.ReadMessage()
		if err != nil {
			if err != io.EOF && !websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway, websocket.CloseAbnormalClosure) {
				c.hub.metrics.ConnectionErrors.Add(1)
				log.Printf("websocket read error: %v", err)
			}
			break
		}
		c.hub.metrics.BytesReceived.Add(int64(len(message)))
		c.handleMessage(message)
	}
}

func (c *Client) handleMessage(data []byte) {
	var msg ClientWSMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		return
	}

	if isTerminalAction(msg.Type) && c.access != nil && !c.access.Can(ActionTerminal) {
		c.denyTerminal(msg)
		return
	}

	switch msg.Type {
	case "terminal_start", "terminal_init":
		c.handleTerminalStart(msg)

	case "terminal_data":
		c.handleTerminalData(msg)

	case "terminal_input":
		c.handleTerminalInput(msg)

	case "terminal_resize":
		c.handleTerminalResize(msg)

	case "terminal_close":
		c.handleTerminalClose(msg)
	}
}

// isTerminalAction reports whether a frame drives a PTY.
func isTerminalAction(msgType string) bool {
	switch msgType {
	case "terminal_start", "terminal_init", "terminal_data", "terminal_input",
		"terminal_resize", "terminal_close":
		return true
	}
	return false
}

// denyTerminal tells the client its action was refused, in the same frame
// shape a PTY error uses so the terminal UI renders it.
func (c *Client) denyTerminal(msg ClientWSMessage) {
	log.Printf("websocket action denied: session=%s type=%s", msg.SessionID, msg.Type)
	c.sendJSON(map[string]any{
		"type":      "terminal_data",
		"sessionId": msg.SessionID,
		"data":      "\r\n[permission denied: terminal access requires the operator role]\r\n",
	})
	c.sendJSON(map[string]any{
		"type":      "terminal_exit",
		"sessionId": msg.SessionID,
		"code":      1,
	})
}

// ptySpawnResult is the outcome of resolving a terminal target and opening a
// PTY for it.
type ptySpawnResult struct {
	session    terminal.PTYSession
	targetNode *nodeapi.Object
	targetName string
	isLocal    bool
	err        error
}

// awaitSpawn runs spawn in its own goroutine and waits for it only until ctx is
// done. Calls that take no context (node resolution, SSH client resolution) can
// therefore never pin the read loop: on shutdown readPump resumes, and a
// session produced after the fact is closed instead of leaking.
func awaitSpawn(ctx context.Context, spawn func() ptySpawnResult) (ptySpawnResult, error) {
	ch := make(chan ptySpawnResult)
	go func() {
		res := spawn()
		select {
		case ch <- res:
		case <-ctx.Done():
			if res.session != nil {
				_ = res.session.Close()
			}
		}
	}()
	select {
	case res := <-ch:
		return res, res.err
	case <-ctx.Done():
		return ptySpawnResult{}, ctx.Err()
	}
}

func (c *Client) handleTerminalStart(msg ClientWSMessage) {
	sessionID := msg.SessionID
	if sessionID == "" {
		sessionID = fmt.Sprintf("pty-%d", time.Now().UnixMilli())
	}

	targetQuery := msg.Host
	if targetQuery == "" {
		targetQuery = msg.NodeID
	}

	cols := msg.Cols
	if cols <= 0 {
		cols = 80
	}
	rows := msg.Rows
	if rows <= 0 {
		rows = 24
	}

	log.Printf("pty spawn requested: session=%s target=%s cols=%d rows=%d", sessionID, targetQuery, cols, rows)

	ctx := c.ctx
	if ctx == nil {
		ctx = context.Background()
	}

	res, err := awaitSpawn(ctx, func() ptySpawnResult {
		return c.openPTY(ctx, sessionID, targetQuery, cols, rows)
	})
	if err != nil {
		if ctx.Err() != nil {
			// Client or hub is shutting down. A session created late was
			// already closed by awaitSpawn, and the connection is closing.
			return
		}
		c.reportPTYError(sessionID, targetQuery, res.isLocal, err, msg.NodeID)
		return
	}
	if res.session == nil {
		if ctx.Err() == nil {
			c.reportPTYError(sessionID, targetQuery, res.isLocal, fmt.Errorf("pty: spawn returned no session"), msg.NodeID)
		}
		return
	}

	// Register the session under the client lock so a concurrent shutdown
	// either sees it (and closes it) or marks the client closed first.
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		_ = res.session.Close()
		return
	}
	prev := c.ptySessions[sessionID]
	c.ptySessions[sessionID] = res.session
	c.hub.metrics.TotalPTYSessions.Add(1)
	c.hub.metrics.ActivePTYSessions.Add(1)
	if prev != nil {
		c.hub.metrics.ActivePTYSessions.Add(-1)
	}
	c.mu.Unlock()
	if prev != nil {
		_ = prev.Close()
	}

	log.Printf("pty session started: session=%s target=%s local=%v active_pty=%d", sessionID, targetQuery, res.isLocal, c.hub.metrics.ActivePTYSessions.Load())
	c.hub.RecordClusterLog(clusterapi.LogEntry{
		Kind:    clusterapi.KindApp,
		Level:   "info",
		Source:  "atc/coordinator",
		Host:    targetQuery,
		Message: fmt.Sprintf("PTY session started for %s", targetQuery),
		OK:      boolPtr(true),
	})

	var releaseSSHConn func()
	if c.hub.connReg != nil {
		releaseSSHConn = c.hub.connReg.Begin("ssh", fmt.Sprintf("pty %s", res.targetName))
		c.hub.BroadcastConnectionUpdate()
	}

	go c.streamPTY(sessionID, res.session, releaseSSHConn)
}

// openPTY resolves the terminal target and opens a session on the matching
// transport. It may block in calls that take no context, so callers run it
// through awaitSpawn.
func (c *Client) openPTY(ctx context.Context, sessionID, targetQuery string, cols, rows int) ptySpawnResult {
	res := ptySpawnResult{targetName: targetQuery}
	if c.hub.openPTY != nil {
		res.session, res.err = c.hub.openPTY(ctx, targetQuery, cols, rows)
		return res
	}

	isLocalHost := isLocalQuery(targetQuery)
	res.isLocal = isLocalHost

	var targetNode *nodeapi.Object
	if c.hub.resolver != nil && !isLocalHost {
		targetNode, _ = c.hub.resolver.FindNode(targetQuery)
		// If resolved node represents localhost (by IP, shortName, or tailscaleHost), treat as local
		if targetNode != nil && isLocalNode(targetNode) {
			isLocalHost = true
			res.isLocal = true
			shortName, _ := targetNode.GetString("shortName")
			ip, _ := targetNode.GetString("ip")
			log.Printf("pty target resolved to local node: session=%s target=%s shortName=%s ip=%s", sessionID, targetQuery, shortName, ip)
		}
	} else if c.hub.resolver != nil && isLocalHost {
		// Still try to resolve for metadata even if query is explicitly local
		targetNode, _ = c.hub.resolver.FindNode(targetQuery)
	}
	res.targetNode = targetNode
	if targetNode != nil {
		if name, ok := targetNode.GetString("shortName"); ok && name != "" {
			res.targetName = name
		}
	}

	if ctx.Err() != nil {
		res.err = ctx.Err()
		return res
	}

	// Windows hosts have no SSH PTY here: they get a PowerShell session over
	// WinRM. This check runs before the local/SSH branches so a Windows node is
	// never handed a local shell, even when its address is loopback.
	if targetNode != nil && isWindowsNode(targetNode) {
		c.openWindowsPTY(ctx, sessionID, targetQuery, &res)
		return res
	}

	var pool *sshclient.ClientPool
	if c.hub.sshManager != nil {
		pool = c.hub.sshManager.Pool()
	}

	if isLocalHost {
		log.Printf("pty opening local session: session=%s cols=%d rows=%d", sessionID, cols, rows)
		res.session, res.err = terminal.OpenLocalPTY(cols, rows)
	} else if targetNode != nil && c.hub.factsResolver != nil {
		// Interactive PTYs must ride the same transport as command runners:
		// tailnet nodes go over ATC's own tsnet node via the connection plugin.
		// The legacy ssh pool dials bare TCP, which cannot reach tailnet-only
		// addresses (100.x) and produced the "dial tcp 100.x: i/o timeout"
		// terminal failures.
		nodeID, _ := targetNode.GetString("id")
		log.Printf("pty opening SSH session via connection plugin: session=%s target=%s node=%s", sessionID, targetQuery, nodeID)
		facts, found, factsErr := c.hub.factsResolver.ResolveNode(nodeID)
		switch {
		case factsErr != nil:
			res.err = fmt.Errorf("pty: failed to resolve facts for node %s: %w", nodeID, factsErr)
		case !found:
			res.err = fmt.Errorf("pty: node %s not found in inventory", nodeID)
		case ctx.Err() != nil:
			res.err = ctx.Err()
		default:
			client, clientErr := plugin.ResolveSSHClient(facts)
			if clientErr != nil {
				res.err = fmt.Errorf("pty: %w", clientErr)
			} else {
				// The client is pooled by the connection plugin: only the
				// session is ours to close, never the client.
				res.session, res.err = terminal.OpenSSHPTYWithClient(client, cols, rows)
				if res.err != nil {
					// The pooled client may be stale (e.g. after a tsnet
					// re-registration): evict and retry once with a fresh dial.
					plugin.EvictSSHClient(facts)
					if c2, e2 := plugin.ResolveSSHClient(facts); e2 == nil {
						res.session, res.err = terminal.OpenSSHPTYWithClient(c2, cols, rows)
					} else {
						res.err = fmt.Errorf("pty: %w", e2)
					}
				}
			}
		}
	} else if pool != nil && targetNode != nil {
		log.Printf("pty opening SSH session: session=%s target=%s", sessionID, targetQuery)
		res.session, res.err = terminal.OpenSSHPTY(ctx, pool, targetNode, cols, rows)
	} else {
		// Zero-mock invariant: never substitute a local shell for a remote
		// target that failed to resolve — that would silently show the
		// operator a shell on the wrong machine.
		res.err = fmt.Errorf("pty: target %q did not resolve to an inventory node; refusing to substitute a local shell", targetQuery)
	}

	if res.err != nil && res.session != nil {
		_ = res.session.Close()
		res.session = nil
	}
	return res
}

// openWindowsPTY starts a PowerShell-over-WinRM terminal for a Windows node.
// It never substitutes a local shell: a missing factory, facts resolver or
// transport is an error the operator sees in the terminal.
func (c *Client) openWindowsPTY(ctx context.Context, sessionID, targetQuery string, res *ptySpawnResult) {
	nodeID, _ := res.targetNode.GetString("id")
	if c.hub.windowsShell == nil {
		res.err = fmt.Errorf("pty: Windows node %q has no interactive WinRM shell configured", targetQuery)
		return
	}
	if c.hub.factsResolver == nil {
		res.err = fmt.Errorf("pty: no facts resolver for Windows node %s", nodeID)
		return
	}

	log.Printf("pty opening WinRM PowerShell session: session=%s target=%s node=%s", sessionID, targetQuery, nodeID)
	facts, found, factsErr := c.hub.factsResolver.ResolveNode(nodeID)
	switch {
	case factsErr != nil:
		res.err = fmt.Errorf("pty: failed to resolve facts for node %s: %w", nodeID, factsErr)
	case !found:
		res.err = fmt.Errorf("pty: node %s not found in inventory", nodeID)
	case ctx.Err() != nil:
		res.err = ctx.Err()
	default:
		res.session, res.err = c.hub.windowsShell(ctx, facts)
	}
	if res.err != nil && res.session != nil {
		_ = res.session.Close()
		res.session = nil
	}
}

// isWindowsNode reports whether a node is reached over WinRM, mirroring the
// shape of nodeapi's probe helper: a connection override or active connection
// selects WinRM, or the node type names Windows.
//
// An explicit SSH selection always wins: OpenSSH on Windows is supported, and
// a node the operator pointed at SSH must keep its real SSH PTY instead of
// being switched to a WinRM shell that may have no listener or credentials.
func isWindowsNode(node *nodeapi.Object) bool {
	if node == nil {
		return false
	}
	if selectsSSHConnection(node) {
		return false
	}
	for _, field := range []string{"pluginOverrides", "overrides"} {
		if raw, ok := node.Get(field); ok && len(raw) > 0 && string(raw) != "null" {
			var m map[string]string
			if err := json.Unmarshal(raw, &m); err == nil {
				switch strings.ToLower(strings.TrimSpace(m["connection"])) {
				case "connection/winrm", "winrm":
					return true
				}
			}
		}
	}
	if active, _ := node.GetString("activeConnection"); strings.TrimSpace(active) != "" {
		switch strings.ToLower(strings.TrimSpace(active)) {
		case "connection/winrm", "winrm":
			return true
		}
	}
	if proto, _ := node.GetString("connectionProtocol"); strings.TrimSpace(proto) != "" {
		switch strings.ToLower(strings.TrimSpace(proto)) {
		case "connection/winrm", "winrm":
			return true
		}
	}
	nodeType, _ := node.GetString("nodeType")
	return strings.Contains(strings.ToLower(nodeType), "win")
}

// selectsSSHConnection reports whether node explicitly selects the SSH
// connection plugin through a plugin override, the active connection or the
// connection protocol.
func selectsSSHConnection(node *nodeapi.Object) bool {
	for _, field := range []string{"pluginOverrides", "overrides"} {
		if raw, ok := node.Get(field); ok && len(raw) > 0 && string(raw) != "null" {
			var m map[string]string
			if err := json.Unmarshal(raw, &m); err == nil && isSSHConnectionName(m["connection"]) {
				return true
			}
		}
	}
	if active, _ := node.GetString("activeConnection"); isSSHConnectionName(active) {
		return true
	}
	if proto, _ := node.GetString("connectionProtocol"); isSSHConnectionName(proto) {
		return true
	}
	return false
}

// isSSHConnectionName reports whether a connection selection names SSH.
func isSSHConnectionName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "connection/ssh", "ssh":
		return true
	}
	return false
}

func (c *Client) reportPTYError(sessionID, targetQuery string, isLocal bool, err error, nodeID string) {
	c.hub.metrics.FailedPTYSpawns.Add(1)
	c.hub.metrics.ConnectionErrors.Add(1)
	log.Printf("pty spawn error: session=%s target=%s local=%v err=%v", sessionID, targetQuery, isLocal, err)
	c.hub.RecordClusterLog(clusterapi.LogEntry{
		Kind:    clusterapi.KindApp,
		Level:   "error",
		Source:  "atc/coordinator",
		Host:    targetQuery,
		Message: fmt.Sprintf("PTY spawn failed for %s: %v", targetQuery, err),
		OK:      boolPtr(false),
	})
	c.sendJSON(map[string]any{
		"type":      "terminal_data",
		"sessionId": sessionID,
		"data":      fmt.Sprintf("\r\n[pty spawn error: %v]\r\n", err),
	})
	c.sendJSON(map[string]any{
		"type":      "terminal_output",
		"nodeId":    nodeID,
		"sessionId": sessionID,
		"data":      fmt.Sprintf("\r\n[pty spawn error: %v]\r\n", err),
	})
	c.sendJSON(map[string]any{
		"type":      "terminal_exit",
		"sessionId": sessionID,
		"code":      1,
	})
}

// streamPTY pumps session output to the websocket until the session ends.
func (c *Client) streamPTY(sessionID string, ptySession terminal.PTYSession, releaseSSHConn func()) {
	defer func() {
		if c.releasePTY(sessionID, ptySession) {
			_ = ptySession.Close()
		}
		log.Printf("pty session closed: session=%s active_pty=%d", sessionID, c.hub.metrics.ActivePTYSessions.Load())

		if releaseSSHConn != nil {
			releaseSSHConn()
			c.hub.BroadcastConnectionUpdate()
		}

		c.sendJSON(map[string]any{
			"type":      "terminal_exit",
			"sessionId": sessionID,
			"code":      0,
		})
	}()

	buf := make([]byte, 4096)
	for {
		n, rErr := ptySession.Read(buf)
		if n > 0 {
			chunk := string(buf[:n])
			// Send terminal_data (matching ghostty-web TerminalWindow.tsx)
			c.sendJSON(map[string]any{
				"type":      "terminal_data",
				"sessionId": sessionID,
				"data":      chunk,
			})
		}
		if rErr != nil {
			if rErr != io.EOF {
				log.Printf("pty read error: session=%s err=%v", sessionID, rErr)
			}
			return
		}
	}
}

func (c *Client) handleTerminalData(msg ClientWSMessage) {
	c.mu.Lock()
	session := c.ptySessions[msg.SessionID]
	c.mu.Unlock()

	if session != nil {
		_, _ = session.Write([]byte(msg.Data))
	}
}

func (c *Client) handleTerminalInput(msg ClientWSMessage) {
	// If message targets an active PTY session, write bytes to stdin
	c.mu.Lock()
	session := c.ptySessions[msg.SessionID]
	if session == nil && len(c.ptySessions) == 1 {
		// Single active session fallback
		for _, s := range c.ptySessions {
			session = s
			break
		}
	}
	c.mu.Unlock()

	if session != nil && msg.Data != "" {
		_, _ = session.Write([]byte(msg.Data))
		return
	}

	// Otherwise, handle legacy non-interactive command execution matching server.ts lines 2706-2714
	if msg.Command != "" {
		targetQuery := msg.Host
		if targetQuery == "" {
			targetQuery = msg.NodeID
		}
		isLocalHost := isLocalQuery(targetQuery)

		var targetNode *nodeapi.Object
		if c.hub.resolver != nil && !isLocalHost {
			targetNode, _ = c.hub.resolver.FindNode(targetQuery)
			// If resolved node represents localhost (by IP, shortName, or tailscaleHost), treat as local
			if targetNode != nil {
				if isLocalNode(targetNode) {
					isLocalHost = true
				}
			}
		}
		out, exitCode := terminal.ParseTerminalCommand(msg.Command, targetNode)
		_ = exitCode
		c.sendJSON(map[string]any{
			"type": "terminal_output",
			"data": out,
		})
	}
}

func (c *Client) handleTerminalResize(msg ClientWSMessage) {
	c.mu.Lock()
	session := c.ptySessions[msg.SessionID]
	if session == nil && len(c.ptySessions) == 1 {
		for _, s := range c.ptySessions {
			session = s
			break
		}
	}
	c.mu.Unlock()

	if session != nil && msg.Cols > 0 && msg.Rows > 0 {
		_ = session.Resize(msg.Cols, msg.Rows)
	}
}

func (c *Client) handleTerminalClose(msg ClientWSMessage) {
	c.mu.Lock()
	session, ok := c.ptySessions[msg.SessionID]
	if ok {
		delete(c.ptySessions, msg.SessionID)
		c.hub.metrics.ActivePTYSessions.Add(-1)
	}
	c.mu.Unlock()

	if ok {
		_ = session.Close()
	}
}

// releasePTY removes s from the session map if it is still the registered
// session for id, accounting for the active gauge exactly once. It reports
// whether the caller still owns closing s.
func (c *Client) releasePTY(id string, s terminal.PTYSession) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	cur, ok := c.ptySessions[id]
	if !ok || cur != s {
		return false
	}
	delete(c.ptySessions, id)
	c.hub.metrics.ActivePTYSessions.Add(-1)
	return true
}

func (c *Client) closeAllPTYSessions() {
	c.mu.Lock()
	sessions := make([]terminal.PTYSession, 0, len(c.ptySessions))
	for id, s := range c.ptySessions {
		delete(c.ptySessions, id)
		sessions = append(sessions, s)
		c.hub.metrics.ActivePTYSessions.Add(-1)
	}
	c.mu.Unlock()
	for _, s := range sessions {
		_ = s.Close()
	}
}

// shutdown tears the client down exactly once: it cancels the client lifecycle
// context, closes the websocket connection, the send channel and every PTY
// session, and releases the connection gauge. It never waits for the client's
// pumps, which unwind once their I/O is closed.
func (c *Client) shutdown() {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		close(c.send)
	}
	alreadyReleased := c.released
	c.released = true
	c.mu.Unlock()

	if c.cancel != nil {
		c.cancel()
	}
	if c.conn != nil {
		_ = c.conn.Close()
	}
	c.closeAllPTYSessions()

	if !alreadyReleased {
		c.hub.metrics.ActiveConnections.Add(-1)
		c.hub.metrics.LastDisconnectTime.Store(time.Now().Unix())
		log.Printf("websocket disconnected: active=%d", c.hub.metrics.ActiveConnections.Load())
		c.hub.RecordClusterLog(clusterapi.LogEntry{
			Kind:    clusterapi.KindApp,
			Level:   "info",
			Source:  "atc/coordinator",
			Message: "websocket client disconnected",
		})
	}
}

func (c *Client) sendJSON(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	c.trySend(data)
}

// trySend queues data without blocking, and without ever sending on a closed
// channel: shutdown closes send under the same lock.
func (c *Client) trySend(data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	select {
	case c.send <- data:
	default:
	}
}

func (c *Client) writePump() {
	defer func() {
		c.conn.Close()
	}()

	for message := range c.send {
		if err := c.conn.SetWriteDeadline(time.Now().Add(wsWriteWait)); err != nil {
			c.hub.metrics.ConnectionErrors.Add(1)
			log.Printf("websocket write deadline error: %v", err)
			return
		}
		w, err := c.conn.NextWriter(websocket.TextMessage)
		if err != nil {
			c.hub.metrics.ConnectionErrors.Add(1)
			log.Printf("websocket write error (next writer): %v", err)
			return
		}
		n, err := w.Write(message)
		if err != nil {
			c.hub.metrics.ConnectionErrors.Add(1)
			log.Printf("websocket write error: %v", err)
			return
		}
		c.hub.metrics.BytesSent.Add(int64(n))
		if err := w.Close(); err != nil {
			c.hub.metrics.ConnectionErrors.Add(1)
			log.Printf("websocket write close error: %v", err)
			return
		}
	}
}

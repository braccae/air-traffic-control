package agent

import (
	"context"
	"fmt"
	"log"
	"os"
	"sync"
	"time"

	agentv1 "air-traffic-control/backend/pkg/agent/proto/agentv1"
)

// Session is ATC's handle to one connected agent. Requests are multiplexed
// over the single Connect stream and correlated by request ID.
type Session struct {
	id     string
	hostID string
	stream agentv1.AgentService_ConnectServer
	audit  AuditLogger
	maxOut int64

	agentVersion     string
	platform         string
	wireGuardAddress string
	capabilities     []string
	connectedAt      time.Time
	remoteAddr       string
	certSerial       string
	certNotAfter     time.Time

	sendMu sync.Mutex

	mu            sync.Mutex
	pending       map[string]chan *agentv1.AgentMessage
	lastHeartbeat time.Time
	closeErr      error

	inflight    chan struct{}
	limiter     *rateLimiter
	execTimeout time.Duration

	closed    chan struct{}
	closeOnce sync.Once
}

// SessionInfo is an immutable snapshot for the API and Read payloads.
type SessionInfo struct {
	ID                  string    `json:"id"`
	HostID              string    `json:"hostId"`
	AgentVersion        string    `json:"agentVersion,omitempty"`
	Platform            string    `json:"platform,omitempty"`
	Capabilities        []string  `json:"capabilities,omitempty"`
	WireGuardAddress    string    `json:"wireguardAddress,omitempty"`
	ConnectedAt         time.Time `json:"connectedAt"`
	LastHeartbeat       time.Time `json:"lastHeartbeat,omitempty"`
	CertificateSerial   string    `json:"certificateSerial,omitempty"`
	CertificateNotAfter time.Time `json:"certificateNotAfter,omitempty"`
	RemoteAddr          string    `json:"remoteAddr,omitempty"`
	Pending             int       `json:"pending"`
}

func newSession(id string, stream agentv1.AgentService_ConnectServer, hello *agentv1.ClientHello, identity Identity, remoteAddr string, cfg Config, audit AuditLogger) *Session {
	now := time.Now().UTC()
	return &Session{
		id:               id,
		hostID:           identity.HostID,
		stream:           stream,
		audit:            audit,
		maxOut:           cfg.MaxOutputBytes,
		agentVersion:     hello.GetAgentVersion(),
		platform:         hello.GetPlatform(),
		wireGuardAddress: hello.GetWireguardAddress(),
		capabilities:     hello.GetCapabilities(),
		connectedAt:      now,
		lastHeartbeat:    now,
		remoteAddr:       remoteAddr,
		certSerial:       identity.Serial,
		certNotAfter:     identity.NotAfter,
		pending:          map[string]chan *agentv1.AgentMessage{},
		inflight:         make(chan struct{}, cfg.MaxInflight),
		limiter:          newRateLimiter(cfg.RequestsPerMinute, nil),
		execTimeout:      cfg.ExecTimeout,
		closed:           make(chan struct{}),
	}
}

// ID returns the session identifier.
func (s *Session) ID() string { return s.id }

// HostID returns the host identity proven by the client certificate.
func (s *Session) HostID() string { return s.hostID }

// WireGuardAddress returns the host's wg link address when the agent reported
// one, else "".
func (s *Session) WireGuardAddress() string { return s.wireGuardAddress }

// Info snapshots the session.
func (s *Session) Info() SessionInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return SessionInfo{
		ID:                  s.id,
		HostID:              s.hostID,
		AgentVersion:        s.agentVersion,
		Platform:            s.platform,
		Capabilities:        append([]string(nil), s.capabilities...),
		WireGuardAddress:    s.wireGuardAddress,
		ConnectedAt:         s.connectedAt,
		LastHeartbeat:       s.lastHeartbeat,
		CertificateSerial:   s.certSerial,
		CertificateNotAfter: s.certNotAfter,
		RemoteAddr:          s.remoteAddr,
		Pending:             len(s.pending),
	}
}

// Closed reports whether the session has ended.
func (s *Session) Closed() bool {
	select {
	case <-s.closed:
		return true
	default:
		return false
	}
}

// send serializes writes to the bidirectional stream: gRPC allows one
// concurrent sender, and responses, renewals and revocations can race.
func (s *Session) send(msg *agentv1.ServerMessage) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if err := s.stream.Send(msg); err != nil {
		return fmt.Errorf("agent: send to %s: %w", s.hostID, err)
	}
	return nil
}

// touchHeartbeat records agent liveness.
func (s *Session) touchHeartbeat() {
	s.mu.Lock()
	s.lastHeartbeat = time.Now().UTC()
	s.mu.Unlock()
}

// noteRevocation tells the agent why it is being disconnected. Delivery is
// best effort (the stream may already be gone); the authoritative revocation
// is the CA state, which rejects the certificate on reconnect.
func (s *Session) noteRevocation(reason string) {
	if err := s.send(&agentv1.ServerMessage{Payload: &agentv1.ServerMessage_Revoke{Revoke: &agentv1.RevokeNotice{Reason: reason}}}); err != nil {
		log.Printf("agent: deliver revoke notice to %s: %v", s.hostID, err)
	}
}

// close ends the session exactly once and fails every waiter. reason is
// recorded as the error returned to in-flight requests.
func (s *Session) close(reason string) {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		if reason == "" {
			reason = "session closed"
		}
		s.closeErr = fmt.Errorf("%w: %s", ErrSessionClosed, reason)
		s.mu.Unlock()
		close(s.closed)
	})
}

func (s *Session) closeError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closeErr != nil {
		return s.closeErr
	}
	return ErrSessionClosed
}

// acquire enforces the rate limit and the in-flight cap.
func (s *Session) acquire(ctx context.Context) (release func(), err error) {
	if s.Closed() {
		return nil, s.closeError()
	}
	if !s.limiter.allow() {
		return nil, fmt.Errorf("%w for host %s", ErrRateLimited, s.hostID)
	}
	select {
	case s.inflight <- struct{}{}:
		return func() { <-s.inflight }, nil
	default:
		// Fail fast instead of queueing: a blocked transport call would
		// otherwise hold the caller (and its request slot) indefinitely.
		return nil, fmt.Errorf("%w for host %s", ErrTooManyInflight, s.hostID)
	}
}

func (s *Session) registerPending(requestID string) chan *agentv1.AgentMessage {
	ch := make(chan *agentv1.AgentMessage, 1)
	s.mu.Lock()
	s.pending[requestID] = ch
	s.mu.Unlock()
	return ch
}

func (s *Session) finishPending(requestID string) {
	s.mu.Lock()
	delete(s.pending, requestID)
	s.mu.Unlock()
}

// handleResponse routes an agent reply to its waiter. It reports whether the
// request ID was known.
func (s *Session) handleResponse(requestID string, msg *agentv1.AgentMessage) bool {
	if requestID == "" {
		return false
	}
	s.mu.Lock()
	ch, ok := s.pending[requestID]
	s.mu.Unlock()
	if !ok {
		return false
	}
	select {
	case ch <- msg:
	default:
		// The waiter gave up (ctx cancelled); drop the late reply.
	}
	return true
}

func (s *Session) sendCancel(requestID string) {
	_ = s.send(&agentv1.ServerMessage{Payload: &agentv1.ServerMessage_Cancel{Cancel: &agentv1.CancelRequest{RequestId: requestID}}})
}

func (s *Session) newRequestID() (string, error) {
	id, err := randomToken(8)
	if err != nil {
		return "", err
	}
	return id, nil
}

// RunCommand executes a command through the agent and returns combined
// output, mirroring the SSH transport's Runner semantics.
func (s *Session) RunCommand(ctx context.Context, command string) (string, error) {
	if command == "" {
		return "", fmt.Errorf("agent: command is required")
	}
	release, err := s.acquire(ctx)
	if err != nil {
		return "", err
	}
	defer release()

	requestID, err := s.newRequestID()
	if err != nil {
		return "", err
	}
	ch := s.registerPending(requestID)
	defer s.finishPending(requestID)

	started := time.Now()
	if err := s.send(&agentv1.ServerMessage{Payload: &agentv1.ServerMessage_ExecRequest{ExecRequest: &agentv1.ExecRequest{
		RequestId:      requestID,
		Command:        command,
		TimeoutSeconds: int32(s.execTimeout / time.Second),
	}}}); err != nil {
		s.auditAction(AuditExec, requestID, command, "error", -1, err.Error(), 0)
		return "", err
	}

	select {
	case <-ctx.Done():
		s.sendCancel(requestID)
		return "", ctx.Err()
	case <-s.closed:
		return "", s.closeError()
	case msg := <-ch:
		resp := msg.GetExecResponse()
		if resp == nil {
			return "", fmt.Errorf("agent: unexpected reply type for exec request %s", requestID)
		}
		out := string(resp.GetOutput())
		duration := time.Since(started)
		if resp.GetError() != "" {
			s.auditAction(AuditExec, requestID, command, "error", int(resp.GetExitCode()), resp.GetError(), duration)
			return out, fmt.Errorf("agent command execution failed on %s: %s", s.hostID, resp.GetError())
		}
		if resp.GetExitCode() != 0 {
			s.auditAction(AuditExec, requestID, command, "error", int(resp.GetExitCode()), "", duration)
			return out, fmt.Errorf("agent command execution failed on %s: exit code %d (output: %s)", s.hostID, resp.GetExitCode(), out)
		}
		s.auditAction(AuditExec, requestID, command, "ok", 0, "", duration)
		return out, nil
	}
}

// ReadFile reads a file from the managed host.
func (s *Session) ReadFile(ctx context.Context, path string, maxBytes int64) ([]byte, error) {
	if path == "" {
		return nil, fmt.Errorf("agent: file path is required")
	}
	release, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	requestID, err := s.newRequestID()
	if err != nil {
		return nil, err
	}
	ch := s.registerPending(requestID)
	defer s.finishPending(requestID)

	if err := s.send(&agentv1.ServerMessage{Payload: &agentv1.ServerMessage_FileReadRequest{FileReadRequest: &agentv1.FileReadRequest{
		RequestId: requestID,
		Path:      path,
		MaxBytes:  maxBytes,
	}}}); err != nil {
		s.auditAction(AuditFileRead, requestID, path, "error", -1, err.Error(), 0)
		return nil, err
	}

	select {
	case <-ctx.Done():
		s.sendCancel(requestID)
		return nil, ctx.Err()
	case <-s.closed:
		return nil, s.closeError()
	case msg := <-ch:
		resp := msg.GetFileReadResponse()
		if resp == nil {
			return nil, fmt.Errorf("agent: unexpected reply type for file read request %s", requestID)
		}
		if resp.GetError() != "" {
			s.auditAction(AuditFileRead, requestID, path, "error", -1, resp.GetError(), 0)
			return nil, fmt.Errorf("agent file read failed on %s: %s", s.hostID, resp.GetError())
		}
		s.auditAction(AuditFileRead, requestID, path, "ok", 0, "", 0)
		return resp.GetContent(), nil
	}
}

// WriteFile writes a file on the managed host.
func (s *Session) WriteFile(ctx context.Context, path string, content []byte, mode os.FileMode, createDirs bool) (int64, error) {
	if path == "" {
		return 0, fmt.Errorf("agent: file path is required")
	}
	release, err := s.acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer release()

	requestID, err := s.newRequestID()
	if err != nil {
		return 0, err
	}
	ch := s.registerPending(requestID)
	defer s.finishPending(requestID)

	if err := s.send(&agentv1.ServerMessage{Payload: &agentv1.ServerMessage_FileWriteRequest{FileWriteRequest: &agentv1.FileWriteRequest{
		RequestId:  requestID,
		Path:       path,
		Content:    content,
		Mode:       uint32(mode.Perm()),
		CreateDirs: createDirs,
	}}}); err != nil {
		s.auditAction(AuditFileWrite, requestID, path, "error", -1, err.Error(), 0)
		return 0, err
	}

	select {
	case <-ctx.Done():
		s.sendCancel(requestID)
		return 0, ctx.Err()
	case <-s.closed:
		return 0, s.closeError()
	case msg := <-ch:
		resp := msg.GetFileWriteResponse()
		if resp == nil {
			return 0, fmt.Errorf("agent: unexpected reply type for file write request %s", requestID)
		}
		if resp.GetError() != "" {
			s.auditAction(AuditFileWrite, requestID, path, "error", -1, resp.GetError(), 0)
			return resp.GetBytesWritten(), fmt.Errorf("agent file write failed on %s: %s", s.hostID, resp.GetError())
		}
		s.auditAction(AuditFileWrite, requestID, path, "ok", 0, "", 0)
		return resp.GetBytesWritten(), nil
	}
}

// auditAction records an operation outcome. Audit failures are logged by the
// server's caller path but never hide the operation's own result.
func (s *Session) auditAction(event, requestID, detail, outcome string, exitCode int, errMsg string, duration time.Duration) {
	if s.audit == nil {
		return
	}
	_ = s.audit.Log(AuditEvent{
		Event:      event,
		HostID:     s.hostID,
		RequestID:  requestID,
		Operation:  event,
		Detail:     truncate(detail, 1024),
		Outcome:    outcome,
		ExitCode:   exitCode,
		Error:      errMsg,
		DurationMS: duration.Milliseconds(),
		RemoteAddr: s.remoteAddr,
	})
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…(truncated)"
}

package agent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	agentv1 "air-traffic-control/backend/pkg/agent/proto/agentv1"
)

// serverCertificateTTL bounds ATC's own agent listener certificate. Host
// certificates use Config.CertificateTTL.
const serverCertificateTTL = 365 * 24 * time.Hour

// Server is the ATC-side agent gRPC server. Agents dial in, authenticate with
// mTLS and stay connected; ATC multiplexes operations over each session.
type Server struct {
	agentv1.UnimplementedAgentServiceServer

	cfg        Config
	ca         CertificateAuthority
	enrollment EnrollmentStore
	audit      AuditLogger
	sessions   *Registry

	grpc      *grpc.Server
	tlsConfig *tls.Config

	mu       sync.Mutex
	listener net.Listener
	stopped  bool
	stopOnce sync.Once
}

// NewServer opens (or creates) the CA, enrollment store and audit trail, then
// builds the mTLS gRPC server. Call Start to bind the listener.
func NewServer(cfg Config) (*Server, error) {
	cfg = cfg.WithDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	ca, err := OpenFileCA(cfg.CADir, cfg.CertificateTTL)
	if err != nil {
		return nil, err
	}
	enrollment, err := OpenFileEnrollmentStore(EnrollmentPath(cfg.CADir))
	if err != nil {
		return nil, err
	}
	audit, err := OpenJSONLAuditLog(cfg.AuditLogPath)
	if err != nil {
		return nil, err
	}

	s := &Server{
		cfg:        cfg,
		ca:         ca,
		enrollment: enrollment,
		audit:      audit,
		sessions:   NewRegistry(),
	}
	tlsConfig, err := s.buildTLSConfig()
	if err != nil {
		_ = audit.Close()
		return nil, err
	}
	s.tlsConfig = tlsConfig

	s.grpc = grpc.NewServer(
		grpc.Creds(credentials.NewTLS(tlsConfig)),
		grpc.MaxRecvMsgSize(DefaultMaxMessageBytes),
		grpc.MaxSendMsgSize(DefaultMaxMessageBytes),
		grpc.KeepaliveParams(keepalive.ServerParameters{
			Time:    60 * time.Second,
			Timeout: 20 * time.Second,
		}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime:             10 * time.Second,
			PermitWithoutStream: true,
		}),
	)
	agentv1.RegisterAgentServiceServer(s.grpc, s)
	return s, nil
}

func (s *Server) buildTLSConfig() (*tls.Config, error) {
	serverCert, err := s.ca.Issue(context.Background(), IssueRequest{
		HostID:      s.cfg.ServerName,
		Kind:        CertificateServer,
		DNSNames:    []string{"localhost"},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
		TTL:         serverCertificateTTL,
	})
	if err != nil {
		return nil, fmt.Errorf("agent: issue server certificate: %w", err)
	}
	tlsCert, err := tls.X509KeyPair(serverCert.CertificatePEM, serverCert.PrivateKeyPEM)
	if err != nil {
		return nil, fmt.Errorf("agent: load server certificate: %w", err)
	}
	clientCAs := x509.NewCertPool()
	if !clientCAs.AppendCertsFromPEM(s.ca.TrustBundlePEM()) {
		return nil, fmt.Errorf("agent: CA trust bundle is not valid PEM")
	}
	return &tls.Config{
		Certificates: []tls.Certificate{tlsCert},
		ClientCAs:    clientCAs,
		// Enrollment must work before the host holds a certificate, so a
		// client cert is optional at the TLS layer. Connect enforces it.
		ClientAuth: tls.VerifyClientCertIfGiven,
		MinVersion: tls.VersionTLS12,
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return nil
			}
			leaf, err := x509.ParseCertificate(rawCerts[0])
			if err != nil {
				return fmt.Errorf("agent: parse peer certificate: %w", err)
			}
			revoked, err := s.ca.IsRevoked(context.Background(), SerialString(leaf))
			if err != nil {
				return err
			}
			if revoked {
				return fmt.Errorf("%w (serial %s)", ErrCertificateRevoked, SerialString(leaf))
			}
			return nil
		},
	}, nil
}

// Config returns the effective configuration.
func (s *Server) Config() Config { return s.cfg }

// Registry returns the live session registry.
func (s *Server) Registry() *Registry { return s.sessions }

// CA returns the certificate authority.
func (s *Server) CA() CertificateAuthority { return s.ca }

// Enrollment returns the enrollment token store.
func (s *Server) Enrollment() EnrollmentStore { return s.enrollment }

// Audit returns the audit trail.
func (s *Server) Audit() AuditLogger { return s.audit }

// Start binds the configured TCP listener and serves gRPC in the background.
func (s *Server) Start() error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return fmt.Errorf("agent: server is stopped")
	}
	if s.listener != nil {
		s.mu.Unlock()
		return fmt.Errorf("agent: server already listening on %s", s.listener.Addr())
	}
	lis, err := net.Listen("tcp", s.cfg.Listen)
	if err != nil {
		s.mu.Unlock()
		return fmt.Errorf("agent: listen on %s: %w", s.cfg.Listen, err)
	}
	s.listener = lis
	s.mu.Unlock()

	go s.serve(lis)
	log.Printf("agent transport: gRPC listener on %s", lis.Addr())
	return nil
}

// ServeListener serves gRPC on an already-bound listener. It is the entry
// point for in-process tests (bufconn) and for callers that own the socket.
func (s *Server) ServeListener(lis net.Listener) error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return fmt.Errorf("agent: server is stopped")
	}
	if s.listener != nil {
		s.mu.Unlock()
		return fmt.Errorf("agent: server already listening on %s", s.listener.Addr())
	}
	s.listener = lis
	s.mu.Unlock()

	go s.serve(lis)
	return nil
}

func (s *Server) serve(lis net.Listener) {
	if err := s.grpc.Serve(lis); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		log.Printf("agent transport: gRPC server stopped with error: %v", err)
	}
}

// Addr returns the bound listener address, or nil before Start.
func (s *Server) Addr() net.Addr {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener == nil {
		return nil
	}
	return s.listener.Addr()
}

// Stop gracefully stops the gRPC server and every agent session. It is
// idempotent and bounded by DefaultShutdownGracePeriod.
func (s *Server) Stop() {
	s.stopOnce.Do(func() {
		s.mu.Lock()
		s.stopped = true
		lis := s.listener
		s.mu.Unlock()

		s.sessions.CloseAll("ATC agent server shutting down")

		done := make(chan struct{})
		go func() {
			s.grpc.GracefulStop()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(DefaultShutdownGracePeriod):
			s.grpc.Stop()
			<-done
		}
		if lis != nil {
			_ = lis.Close()
		}
		if err := s.audit.Close(); err != nil {
			log.Printf("agent transport: close audit log: %v", err)
		}
	})
}

// Enroll exchanges a one-time enrollment token for a per-host client
// certificate. It runs over server-authenticated TLS only.
func (s *Server) Enroll(ctx context.Context, req *agentv1.EnrollRequest) (*agentv1.EnrollResponse, error) {
	hostID := strings.TrimSpace(req.GetHostId())
	if hostID == "" {
		return nil, status.Error(codes.InvalidArgument, "host_id is required")
	}

	enrolledHost, err := s.enrollment.Consume(ctx, req.GetEnrollmentToken())
	if err != nil {
		s.auditEvent(AuditSessionRejected, hostID, "", "", "denied", err.Error())
		if errors.Is(err, ErrEnrollmentTokenInvalid) {
			return nil, status.Error(codes.Unauthenticated, ErrEnrollmentTokenInvalid.Error())
		}
		return nil, status.Error(codes.Internal, err.Error())
	}
	if enrolledHost != hostID {
		s.auditEvent(AuditSessionRejected, hostID, "", "", "denied", "enrollment token belongs to another host")
		return nil, status.Error(codes.PermissionDenied, "enrollment token does not belong to this host")
	}

	issued, err := s.ca.Issue(ctx, IssueRequest{HostID: hostID, Kind: CertificateClient})
	if err != nil {
		s.auditEvent(AuditCertificateIssued, hostID, "", "", "error", err.Error())
		return nil, status.Error(codes.Internal, err.Error())
	}
	s.auditEvent(AuditCertificateIssued, hostID, "", "enrollment", "ok", "")

	return &agentv1.EnrollResponse{
		CertificatePem:   issued.CertificatePEM,
		PrivateKeyPem:    issued.PrivateKeyPEM,
		CaCertificatePem: s.ca.TrustBundlePEM(),
		NotAfterUnix:     issued.NotAfter.Unix(),
	}, nil
}

// Connect serves one agent's persistent reverse control stream.
func (s *Server) Connect(stream agentv1.AgentService_ConnectServer) error {
	ctx := stream.Context()
	identity, remoteAddr, err := s.peerIdentity(ctx)
	if err != nil {
		return status.Error(codes.Unauthenticated, err.Error())
	}

	first, err := s.recvWithTimeout(stream)
	if err != nil {
		return status.Error(codes.InvalidArgument, fmt.Sprintf("agent handshake: %v", err))
	}
	hello := first.GetHello()
	if hello == nil {
		return status.Error(codes.InvalidArgument, "agent handshake: first message must be ClientHello")
	}
	helloHost := strings.TrimSpace(hello.GetHostId())
	if helloHost != identity.HostID {
		return status.Error(codes.PermissionDenied, fmt.Sprintf("agent handshake: hello host %q does not match certificate identity %q", helloHost, identity.HostID))
	}

	sessionID, err := randomToken(16)
	if err != nil {
		return status.Error(codes.Internal, err.Error())
	}
	sess := newSession(sessionID, stream, hello, identity, remoteAddr, s.cfg, s.audit)
	s.auditEvent(AuditSessionOpened, sess.HostID(), "", "connect", "ok", "")

	// Send ServerHello BEFORE the session becomes visible in the registry.
	// Requests and revocation notices are sent on the same stream, so a
	// session registered first could have an ExecRequest overtake the hello
	// and confuse the agent's handshake.
	if err := sess.send(&agentv1.ServerMessage{Payload: &agentv1.ServerMessage_Hello{Hello: &agentv1.ServerHello{
		SessionId:                sessionID,
		HostId:                   sess.HostID(),
		HeartbeatIntervalSeconds: int32(s.cfg.HeartbeatInterval / time.Second),
		CertificateNotAfterUnix:  identity.NotAfter.Unix(),
		MaxInflightRequests:      int32(s.cfg.MaxInflight),
	}}}); err != nil {
		sess.close("failed to deliver ServerHello")
		s.auditEvent(AuditSessionClosed, sess.HostID(), "", "", "error", err.Error())
		return status.Error(codes.Unavailable, err.Error())
	}

	if previous := s.sessions.Register(sess); previous != nil {
		previous.noteRevocation("superseded by a new agent session")
		previous.close("superseded by a new agent session")
	}
	defer func() {
		s.sessions.Unregister(sess)
		sess.close("agent stream ended")
		s.auditEvent(AuditSessionClosed, sess.HostID(), "", "", "ok", "")
	}()

	renewCtx, cancelRenew := context.WithCancel(ctx)
	defer cancelRenew()
	go s.renewLoop(renewCtx, sess)

	for {
		msg, err := stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		switch payload := msg.GetPayload().(type) {
		case *agentv1.AgentMessage_Heartbeat:
			_ = payload
			sess.touchHeartbeat()
			if err := sess.send(&agentv1.ServerMessage{Payload: &agentv1.ServerMessage_HeartbeatAck{HeartbeatAck: &agentv1.HeartbeatAck{ServerUnix: time.Now().Unix()}}}); err != nil {
				return status.Error(codes.Unavailable, err.Error())
			}
		case *agentv1.AgentMessage_ExecResponse:
			s.routeResponse(sess, payload.ExecResponse.GetRequestId(), msg)
		case *agentv1.AgentMessage_FileReadResponse:
			s.routeResponse(sess, payload.FileReadResponse.GetRequestId(), msg)
		case *agentv1.AgentMessage_FileWriteResponse:
			s.routeResponse(sess, payload.FileWriteResponse.GetRequestId(), msg)
		default:
			return status.Error(codes.InvalidArgument, "unsupported agent message payload")
		}
	}
}

func (s *Server) routeResponse(sess *Session, requestID string, msg *agentv1.AgentMessage) {
	if !sess.handleResponse(requestID, msg) {
		// A response for an abandoned (cancelled) request is expected.
		log.Printf("agent transport: dropping response for unknown request %q from %s", requestID, sess.HostID())
	}
}

func (s *Server) recvWithTimeout(stream agentv1.AgentService_ConnectServer) (*agentv1.AgentMessage, error) {
	type result struct {
		msg *agentv1.AgentMessage
		err error
	}
	ch := make(chan result, 1)
	go func() {
		msg, err := stream.Recv()
		ch <- result{msg: msg, err: err}
	}()
	timer := time.NewTimer(s.cfg.HandshakeTimeout)
	defer timer.Stop()
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, r.err
		}
		return r.msg, nil
	case <-timer.C:
		return nil, fmt.Errorf("timed out after %s", s.cfg.HandshakeTimeout)
	case <-stream.Context().Done():
		return nil, stream.Context().Err()
	}
}

// peerIdentity requires a verified client certificate and extracts its host
// identity. TLS already verified the chain; revocation is re-checked here in
// case the serial was revoked after the handshake.
func (s *Server) peerIdentity(ctx context.Context) (Identity, string, error) {
	p, ok := peer.FromContext(ctx)
	if !ok || p.AuthInfo == nil {
		return Identity{}, "", fmt.Errorf("agent: no peer credentials")
	}
	tlsInfo, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok {
		return Identity{}, "", fmt.Errorf("agent: peer is not using TLS")
	}
	if len(tlsInfo.State.PeerCertificates) == 0 {
		return Identity{}, "", fmt.Errorf("agent: a client certificate is required")
	}
	leaf := tlsInfo.State.PeerCertificates[0]
	identity, err := IdentityFromCertificate(leaf)
	if err != nil {
		return Identity{}, "", err
	}
	revoked, err := s.ca.IsRevoked(ctx, identity.Serial)
	if err != nil {
		return Identity{}, "", err
	}
	if revoked {
		return Identity{}, "", fmt.Errorf("%w (serial %s)", ErrCertificateRevoked, identity.Serial)
	}
	return identity, p.Addr.String(), nil
}

// renewLoop rotates a session's short-lived certificate shortly before it
// expires. The new certificate travels over the authenticated stream; the
// agent persists it for its next connection.
func (s *Server) renewLoop(ctx context.Context, sess *Session) {
	info := sess.Info()
	if info.CertificateNotAfter.IsZero() {
		return
	}
	lifetime := time.Until(info.CertificateNotAfter)
	if lifetime <= 0 {
		return
	}
	delay := lifetime / 2
	if s.cfg.RenewalLead > 0 {
		delay = lifetime - s.cfg.RenewalLead
		if delay < 0 {
			delay = 0
		}
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-sess.closed:
		return
	case <-timer.C:
	}

	revoked, err := s.ca.IsRevoked(ctx, info.CertificateSerial)
	if err != nil || revoked {
		if err != nil {
			log.Printf("agent transport: renewal check for %s: %v", info.HostID, err)
		}
		return
	}
	issued, err := s.ca.Issue(ctx, IssueRequest{HostID: info.HostID, Kind: CertificateClient})
	if err != nil {
		log.Printf("agent transport: renew certificate for %s: %v", info.HostID, err)
		return
	}
	if err := sess.send(&agentv1.ServerMessage{Payload: &agentv1.ServerMessage_CertificateRenewal{CertificateRenewal: &agentv1.CertificateRenewal{
		CertificatePem: issued.CertificatePEM,
		PrivateKeyPem:  issued.PrivateKeyPEM,
		NotAfterUnix:   issued.NotAfter.Unix(),
	}}}); err != nil {
		log.Printf("agent transport: deliver renewed certificate to %s: %v", info.HostID, err)
		return
	}
	s.auditEvent(AuditCertificateIssued, info.HostID, "", "renewal", "ok", "")
}

// RevokeHost revokes every certificate issued to hostID and disconnects its
// live session. It returns the number of certificates newly revoked.
func (s *Server) RevokeHost(ctx context.Context, hostID, reason string) (int, error) {
	revoker, ok := s.ca.(interface {
		RevokeHost(ctx context.Context, hostID, reason string) (int, error)
	})
	if !ok {
		return 0, fmt.Errorf("agent: configured CA does not support revoking by host")
	}
	count, err := revoker.RevokeHost(ctx, hostID, reason)
	if err != nil {
		return 0, err
	}
	if sess, live := s.sessions.Get(hostID); live {
		sess.noteRevocation(reason)
		sess.close("certificate revoked: " + reason)
	}
	s.auditEvent(AuditCertificateRevoked, hostID, "", "revoke", "ok", reason)
	return count, nil
}

// auditEvent records a control-plane event, logging (never hiding) a write
// failure.
func (s *Server) auditEvent(event, hostID, requestID, detail, outcome, errMsg string) {
	if s.audit == nil {
		return
	}
	if err := s.audit.Log(AuditEvent{
		Event:     event,
		HostID:    hostID,
		RequestID: requestID,
		Operation: event,
		Detail:    truncate(detail, 1024),
		Outcome:   outcome,
		Error:     errMsg,
	}); err != nil {
		log.Printf("agent transport: audit %s for %s: %v", event, hostID, err)
	}
}

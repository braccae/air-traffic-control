package agent

// Residual internal coverage for the arms the server and session suites leave
// untouched: TLS config build failures, Connect send failures, peer identity
// guards, renewLoop exits, and the option-less CA, session and rate-limiter
// edges.
//
// Documented ceilings (every remaining uncovered statement in this package):
//   - ca.go:203, ca.go:306 (ecdsa.GenerateKey) and ca.go:207, ca.go:310,
//     ca.go:513, ca.go:526, server.go:312, session.go:237, session.go:256,
//     session.go:310, session.go:357, enrollment.go:93 (crypto/rand):
//     modern crypto/rand aborts the process on entropy failure instead of
//     returning an error, so there is no error path a test can reach.
//   - ca.go:225, ca.go:368 (x509.ParseCertificate of DER this process just
//     created) and ca.go:229, ca.go:372 (x509.MarshalPKCS8PrivateKey of an
//     ECDSA key): both cannot fail for their own freshly generated input.
//   - ca.go:238 (cert write after the key write succeeded): the key and cert
//     share one directory, and a cert path that could fail the rename (a
//     non-empty directory) already fails readFileIfExists at ca.go:159 before
//     either write runs. There is no seam between the two writes.
//   - fsutil.go:25, fsutil.go:29, fsutil.go:33, fsutil.go:37 (chmod, write,
//     sync and close on a fresh os.CreateTemp descriptor): only reachable with
//     an injected broken descriptor; already documented in
//     helpers_cover_test.go and covered for the reachable arms in
//     fsutil_internal_test.go.
//
// ca.go:518 (the zero high-byte fixup in randomSerial) is not a ceiling: it is
// reachable, but only when crypto/rand returns 0x00 or 0x80 as the first byte
// (2 in 256 per serial), and there is no rand seam to force it. It is therefore
// covered in most runs by chance and may show as uncovered in a given profile.

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	agentv1 "air-traffic-control/backend/pkg/agent/proto/agentv1"
)

// residualCA overrides one CertificateAuthority method at a time; every other
// method delegates to the embedded real CA (or the real interface value).
type residualCA struct {
	CertificateAuthority
	issueFn     func(context.Context, IssueRequest) (IssuedCertificate, error)
	trustFn     func() []byte
	isRevokedFn func(context.Context, string) (bool, error)
}

func (c *residualCA) Issue(ctx context.Context, req IssueRequest) (IssuedCertificate, error) {
	if c.issueFn != nil {
		return c.issueFn(ctx, req)
	}
	return c.CertificateAuthority.Issue(ctx, req)
}

func (c *residualCA) TrustBundlePEM() []byte {
	if c.trustFn != nil {
		return c.trustFn()
	}
	return c.CertificateAuthority.TrustBundlePEM()
}

func (c *residualCA) IsRevoked(ctx context.Context, serial string) (bool, error) {
	if c.isRevokedFn != nil {
		return c.isRevokedFn(ctx, serial)
	}
	return c.CertificateAuthority.IsRevoked(ctx, serial)
}

// residualAudit is an AuditLogger whose Close can fail on demand.
type residualAudit struct {
	closeErr error
	closed   bool
}

func (a *residualAudit) Log(AuditEvent) error { return nil }

func (a *residualAudit) Close() error {
	a.closed = true
	return a.closeErr
}

// residualAuthInfo is a credentials.AuthInfo that is not TLS.
type residualAuthInfo struct{}

func (residualAuthInfo) AuthType() string { return "residual" }

// residualStream is a scripted agent Connect stream: Context, Recv and Send are
// controllable, the rest of grpc.ServerStream is never called.
type residualStream struct {
	grpc.ServerStream
	ctx    context.Context
	recvFn func() (*agentv1.AgentMessage, error)
	sendFn func(*agentv1.ServerMessage) error
}

var _ agentv1.AgentService_ConnectServer = (*residualStream)(nil)

func (s *residualStream) Context() context.Context { return s.ctx }

func (s *residualStream) Recv() (*agentv1.AgentMessage, error) {
	if s.recvFn != nil {
		return s.recvFn()
	}
	return nil, io.EOF
}

func (s *residualStream) Send(msg *agentv1.ServerMessage) error {
	if s.sendFn != nil {
		return s.sendFn(msg)
	}
	return nil
}

// residualPeerContext builds the gRPC peer context a real mTLS connection would
// produce, carrying cert as the verified client certificate.
func residualPeerContext(cert *x509.Certificate) context.Context {
	return peer.NewContext(context.Background(), &peer.Peer{
		Addr:     &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 4321},
		AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}},
	})
}

// residualIdentityCert carries the atc://host/<id> SAN that peerIdentity
// requires. NotAfter is deliberately zero so a Connect that gets past the
// handshake starts a renewLoop that returns immediately instead of waiting.
func residualIdentityCert(hostID string) *x509.Certificate {
	return &x509.Certificate{
		SerialNumber: big.NewInt(0x2a),
		Subject:      pkix.Name{CommonName: hostID},
		URIs:         []*url.URL{{Scheme: identityURIScheme, Host: identityURIHost, Path: "/" + hostID}},
	}
}

// newResidualServer is a Server with real limits but no listener, usable for
// calling Connect directly.
func newResidualServer(ca CertificateAuthority) *Server {
	return &Server{
		cfg: Config{
			MaxInflight:       4,
			RequestsPerMinute: 120,
			ExecTimeout:       time.Minute,
			HeartbeatInterval: 30 * time.Second,
			HandshakeTimeout:  time.Second,
		},
		ca:       ca,
		sessions: NewRegistry(),
	}
}

// newResidualSession is a real Session around stream with the given identity.
func newResidualSession(t *testing.T, stream agentv1.AgentService_ConnectServer, identity Identity, cfg Config) *Session {
	t.Helper()
	cfg = cfg.WithDefaults()
	return newSession(
		"residual-session",
		stream,
		&agentv1.ClientHello{HostId: identity.HostID},
		identity,
		"127.0.0.1:1",
		cfg,
		nil,
	)
}

func TestBuildTLSConfigFailures(t *testing.T) {
	t.Run("server certificate is not a key pair", func(t *testing.T) {
		s := &Server{
			cfg: Config{ServerName: "atc-agent"},
			ca: &residualCA{issueFn: func(context.Context, IssueRequest) (IssuedCertificate, error) {
				return IssuedCertificate{CertificatePEM: []byte("not a certificate"), PrivateKeyPEM: []byte("not a key")}, nil
			}},
		}
		if _, err := s.buildTLSConfig(); err == nil || !strings.Contains(err.Error(), "load server certificate") {
			t.Fatalf("buildTLSConfig with a garbage key pair = %v, want the load error", err)
		}
	})

	t.Run("trust bundle is not PEM", func(t *testing.T) {
		ca := mustOpenFileCA(t, t.TempDir(), time.Hour)
		s := &Server{
			cfg: Config{ServerName: "atc-agent"},
			ca: &residualCA{CertificateAuthority: ca, trustFn: func() []byte {
				return []byte("not a certificate")
			}},
		}
		if _, err := s.buildTLSConfig(); err == nil || !strings.Contains(err.Error(), "trust bundle is not valid PEM") {
			t.Fatalf("buildTLSConfig with a non-PEM trust bundle = %v, want the trust bundle error", err)
		}
	})
}

func TestTLSConfigVerifyPeerCertificateFailures(t *testing.T) {
	t.Run("unparseable certificate", func(t *testing.T) {
		ca := mustOpenFileCA(t, t.TempDir(), time.Hour)
		s := &Server{cfg: Config{ServerName: "atc-agent"}, ca: ca}
		cfg, err := s.buildTLSConfig()
		if err != nil {
			t.Fatalf("buildTLSConfig: %v", err)
		}
		err = cfg.VerifyPeerCertificate([][]byte{[]byte("not a certificate")}, nil)
		if err == nil || !strings.Contains(err.Error(), "parse peer certificate") {
			t.Fatalf("VerifyPeerCertificate(garbage) = %v, want the parse error", err)
		}
	})

	t.Run("revocation lookup fails", func(t *testing.T) {
		ca := mustOpenFileCA(t, t.TempDir(), time.Hour)
		s := &Server{cfg: Config{ServerName: "atc-agent"}, ca: &residualCA{
			CertificateAuthority: ca,
			isRevokedFn: func(context.Context, string) (bool, error) {
				return false, errors.New("revocation state unavailable")
			},
		}}
		cfg, err := s.buildTLSConfig()
		if err != nil {
			t.Fatalf("buildTLSConfig: %v", err)
		}
		block, _ := pem.Decode(newLeafCertPEM(t))
		if block == nil {
			t.Fatal("newLeafCertPEM did not return a PEM block")
		}
		err = cfg.VerifyPeerCertificate([][]byte{block.Bytes}, nil)
		if err == nil || !strings.Contains(err.Error(), "revocation state unavailable") {
			t.Fatalf("VerifyPeerCertificate with a failing revocation check = %v, want the CA error", err)
		}
	})
}

func TestServerStopLogsAuditCloseError(t *testing.T) {
	dir := t.TempDir()
	srv, err := NewServer(Config{
		Listen:       "127.0.0.1:0",
		CADir:        filepath.Join(dir, "ca"),
		AuditLogPath: filepath.Join(dir, "audit.jsonl"),
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	original := srv.audit
	fake := &residualAudit{closeErr: errors.New("audit close failed")}
	srv.audit = fake
	srv.Stop()
	if !fake.closed {
		t.Fatal("Stop did not close the audit logger")
	}
	_ = original.Close()
}

func TestConnectServerHelloSendFailure(t *testing.T) {
	ca := mustOpenFileCA(t, t.TempDir(), time.Hour)
	s := newResidualServer(ca)
	stream := &residualStream{
		ctx: residualPeerContext(residualIdentityCert("node-a")),
		recvFn: func() (*agentv1.AgentMessage, error) {
			return &agentv1.AgentMessage{Payload: &agentv1.AgentMessage_Hello{Hello: &agentv1.ClientHello{HostId: "node-a"}}}, nil
		},
		sendFn: func(*agentv1.ServerMessage) error { return errors.New("stream write failed") },
	}
	err := s.Connect(stream)
	if status.Code(err) != codes.Unavailable || !strings.Contains(err.Error(), "stream write failed") {
		t.Fatalf("Connect with a failing ServerHello send = %v, want Unavailable wrapping the stream error", err)
	}
	if _, ok := s.sessions.Get("node-a"); ok {
		t.Fatal("a session whose hello could not be delivered must not be registered")
	}
}

func TestConnectHeartbeatAckSendFailure(t *testing.T) {
	ca := mustOpenFileCA(t, t.TempDir(), time.Hour)
	s := newResidualServer(ca)
	recvs := 0
	stream := &residualStream{
		ctx: residualPeerContext(residualIdentityCert("node-a")),
		recvFn: func() (*agentv1.AgentMessage, error) {
			recvs++
			if recvs == 1 {
				return &agentv1.AgentMessage{Payload: &agentv1.AgentMessage_Hello{Hello: &agentv1.ClientHello{HostId: "node-a"}}}, nil
			}
			return &agentv1.AgentMessage{Payload: &agentv1.AgentMessage_Heartbeat{Heartbeat: &agentv1.Heartbeat{SentUnix: 1}}}, nil
		},
		sendFn: func(msg *agentv1.ServerMessage) error {
			if msg.GetHeartbeatAck() != nil {
				return errors.New("heartbeat ack write failed")
			}
			return nil
		},
	}
	err := s.Connect(stream)
	if status.Code(err) != codes.Unavailable || !strings.Contains(err.Error(), "heartbeat ack write failed") {
		t.Fatalf("Connect with a failing heartbeat ack = %v, want Unavailable wrapping the stream error", err)
	}
	if _, ok := s.sessions.Get("node-a"); ok {
		t.Fatal("the ended session must be unregistered")
	}
}

func TestRecvWithTimeoutStreamContextDone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	stream := &residualStream{
		ctx: ctx,
		recvFn: func() (*agentv1.AgentMessage, error) {
			// Recv cannot win the select: it stays blocked until the test is
			// done, so only the ready stream-context case can be chosen.
			<-release
			return nil, io.EOF
		},
	}
	s := &Server{cfg: Config{HandshakeTimeout: time.Hour}}
	msg, err := s.recvWithTimeout(stream)
	if msg != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("recvWithTimeout on a cancelled stream = (%v, %v), want (nil, context.Canceled)", msg, err)
	}
}

func TestPeerIdentityRejectsInvalidPeers(t *testing.T) {
	s := &Server{ca: mustOpenFileCA(t, t.TempDir(), time.Hour)}

	if _, _, err := s.peerIdentity(context.Background()); err == nil || !strings.Contains(err.Error(), "no peer credentials") {
		t.Fatalf("peerIdentity without a peer = %v, want the no-credentials error", err)
	}

	nonTLS := peer.NewContext(context.Background(), &peer.Peer{AuthInfo: residualAuthInfo{}})
	if _, _, err := s.peerIdentity(nonTLS); err == nil || !strings.Contains(err.Error(), "not using TLS") {
		t.Fatalf("peerIdentity with a non-TLS auth info = %v, want the not-TLS error", err)
	}

	plain := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "plain"}}
	noIdentity := peer.NewContext(context.Background(), &peer.Peer{
		Addr:     &net.TCPAddr{},
		AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{PeerCertificates: []*x509.Certificate{plain}}},
	})
	if _, _, err := s.peerIdentity(noIdentity); err == nil || !strings.Contains(err.Error(), "no atc host identity") {
		t.Fatalf("peerIdentity with a certificate lacking the ATC SAN = %v, want the identity error", err)
	}
}

func TestRenewLoopEarlyReturns(t *testing.T) {
	s := &Server{cfg: Config{}}
	stream := &coverSessionStream{}

	s.renewLoop(context.Background(), newResidualSession(t, stream, Identity{HostID: "node-a"}, Config{}))
	if len(stream.sent) != 0 {
		t.Fatalf("renewLoop sent %d messages for a session without a certificate expiry, want 0", len(stream.sent))
	}

	s.renewLoop(context.Background(), newResidualSession(t, stream, Identity{HostID: "node-a", NotAfter: time.Now().Add(-time.Minute)}, Config{}))
	if len(stream.sent) != 0 {
		t.Fatalf("renewLoop sent %d messages for an expired certificate, want 0", len(stream.sent))
	}
}

func TestRenewLoopCheckAndDeliveryFailures(t *testing.T) {
	ca := mustOpenFileCA(t, t.TempDir(), time.Hour)
	identity := Identity{HostID: "node-a", Serial: "2A", NotAfter: time.Now().Add(time.Hour)}
	// RenewalLead longer than the lifetime collapses the timer delay to 0, so
	// the renewal attempt runs immediately and deterministically.
	cfg := Config{RenewalLead: 2 * time.Hour}

	t.Run("revocation check fails", func(t *testing.T) {
		stream := &coverSessionStream{}
		sess := newResidualSession(t, stream, identity, Config{})
		s := &Server{cfg: cfg, ca: &residualCA{CertificateAuthority: ca, isRevokedFn: func(context.Context, string) (bool, error) {
			return false, errors.New("revocation state unavailable")
		}}}
		s.renewLoop(context.Background(), sess)
		if len(stream.sent) != 0 {
			t.Fatalf("renewLoop sent %d messages after a failed revocation check, want 0", len(stream.sent))
		}
	})

	t.Run("renewed certificate cannot be delivered", func(t *testing.T) {
		stream := &coverSessionStream{sendFn: func(*agentv1.ServerMessage) error {
			return errors.New("stream write failed")
		}}
		sess := newResidualSession(t, stream, identity, Config{})
		s := &Server{cfg: cfg, ca: ca}
		s.renewLoop(context.Background(), sess)
		if len(stream.sent) != 1 {
			t.Fatalf("renewLoop sent %d messages, want the one failed renewal", len(stream.sent))
		}
		if stream.sent[0].GetCertificateRenewal() == nil {
			t.Fatalf("renewal payload = %T, want a CertificateRenewal", stream.sent[0].GetPayload())
		}
	})
}

func TestRevokeHostWithoutHostRevoker(t *testing.T) {
	// CertificateAuthority already declares RevokeHost, so the optional
	// interface assertion can only fail for a nil CA: any real implementation
	// necessarily satisfies it.
	s := &Server{}
	count, err := s.RevokeHost(context.Background(), "node-a", "reason")
	if count != 0 || err == nil || !strings.Contains(err.Error(), "does not support revoking by host") {
		t.Fatalf("RevokeHost without a CA = (%d, %v), want 0 and the unsupported error", count, err)
	}
}

func TestAuditEventWithoutLogger(t *testing.T) {
	// Must be a silent no-op, not a nil-pointer panic.
	(&Server{}).auditEvent(AuditSessionOpened, "node-a", "req", "detail", "ok", "")
}

func TestNoteRevocationSendFailure(t *testing.T) {
	stream := &coverSessionStream{sendFn: func(*agentv1.ServerMessage) error { return errors.New("stream gone") }}
	s := newCoverSession(t, stream, nil)
	s.noteRevocation("certificate revoked")
	if len(stream.sent) != 1 || stream.sent[0].GetRevoke() == nil {
		t.Fatalf("noteRevocation sent %v, want one revoke notice", stream.sent)
	}
}

func TestReadFileEmptyPath(t *testing.T) {
	s := newCoverSession(t, &coverSessionStream{}, nil)
	if _, err := s.ReadFile(context.Background(), "", 0); err == nil || !strings.Contains(err.Error(), "file path is required") {
		t.Fatalf("ReadFile with an empty path = %v, want the path error", err)
	}
}

func TestRateLimiterClampsSubOneBudget(t *testing.T) {
	now := time.Unix(0, 0)
	limiter := newRateLimiter(0, func() time.Time { return now })
	if limiter.perMinute != 1 {
		t.Fatalf("perMinute = %v, want the clamped 1", limiter.perMinute)
	}
	if !limiter.allow() {
		t.Fatal("the clamped limiter must allow its first request")
	}
	if limiter.allow() {
		t.Fatal("the clamped limiter must allow only one request per instant")
	}
}

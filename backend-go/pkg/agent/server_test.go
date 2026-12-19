package agent_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/test/bufconn"

	"air-traffic-control/backend/pkg/agent"
	agentv1 "air-traffic-control/backend/pkg/agent/proto/agentv1"
)

const bufSize = 1 << 20

// testEnv is a real agent server (real CA, audit log and sessions) on an
// in-process bufconn listener. No host or network is involved.
type testEnv struct {
	server     *agent.Server
	ca         agent.CertificateAuthority
	lis        *bufconn.Listener
	serverName string
	dir        string
}

func newTestEnv(t *testing.T, mutate func(*agent.Config)) *testEnv {
	t.Helper()
	dir := t.TempDir()
	cfg := agent.Config{
		Listen:             "127.0.0.1:0",
		CADir:              filepath.Join(dir, "ca"),
		AuditLogPath:       filepath.Join(dir, "audit.jsonl"),
		ServerName:         "atc-agent",
		CertificateTTL:     time.Minute,
		EnrollmentTokenTTL: time.Minute,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	server, err := agent.NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	lis := bufconn.Listen(bufSize)
	if err := server.ServeListener(lis); err != nil {
		t.Fatalf("ServeListener: %v", err)
	}
	t.Cleanup(server.Stop)
	return &testEnv{
		server:     server,
		ca:         server.CA(),
		lis:        lis,
		serverName: cfg.ServerName,
		dir:        dir,
	}
}

func (e *testEnv) dialer() func(context.Context, string) (net.Conn, error) {
	return func(ctx context.Context, _ string) (net.Conn, error) {
		return e.lis.DialContext(ctx)
	}
}

func (e *testEnv) caPool(t *testing.T) *x509.CertPool {
	t.Helper()
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(e.ca.TrustBundlePEM()) {
		t.Fatal("failed to add the CA bundle")
	}
	return pool
}

// serverOnlyTLS is the enrollment-time configuration: the agent verifies ATC
// but presents no client certificate yet.
func (e *testEnv) serverOnlyTLS(t *testing.T) *tls.Config {
	t.Helper()
	return &tls.Config{
		RootCAs:    e.caPool(t),
		ServerName: e.serverName,
		MinVersion: tls.VersionTLS12,
	}
}

func (e *testEnv) clientTLS(t *testing.T, hostID string) *tls.Config {
	t.Helper()
	issued, err := e.ca.Issue(context.Background(), agent.IssueRequest{HostID: hostID, Kind: agent.CertificateClient})
	if err != nil {
		t.Fatalf("issue client certificate for %s: %v", hostID, err)
	}
	cert, err := tls.X509KeyPair(issued.CertificatePEM, issued.PrivateKeyPEM)
	if err != nil {
		t.Fatalf("load client certificate: %v", err)
	}
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		RootCAs:      e.caPool(t),
		ServerName:   e.serverName,
		MinVersion:   tls.VersionTLS12,
	}
}

func (e *testEnv) dial(t *testing.T, tlsCfg *tls.Config) *grpc.ClientConn {
	t.Helper()
	conn, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithContextDialer(e.dialer()),
		grpc.WithTransportCredentials(credentials.NewTLS(tlsCfg)),
	)
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// fakeAgent is the test-side agent: it speaks the real generated gRPC protocol
// over the real server. It is a test double for the agent daemon only; every
// production path under test (TLS, CA, sessions, audit) is real.
type fakeAgent struct {
	stream agentv1.AgentService_ConnectClient
	cancel context.CancelFunc
	done   chan struct{}

	execFn func(command string, timeout int32) (output string, exitCode int32, errMsg string)

	mu           sync.Mutex
	helloAck     *agentv1.ServerHello
	execRequests []string
	cancels      []string
	renewals     []*agentv1.CertificateRenewal
	revocations  []string
	files        map[string][]byte
	streamErr    error
}

func startFakeAgent(t *testing.T, env *testEnv, hello *agentv1.ClientHello, execFn func(string, int32) (string, int32, string)) *fakeAgent {
	t.Helper()
	conn := env.dial(t, env.clientTLS(t, hello.GetHostId()))
	return startFakeAgentOnConn(t, conn, hello, execFn)
}

func startFakeAgentOnConn(t *testing.T, conn *grpc.ClientConn, hello *agentv1.ClientHello, execFn func(string, int32) (string, int32, string)) *fakeAgent {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stream, err := agentv1.NewAgentServiceClient(conn).Connect(ctx)
	if err != nil {
		cancel()
		t.Fatalf("open Connect stream: %v", err)
	}
	if execFn == nil {
		execFn = func(command string, _ int32) (string, int32, string) {
			return "ran: " + command, 0, ""
		}
	}
	f := &fakeAgent{
		stream: stream,
		cancel: cancel,
		done:   make(chan struct{}),
		execFn: execFn,
		files:  map[string][]byte{},
	}
	if hello != nil {
		if err := stream.Send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_Hello{Hello: hello}}); err != nil {
			cancel()
			t.Fatalf("send hello: %v", err)
		}
	}
	go f.loop()
	t.Cleanup(f.stop)
	return f
}

func (f *fakeAgent) loop() {
	defer close(f.done)
	// Ending the loop (revocation, stream error) tears the stream down like a
	// real agent process exiting would.
	defer f.cancel()
	first, err := f.stream.Recv()
	if err != nil {
		f.setErr(err)
		return
	}
	if ack := first.GetHello(); ack != nil {
		f.mu.Lock()
		f.helloAck = ack
		f.mu.Unlock()
	}
	for {
		msg, err := f.stream.Recv()
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, context.Canceled) {
				f.setErr(err)
			}
			return
		}
		switch payload := msg.GetPayload().(type) {
		case *agentv1.ServerMessage_ExecRequest:
			req := payload.ExecRequest
			f.mu.Lock()
			f.execRequests = append(f.execRequests, req.GetCommand())
			f.mu.Unlock()
			out, code, errMsg := f.execFn(req.GetCommand(), req.GetTimeoutSeconds())
			_ = f.stream.Send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_ExecResponse{ExecResponse: &agentv1.ExecResponse{
				RequestId: req.GetRequestId(),
				Output:    []byte(out),
				ExitCode:  code,
				Error:     errMsg,
			}}})
		case *agentv1.ServerMessage_FileReadRequest:
			req := payload.FileReadRequest
			f.mu.Lock()
			content, ok := f.files[req.GetPath()]
			f.mu.Unlock()
			resp := &agentv1.FileReadResponse{RequestId: req.GetRequestId()}
			if !ok {
				resp.Error = "no such file"
			} else {
				resp.Content = content
				resp.Size = int64(len(content))
			}
			_ = f.stream.Send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_FileReadResponse{FileReadResponse: resp}})
		case *agentv1.ServerMessage_FileWriteRequest:
			req := payload.FileWriteRequest
			f.mu.Lock()
			f.files[req.GetPath()] = req.GetContent()
			f.mu.Unlock()
			_ = f.stream.Send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_FileWriteResponse{FileWriteResponse: &agentv1.FileWriteResponse{
				RequestId:    req.GetRequestId(),
				BytesWritten: int64(len(req.GetContent())),
			}}})
		case *agentv1.ServerMessage_Cancel:
			f.mu.Lock()
			f.cancels = append(f.cancels, payload.Cancel.GetRequestId())
			f.mu.Unlock()
		case *agentv1.ServerMessage_CertificateRenewal:
			f.mu.Lock()
			f.renewals = append(f.renewals, payload.CertificateRenewal)
			f.mu.Unlock()
		case *agentv1.ServerMessage_Revoke:
			f.mu.Lock()
			f.revocations = append(f.revocations, payload.Revoke.GetReason())
			f.mu.Unlock()
			return
		case *agentv1.ServerMessage_HeartbeatAck:
			// ignore
		}
	}
}

func (f *fakeAgent) setErr(err error) {
	f.mu.Lock()
	f.streamErr = err
	f.mu.Unlock()
}

func (f *fakeAgent) stop() {
	f.cancel()
	select {
	case <-f.done:
	case <-time.After(2 * time.Second):
	}
}

func (f *fakeAgent) error() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.streamErr
}

func (f *fakeAgent) hello() *agentv1.ServerHello {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.helloAck
}

func (f *fakeAgent) execCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.execRequests)
}

func (f *fakeAgent) cancelCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.cancels)
}

func (f *fakeAgent) renewalCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.renewals)
}

func (f *fakeAgent) revocationReasons() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.revocations...)
}

func (f *fakeAgent) file(path string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.files[path]
}

func testHello(hostID, version string) *agentv1.ClientHello {
	return &agentv1.ClientHello{
		HostId:           hostID,
		AgentVersion:     version,
		Capabilities:     []string{"exec", "file_read", "file_write"},
		WireguardAddress: "10.99.0.2",
		Platform:         "linux/amd64",
	}
}

func TestServerRegistersAndUnregistersSession(t *testing.T) {
	env := newTestEnv(t, nil)
	fake := startFakeAgent(t, env, testHello("node-a", "1.0.0"), nil)

	eventually(t, "session registration", func() bool {
		_, ok := env.server.Registry().Get("node-a")
		return ok
	})
	session, _ := env.server.Registry().Get("node-a")
	info := session.Info()
	if info.HostID != "node-a" || info.AgentVersion != "1.0.0" || info.WireGuardAddress != "10.99.0.2" {
		t.Errorf("unexpected session info: %+v", info)
	}
	if info.RemoteAddr == "" || info.CertificateSerial == "" || info.CertificateNotAfter.IsZero() {
		t.Errorf("expected peer address and certificate details: %+v", info)
	}
	// The fake's receive loop stores the ServerHello asynchronously.
	eventually(t, "ServerHello delivery", func() bool { return fake.hello() != nil })
	if ack := fake.hello(); ack.GetHostId() != "node-a" || ack.GetMaxInflightRequests() == 0 {
		t.Fatalf("unexpected ServerHello: %+v", ack)
	}

	fake.stop()
	eventually(t, "session removal", func() bool {
		_, ok := env.server.Registry().Get("node-a")
		return !ok
	})
}

func TestServerRunCommand(t *testing.T) {
	env := newTestEnv(t, nil)
	fake := startFakeAgent(t, env, testHello("node-a", "1.0.0"), func(command string, _ int32) (string, int32, string) {
		switch command {
		case "exit-3":
			return "partial output", 3, ""
		case "agent-error":
			return "", 1, "permission denied"
		default:
			return "out:" + command, 0, ""
		}
	})
	eventually(t, "session registration", func() bool { _, ok := env.server.Registry().Get("node-a"); return ok })
	session, _ := env.server.Registry().Get("node-a")

	ctx := context.Background()
	out, err := session.RunCommand(ctx, "uname -a")
	if err != nil || out != "out:uname -a" {
		t.Fatalf("RunCommand = %q, %v", out, err)
	}
	if _, err := session.RunCommand(ctx, "exit-3"); err == nil || !strings.Contains(err.Error(), "exit code 3") || !strings.Contains(err.Error(), "partial output") {
		t.Fatalf("exit code error = %v", err)
	}
	if _, err := session.RunCommand(ctx, "agent-error"); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("agent error = %v", err)
	}
	if _, err := session.RunCommand(ctx, ""); err == nil {
		t.Fatal("expected an error for an empty command")
	}
	if fake.execCount() != 3 {
		t.Errorf("agent saw %d exec requests, want 3", fake.execCount())
	}
}

func TestServerFileReadWrite(t *testing.T) {
	env := newTestEnv(t, nil)
	startFakeAgent(t, env, testHello("node-a", "1.0.0"), nil)
	eventually(t, "session registration", func() bool { _, ok := env.server.Registry().Get("node-a"); return ok })
	session, _ := env.server.Registry().Get("node-a")
	ctx := context.Background()

	written, err := session.WriteFile(ctx, "/tmp/atc-test", []byte("hello agent"), 0o600, false)
	if err != nil || written != int64(len("hello agent")) {
		t.Fatalf("WriteFile = %d, %v", written, err)
	}
	content, err := session.ReadFile(ctx, "/tmp/atc-test", 0)
	if err != nil || string(content) != "hello agent" {
		t.Fatalf("ReadFile = %q, %v", content, err)
	}
	if _, err := session.ReadFile(ctx, "/missing", 0); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("missing file error = %v", err)
	}
	if _, err := session.WriteFile(ctx, "", nil, 0, false); err == nil {
		t.Fatal("expected an error for an empty path")
	}
}

func TestServerConnectRequiresClientCertificate(t *testing.T) {
	env := newTestEnv(t, nil)
	conn := env.dial(t, env.serverOnlyTLS(t))

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	stream, err := agentv1.NewAgentServiceClient(conn).Connect(ctx)
	if err == nil {
		err = stream.Send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_Hello{Hello: testHello("node-a", "1")}})
	}
	if err == nil {
		_, err = stream.Recv()
	}
	// The exact client-visible error varies (Unauthenticated status or EOF when
	// the server closes the stream first); success is the only wrong outcome.
	if err == nil {
		t.Fatalf("expected Connect without a client certificate to fail")
	}
	if _, ok := env.server.Registry().Get("node-a"); ok {
		t.Fatal("a certificate-less connection must not register a session")
	}
}

func TestServerRejectsRevokedCertificate(t *testing.T) {
	env := newTestEnv(t, nil)
	ctx := context.Background()

	issued, err := env.ca.Issue(ctx, agent.IssueRequest{HostID: "node-revoked", Kind: agent.CertificateClient})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if _, err := env.server.RevokeHost(ctx, "node-revoked", "test revocation"); err != nil {
		t.Fatalf("RevokeHost: %v", err)
	}

	cert, err := tls.X509KeyPair(issued.CertificatePEM, issued.PrivateKeyPEM)
	if err != nil {
		t.Fatalf("X509KeyPair: %v", err)
	}
	tlsCfg := &tls.Config{Certificates: []tls.Certificate{cert}, RootCAs: env.caPool(t), ServerName: env.serverName, MinVersion: tls.VersionTLS12}
	conn := env.dial(t, tlsCfg)

	dialCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	stream, err := agentv1.NewAgentServiceClient(conn).Connect(dialCtx)
	if err == nil {
		err = stream.Send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_Hello{Hello: testHello("node-revoked", "1")}})
	}
	if err == nil {
		_, err = stream.Recv()
	}
	// The TLS layer rejects the revoked certificate during the handshake. The
	// client only sees a generic transport/handshake error (wording varies:
	// "bad certificate", "closed pipe", ...), so the CA state is the
	// authoritative check and a successful RPC would be the real failure.
	if err == nil {
		t.Fatalf("expected the revoked certificate to be rejected, got no error")
	}
	if revoked, revErr := env.ca.IsRevoked(ctx, agent.SerialString(issued.Certificate)); revErr != nil || !revoked {
		t.Fatalf("CA reports revoked=%v, err=%v; want true", revoked, revErr)
	}

	// The same server accepts an unrevoked identity, proving the failure was
	// revocation and not a broken listener.
	okConn := env.dial(t, env.clientTLS(t, "node-ok"))
	fake := startFakeAgentOnConn(t, okConn, testHello("node-ok", "1"), nil)
	eventually(t, "unrevoked session", func() bool { _, live := env.server.Registry().Get("node-ok"); return live })
	fake.stop()
}

func TestServerEnrollThenConnect(t *testing.T) {
	env := newTestEnv(t, nil)
	ctx := context.Background()

	token, _, err := env.server.Enrollment().Create(ctx, "node-enroll", time.Minute)
	if err != nil {
		t.Fatalf("Create enrollment token: %v", err)
	}

	// First contact: server-authenticated TLS only.
	conn := env.dial(t, env.serverOnlyTLS(t))
	client := agentv1.NewAgentServiceClient(conn)

	if _, err := client.Enroll(ctx, &agentv1.EnrollRequest{HostId: "node-enroll", EnrollmentToken: "wrong"}); err == nil {
		t.Fatal("expected an error for a wrong token")
	}
	if _, err := client.Enroll(ctx, &agentv1.EnrollRequest{HostId: "node-other", EnrollmentToken: token}); err == nil || !strings.Contains(err.Error(), "does not belong") {
		t.Fatalf("expected a host mismatch error, got %v", err)
	}
	// The mismatched attempt consumed the token: a second use must fail.
	if _, err := client.Enroll(ctx, &agentv1.EnrollRequest{HostId: "node-enroll", EnrollmentToken: token}); err == nil {
		t.Fatal("expected the consumed token to be rejected")
	}

	token, _, err = env.server.Enrollment().Create(ctx, "node-enroll", time.Minute)
	if err != nil {
		t.Fatalf("Create enrollment token: %v", err)
	}
	resp, err := client.Enroll(ctx, &agentv1.EnrollRequest{HostId: "node-enroll", EnrollmentToken: token})
	if err != nil {
		t.Fatalf("Enroll: %v", err)
	}
	if len(resp.GetCertificatePem()) == 0 || len(resp.GetPrivateKeyPem()) == 0 || len(resp.GetCaCertificatePem()) == 0 {
		t.Fatal("Enroll returned an incomplete certificate bundle")
	}
	if resp.GetNotAfterUnix() <= time.Now().Unix() {
		t.Fatalf("certificate already expired: %d", resp.GetNotAfterUnix())
	}
	if _, err := client.Enroll(ctx, &agentv1.EnrollRequest{HostId: "node-enroll", EnrollmentToken: token}); err == nil {
		t.Fatal("expected the token to be single use")
	}

	// Second contact: mTLS with the enrolled identity.
	cert, err := tls.X509KeyPair(resp.GetCertificatePem(), resp.GetPrivateKeyPem())
	if err != nil {
		t.Fatalf("load enrolled certificate: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(resp.GetCaCertificatePem()) {
		t.Fatal("invalid CA bundle in EnrollResponse")
	}
	mTLS := &tls.Config{Certificates: []tls.Certificate{cert}, RootCAs: pool, ServerName: env.serverName, MinVersion: tls.VersionTLS12}
	enrolledConn := env.dial(t, mTLS)
	startFakeAgentOnConn(t, enrolledConn, testHello("node-enroll", "2.0.0"), nil)
	eventually(t, "enrolled session", func() bool { _, ok := env.server.Registry().Get("node-enroll"); return ok })
}

func TestServerRejectsMismatchedHelloHost(t *testing.T) {
	env := newTestEnv(t, nil)
	// The certificate proves node-a while the hello claims node-b.
	conn := env.dial(t, env.clientTLS(t, "node-a"))
	fake := startFakeAgentOnConn(t, conn, testHello("node-b", "1"), nil)

	eventually(t, "stream failure", func() bool { return fake.error() != nil })
	if err := fake.error(); !strings.Contains(err.Error(), "does not match certificate identity") {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := env.server.Registry().Get("node-b"); ok {
		t.Fatal("a mismatched hello must not register a session")
	}
}

func TestServerRejectsFirstMessageThatIsNotHello(t *testing.T) {
	env := newTestEnv(t, nil)
	conn := env.dial(t, env.clientTLS(t, "node-a"))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	stream, err := agentv1.NewAgentServiceClient(conn).Connect(ctx)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if err := stream.Send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_Heartbeat{Heartbeat: &agentv1.Heartbeat{SentUnix: 1}}}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if _, err := stream.Recv(); err == nil || !strings.Contains(err.Error(), "ClientHello") {
		t.Fatalf("expected a ClientHello error, got %v", err)
	}
}

func TestServerSupersedesPreviousSession(t *testing.T) {
	env := newTestEnv(t, nil)
	first := startFakeAgent(t, env, testHello("node-a", "v1"), nil)
	eventually(t, "first session", func() bool { _, ok := env.server.Registry().Get("node-a"); return ok })

	second := startFakeAgent(t, env, testHello("node-a", "v2"), nil)
	eventually(t, "second session", func() bool {
		s, ok := env.server.Registry().Get("node-a")
		return ok && s.Info().AgentVersion == "v2"
	})
	eventually(t, "first session revocation", func() bool { return len(first.revocationReasons()) > 0 })
	if reasons := first.revocationReasons(); !strings.Contains(reasons[0], "superseded") {
		t.Errorf("unexpected revoke reason: %v", reasons)
	}
	if len(second.revocationReasons()) != 0 {
		t.Errorf("the new session must not be revoked: %v", second.revocationReasons())
	}
}

func TestServerRevokeHostClosesSession(t *testing.T) {
	env := newTestEnv(t, nil)
	fake := startFakeAgent(t, env, testHello("node-a", "v1"), nil)
	eventually(t, "session", func() bool { _, ok := env.server.Registry().Get("node-a"); return ok })

	count, err := env.server.RevokeHost(context.Background(), "node-a", "compromised")
	if err != nil {
		t.Fatalf("RevokeHost: %v", err)
	}
	if count < 1 {
		t.Errorf("RevokeHost revoked %d certificates, want at least 1", count)
	}
	eventually(t, "session revocation", func() bool { return len(fake.revocationReasons()) > 0 })
	eventually(t, "session removal", func() bool { _, ok := env.server.Registry().Get("node-a"); return !ok })
}

func TestServerRateLimit(t *testing.T) {
	env := newTestEnv(t, func(c *agent.Config) { c.RequestsPerMinute = 2 })
	startFakeAgent(t, env, testHello("node-a", "v1"), nil)
	eventually(t, "session", func() bool { _, ok := env.server.Registry().Get("node-a"); return ok })
	session, _ := env.server.Registry().Get("node-a")

	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if _, err := session.RunCommand(ctx, fmt.Sprintf("cmd-%d", i)); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	if _, err := session.RunCommand(ctx, "cmd-over"); !errors.Is(err, agent.ErrRateLimited) {
		t.Fatalf("third request = %v, want ErrRateLimited", err)
	}
}

func TestServerMaxInflight(t *testing.T) {
	release := make(chan struct{})
	env := newTestEnv(t, func(c *agent.Config) {
		c.MaxInflight = 1
		c.RequestsPerMinute = 100
	})
	startFakeAgent(t, env, testHello("node-a", "v1"), func(string, int32) (string, int32, string) {
		<-release
		return "done", 0, ""
	})
	eventually(t, "session", func() bool { _, ok := env.server.Registry().Get("node-a"); return ok })
	session, _ := env.server.Registry().Get("node-a")

	firstDone := make(chan error, 1)
	go func() {
		_, err := session.RunCommand(context.Background(), "slow")
		firstDone <- err
	}()
	// Wait until the request reached the agent (slot held).
	eventually(t, "first request dispatch", func() bool {
		s := session.Info()
		return s.Pending == 1
	})
	if _, err := session.RunCommand(context.Background(), "second"); !errors.Is(err, agent.ErrTooManyInflight) {
		t.Fatalf("second request = %v, want ErrTooManyInflight", err)
	}
	close(release)
	if err := <-firstDone; err != nil {
		t.Fatalf("first request: %v", err)
	}
}

func TestServerRunCommandContextCancellation(t *testing.T) {
	env := newTestEnv(t, nil)
	block := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(block) }) }
	t.Cleanup(unblock)
	fake := startFakeAgent(t, env, testHello("node-a", "v1"), func(string, int32) (string, int32, string) {
		<-block
		return "", 0, ""
	})
	eventually(t, "session", func() bool { _, ok := env.server.Registry().Get("node-a"); return ok })
	session, _ := env.server.Registry().Get("node-a")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := session.RunCommand(ctx, "sleep forever")
		done <- err
	}()
	eventually(t, "request dispatch", func() bool { return session.Info().Pending == 1 })
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("RunCommand after cancel = %v, want context.Canceled", err)
	}
	// The fake only reads the CancelRequest after its exec handler returns,
	// exactly like a real single-threaded agent loop draining its stream.
	unblock()
	eventually(t, "cancel delivery", func() bool { return fake.cancelCount() == 1 })
}

func TestServerCertificateRenewal(t *testing.T) {
	env := newTestEnv(t, func(c *agent.Config) {
		c.CertificateTTL = time.Minute
		c.RenewalLead = 59*time.Second + 500*time.Millisecond
	})
	fake := startFakeAgent(t, env, testHello("node-a", "v1"), nil)
	eventually(t, "session", func() bool { _, ok := env.server.Registry().Get("node-a"); return ok })

	eventually(t, "certificate renewal", func() bool { return fake.renewalCount() == 1 })
	fake.mu.Lock()
	renewal := fake.renewals[0]
	fake.mu.Unlock()
	if len(renewal.GetCertificatePem()) == 0 || len(renewal.GetPrivateKeyPem()) == 0 {
		t.Fatal("renewal did not carry a certificate and key")
	}
	if renewal.GetNotAfterUnix() <= time.Now().Unix() {
		t.Fatalf("renewed certificate already expired: %d", renewal.GetNotAfterUnix())
	}
}

func TestServerAuditTrail(t *testing.T) {
	env := newTestEnv(t, nil)
	startFakeAgent(t, env, testHello("node-a", "v1"), nil)
	eventually(t, "session", func() bool { _, ok := env.server.Registry().Get("node-a"); return ok })
	session, _ := env.server.Registry().Get("node-a")
	if _, err := session.RunCommand(context.Background(), "uptime"); err != nil {
		t.Fatalf("RunCommand: %v", err)
	}

	path := filepath.Join(env.dir, "audit.jsonl")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	var events []agent.AuditEvent
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var ev agent.AuditEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("parse audit line %q: %v", line, err)
		}
		events = append(events, ev)
	}
	var sawOpen, sawExec bool
	for _, ev := range events {
		if ev.Event == agent.AuditSessionOpened && ev.HostID == "node-a" {
			sawOpen = true
		}
		if ev.Event == agent.AuditExec && ev.HostID == "node-a" && strings.Contains(ev.Detail, "uptime") && ev.Outcome == "ok" {
			sawExec = true
		}
	}
	if !sawOpen || !sawExec {
		t.Errorf("audit trail missing events: open=%v exec=%v (events: %+v)", sawOpen, sawExec, events)
	}
}

func TestServerStopClosesSessions(t *testing.T) {
	env := newTestEnv(t, nil)
	fake := startFakeAgent(t, env, testHello("node-a", "v1"), nil)
	eventually(t, "session", func() bool { _, ok := env.server.Registry().Get("node-a"); return ok })

	env.server.Stop()
	env.server.Stop() // idempotent

	// The authoritative effects: the registry is emptied and the agent stream
	// is torn down. The RevokeNotice is best effort by design (the CA state is
	// what rejects a revoked identity on reconnect), so it is not asserted
	// here; TestServerRevokeHostClosesSession covers its delivery.
	if sessions := env.server.Registry().List(); len(sessions) != 0 {
		t.Fatalf("sessions still registered after Stop: %+v", sessions)
	}
	eventually(t, "agent stream teardown", func() bool {
		select {
		case <-fake.done:
			return true
		default:
			return false
		}
	})
	if err := env.server.Start(); err == nil {
		t.Error("expected Start after Stop to fail")
	}
}

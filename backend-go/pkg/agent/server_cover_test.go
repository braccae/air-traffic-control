package agent_test

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"air-traffic-control/backend/pkg/agent"
	agentv1 "air-traffic-control/backend/pkg/agent/proto/agentv1"
)

// coverConfig is a valid configuration rooted in a fresh temp directory,
// with optional fields left at zero so WithDefaults is exercised.
func coverConfig(t *testing.T) agent.Config {
	t.Helper()
	dir := t.TempDir()
	return agent.Config{
		Listen:             "127.0.0.1:0",
		CADir:              filepath.Join(dir, "ca"),
		AuditLogPath:       filepath.Join(dir, "audit.jsonl"),
		ServerName:         "atc-agent",
		CertificateTTL:     time.Minute,
		EnrollmentTokenTTL: time.Minute,
	}
}

func newCoverServer(t *testing.T, mutate func(*agent.Config)) (*agent.Server, agent.Config) {
	t.Helper()
	cfg := coverConfig(t)
	if mutate != nil {
		mutate(&cfg)
	}
	srv, err := agent.NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(srv.Stop)
	return srv, cfg
}

// assertGRPCError requires the exact status code and an optional substring.
func assertGRPCError(t *testing.T, err error, want codes.Code, contains string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected a gRPC error with code %s, got nil", want)
	}
	if got := status.Code(err); got != want {
		t.Fatalf("status code = %s (%v), want %s", got, err, want)
	}
	if contains != "" && !strings.Contains(err.Error(), contains) {
		t.Fatalf("error %q does not contain %q", err, contains)
	}
}

// lockedBuffer collects log output written from server goroutines.
type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func captureLog(t *testing.T) *lockedBuffer {
	t.Helper()
	buf := &lockedBuffer{}
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return buf
}

func TestNewServerValidationAndOpenFailures(t *testing.T) {
	t.Run("invalid config", func(t *testing.T) {
		cfg := coverConfig(t)
		cfg.Listen = ""
		_, err := agent.NewServer(cfg)
		if err == nil || !strings.Contains(err.Error(), "listen address is required") {
			t.Fatalf("NewServer with an empty Listen = %v, want the validation error", err)
		}
	})

	t.Run("CA dir is a regular file", func(t *testing.T) {
		cfg := coverConfig(t)
		file := filepath.Join(t.TempDir(), "ca-file")
		if err := os.WriteFile(file, []byte("not a directory"), 0o600); err != nil {
			t.Fatalf("write CA file: %v", err)
		}
		cfg.CADir = file
		_, err := agent.NewServer(cfg)
		if err == nil || !strings.Contains(err.Error(), "create CA directory") {
			t.Fatalf("NewServer with a CADir file = %v, want the mkdir error", err)
		}
	})

	t.Run("enrollment path is a directory", func(t *testing.T) {
		cfg := coverConfig(t)
		if err := os.MkdirAll(filepath.Join(cfg.CADir, "enrollment.json"), 0o700); err != nil {
			t.Fatalf("create enrollment directory: %v", err)
		}
		_, err := agent.NewServer(cfg)
		if err == nil || !strings.Contains(err.Error(), "enrollment.json") || !strings.Contains(err.Error(), "is a directory") {
			t.Fatalf("NewServer with an enrollment directory = %v, want a read error", err)
		}
	})

	t.Run("audit path is a directory", func(t *testing.T) {
		cfg := coverConfig(t)
		cfg.AuditLogPath = t.TempDir()
		_, err := agent.NewServer(cfg)
		if err == nil || !strings.Contains(err.Error(), "open audit log") {
			t.Fatalf("NewServer with an audit directory = %v, want the open error", err)
		}
	})

	t.Run("server certificate cannot be issued", func(t *testing.T) {
		cfg := coverConfig(t)
		first, err := agent.NewServer(cfg)
		if err != nil {
			t.Fatalf("seed NewServer: %v", err)
		}
		first.Stop()
		// The CA files exist now; a read-only CA directory makes the server
		// certificate issue (which persists the serial) fail.
		if err := os.Chmod(cfg.CADir, 0o500); err != nil {
			t.Fatalf("chmod CA dir: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(cfg.CADir, 0o700) })

		_, err = agent.NewServer(cfg)
		if err == nil || !strings.Contains(err.Error(), "issue server certificate") || !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("NewServer with a read-only CA = %v, want the issue error", err)
		}
	})
}

func TestServerLifecycleAndAddress(t *testing.T) {
	cfg := coverConfig(t)
	srv, err := agent.NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(srv.Stop)

	if addr := srv.Addr(); addr != nil {
		t.Fatalf("Addr before Start = %v, want nil", addr)
	}
	effective := srv.Config()
	if effective.Listen != cfg.Listen || effective.ServerName != cfg.ServerName {
		t.Fatalf("Config() = %+v, want the configured listen address and server name", effective)
	}
	if effective.HandshakeTimeout != agent.DefaultHandshakeTimeout {
		t.Fatalf("HandshakeTimeout = %s, want the default %s", effective.HandshakeTimeout, agent.DefaultHandshakeTimeout)
	}
	audit, ok := srv.Audit().(*agent.JSONLAuditLog)
	if !ok {
		t.Fatalf("Audit() = %T, want *agent.JSONLAuditLog", srv.Audit())
	}
	if audit.Path() != cfg.AuditLogPath {
		t.Fatalf("audit path = %q, want %q", audit.Path(), cfg.AuditLogPath)
	}

	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	addr := srv.Addr()
	if addr == nil {
		t.Fatal("Addr after Start = nil")
	}
	if _, ok := addr.(*net.TCPAddr); !ok {
		t.Fatalf("Addr = %T, want *net.TCPAddr", addr)
	}

	if err := srv.Start(); err == nil || !strings.Contains(err.Error(), "already listening") {
		t.Fatalf("second Start = %v, want already listening", err)
	}
	if err := srv.ServeListener(bufconn.Listen(bufSize)); err == nil || !strings.Contains(err.Error(), "already listening") {
		t.Fatalf("ServeListener after Start = %v, want already listening", err)
	}

	srv.Stop()
	if err := srv.Start(); err == nil || !strings.Contains(err.Error(), "server is stopped") {
		t.Fatalf("Start after Stop = %v, want server is stopped", err)
	}
	if err := srv.ServeListener(bufconn.Listen(bufSize)); err == nil || !strings.Contains(err.Error(), "server is stopped") {
		t.Fatalf("ServeListener after Stop = %v, want server is stopped", err)
	}
}

func TestServerStartReportsListenError(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("occupy a port: %v", err)
	}
	defer func() { _ = taken.Close() }()

	srv, _ := newCoverServer(t, func(c *agent.Config) { c.Listen = taken.Addr().String() })
	err = srv.Start()
	if err == nil || !strings.Contains(err.Error(), "listen on") || !strings.Contains(err.Error(), "address already in use") {
		t.Fatalf("Start on a taken port = %v, want an address-in-use error", err)
	}
}

func TestServerLogsUnexpectedServeError(t *testing.T) {
	srv, _ := newCoverServer(t, nil)
	logs := captureLog(t)
	lis := bufconn.Listen(bufSize)
	if err := srv.ServeListener(lis); err != nil {
		t.Fatalf("ServeListener: %v", err)
	}
	// Closing the listener behind Serve is a non-ErrServerStopped error that
	// must be logged, not swallowed.
	if err := lis.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	eventually(t, "serve error log", func() bool {
		return strings.Contains(logs.String(), "gRPC server stopped with error")
	})
}

func TestServerEnrollFailureStatuses(t *testing.T) {
	env := newTestEnv(t, nil)
	ctx := context.Background()
	client := agentv1.NewAgentServiceClient(env.dial(t, env.serverOnlyTLS(t)))
	caDir := filepath.Join(env.dir, "ca")

	_, err := client.Enroll(ctx, &agentv1.EnrollRequest{EnrollmentToken: "token"})
	assertGRPCError(t, err, codes.InvalidArgument, "host_id is required")

	_, err = client.Enroll(ctx, &agentv1.EnrollRequest{HostId: "node-a", EnrollmentToken: "unknown"})
	assertGRPCError(t, err, codes.Unauthenticated, "")

	token, _, err := env.server.Enrollment().Create(ctx, "node-a", time.Minute)
	if err != nil {
		t.Fatalf("create enrollment token: %v", err)
	}
	_, err = client.Enroll(ctx, &agentv1.EnrollRequest{HostId: "node-b", EnrollmentToken: token})
	assertGRPCError(t, err, codes.PermissionDenied, "does not belong")

	// The token cannot be persisted: the store save fails before the CA runs.
	token, _, err = env.server.Enrollment().Create(ctx, "node-a", time.Minute)
	if err != nil {
		t.Fatalf("create enrollment token: %v", err)
	}
	if err := os.Chmod(caDir, 0o500); err != nil {
		t.Fatalf("chmod CA dir: %v", err)
	}
	_, err = client.Enroll(ctx, &agentv1.EnrollRequest{HostId: "node-a", EnrollmentToken: token})
	if restoreErr := os.Chmod(caDir, 0o700); restoreErr != nil {
		t.Fatalf("restore CA dir: %v", restoreErr)
	}
	assertGRPCError(t, err, codes.Internal, "permission denied")

	// The token is consumed but the CA cannot persist the issued serial: the
	// state path is a directory, so the atomic rename fails.
	token, _, err = env.server.Enrollment().Create(ctx, "node-a", time.Minute)
	if err != nil {
		t.Fatalf("create enrollment token: %v", err)
	}
	statePath := filepath.Join(caDir, "ca-state.json")
	if err := os.Remove(statePath); err != nil {
		t.Fatalf("remove CA state: %v", err)
	}
	if err := os.Mkdir(statePath, 0o700); err != nil {
		t.Fatalf("replace CA state with a directory: %v", err)
	}
	_, err = client.Enroll(ctx, &agentv1.EnrollRequest{HostId: "node-a", EnrollmentToken: token})
	assertGRPCError(t, err, codes.Internal, "rename")
}

// openConnect opens a Connect stream with a real CA-issued certificate.
func openConnect(t *testing.T, env *testEnv, hostID string) agentv1.AgentService_ConnectClient {
	t.Helper()
	conn := env.dial(t, env.clientTLS(t, hostID))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	stream, err := agentv1.NewAgentServiceClient(conn).Connect(ctx)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	return stream
}

// connectWithHello completes the hello exchange and returns the live stream.
func connectWithHello(t *testing.T, env *testEnv, hostID string) agentv1.AgentService_ConnectClient {
	t.Helper()
	stream := openConnect(t, env, hostID)
	if err := stream.Send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_Hello{Hello: testHello(hostID, "cover")}}); err != nil {
		t.Fatalf("send hello: %v", err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatalf("receive ServerHello: %v", err)
	}
	return stream
}

func TestServerConnectHandshakeFailures(t *testing.T) {
	t.Run("handshake timeout", func(t *testing.T) {
		env := newTestEnv(t, func(c *agent.Config) { c.HandshakeTimeout = 10 * time.Millisecond })
		stream := openConnect(t, env, "node-a")
		_, err := stream.Recv()
		assertGRPCError(t, err, codes.InvalidArgument, "timed out after 10ms")
		if _, ok := env.server.Registry().Get("node-a"); ok {
			t.Fatal("a timed-out handshake must not register a session")
		}
	})

	t.Run("stream closed before hello", func(t *testing.T) {
		env := newTestEnv(t, nil)
		stream := openConnect(t, env, "node-a")
		if err := stream.CloseSend(); err != nil {
			t.Fatalf("CloseSend: %v", err)
		}
		_, err := stream.Recv()
		assertGRPCError(t, err, codes.InvalidArgument, "agent handshake: EOF")
	})

	t.Run("context cancelled during handshake", func(t *testing.T) {
		env := newTestEnv(t, nil) // 10s handshake timeout, so only cancellation can end it
		conn := env.dial(t, env.clientTLS(t, "node-a"))
		ctx, cancel := context.WithCancel(context.Background())
		stream, err := agentv1.NewAgentServiceClient(conn).Connect(ctx)
		if err != nil {
			t.Fatalf("Connect: %v", err)
		}
		cancel()
		if _, err := stream.Recv(); err == nil {
			t.Fatal("expected the cancelled handshake to end")
		}
		if _, ok := env.server.Registry().Get("node-a"); ok {
			t.Fatal("a cancelled handshake must not register a session")
		}
	})
}

func TestServerConnectHeartbeat(t *testing.T) {
	env := newTestEnv(t, nil)
	stream := connectWithHello(t, env, "node-a")
	eventually(t, "session", func() bool { _, ok := env.server.Registry().Get("node-a"); return ok })
	session, _ := env.server.Registry().Get("node-a")
	before := session.Info().LastHeartbeat

	if err := stream.Send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_Heartbeat{Heartbeat: &agentv1.Heartbeat{SentUnix: time.Now().Unix()}}}); err != nil {
		t.Fatalf("send heartbeat: %v", err)
	}
	ack, err := stream.Recv()
	if err != nil {
		t.Fatalf("receive heartbeat ack: %v", err)
	}
	if ack.GetHeartbeatAck() == nil {
		t.Fatalf("reply payload = %T, want HeartbeatAck", ack.GetPayload())
	}
	if ack.GetHeartbeatAck().GetServerUnix() <= 0 {
		t.Fatalf("HeartbeatAck.ServerUnix = %d, want a real timestamp", ack.GetHeartbeatAck().GetServerUnix())
	}
	eventually(t, "heartbeat timestamp", func() bool { return session.Info().LastHeartbeat.After(before) })
}

func TestServerConnectRejectsUnsupportedPayload(t *testing.T) {
	env := newTestEnv(t, nil)
	stream := connectWithHello(t, env, "node-a")
	// A second ClientHello is not a legal post-handshake message.
	if err := stream.Send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_Hello{Hello: testHello("node-a", "again")}}); err != nil {
		t.Fatalf("send second hello: %v", err)
	}
	_, err := stream.Recv()
	assertGRPCError(t, err, codes.InvalidArgument, "unsupported agent message payload")
}

func TestServerConnectCleanEOF(t *testing.T) {
	env := newTestEnv(t, nil)
	stream := connectWithHello(t, env, "node-a")
	eventually(t, "session", func() bool { _, ok := env.server.Registry().Get("node-a"); return ok })

	if err := stream.CloseSend(); err != nil {
		t.Fatalf("CloseSend: %v", err)
	}
	if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
		t.Fatalf("Recv after CloseSend = %v, want io.EOF", err)
	}
	eventually(t, "session removal", func() bool { _, ok := env.server.Registry().Get("node-a"); return !ok })
}

func TestServerConnectRejectsCertificateRevokedAfterHandshake(t *testing.T) {
	env := newTestEnv(t, nil)
	ctx := context.Background()
	conn := env.dial(t, env.clientTLS(t, "node-revoked"))
	client := agentv1.NewAgentServiceClient(conn)

	// Force the TLS handshake while the certificate is still valid. Connect
	// then reuses the connection, so peerIdentity must re-check revocation.
	_, err := client.Enroll(ctx, &agentv1.EnrollRequest{EnrollmentToken: "invalid"})
	assertGRPCError(t, err, codes.InvalidArgument, "host_id is required")

	if _, err := env.server.RevokeHost(ctx, "node-revoked", "cover revoked peer"); err != nil {
		t.Fatalf("RevokeHost: %v", err)
	}

	stream, err := client.Connect(ctx)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	// The server rejects the revoked peer as soon as Connect reads the
	// ClientHello, so Send can race the stream teardown and return io.EOF
	// before the status is readable. The rejection always surfaces on Recv.
	_ = stream.Send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_Hello{Hello: testHello("node-revoked", "1")}})
	_, err = stream.Recv()
	assertGRPCError(t, err, codes.Unauthenticated, "certificate revoked")
	if _, ok := env.server.Registry().Get("node-revoked"); ok {
		t.Fatal("a revoked peer must not be registered as a session")
	}
}

func TestServerRevokeHostRejectsEmptyHostID(t *testing.T) {
	srv, _ := newCoverServer(t, nil)
	if _, err := srv.RevokeHost(context.Background(), "", "reason"); err == nil || !strings.Contains(err.Error(), "host ID is required") {
		t.Fatalf("RevokeHost with an empty host = %v, want the CA error", err)
	}
}

func TestServerAuditWriteFailureIsLogged(t *testing.T) {
	env := newTestEnv(t, nil)
	// A closed audit log makes every later event fail: log and drop, never panic.
	if err := env.server.Audit().Close(); err != nil {
		t.Fatalf("close audit log: %v", err)
	}
	logs := captureLog(t)
	client := agentv1.NewAgentServiceClient(env.dial(t, env.serverOnlyTLS(t)))
	_, err := client.Enroll(context.Background(), &agentv1.EnrollRequest{HostId: "node-a", EnrollmentToken: "unknown"})
	assertGRPCError(t, err, codes.Unauthenticated, "")
	eventually(t, "audit failure log", func() bool {
		return strings.Contains(logs.String(), "audit session.rejected for node-a")
	})
}

func TestServerRenewalFailureKeepsSession(t *testing.T) {
	env := newTestEnv(t, func(c *agent.Config) {
		// RenewalLead longer than the certificate lifetime makes the renewal
		// fire immediately instead of waiting for half the lifetime.
		c.RenewalLead = 48 * time.Hour
	})
	// Issue the client certificate before making the CA unwritable.
	tlsCfg := env.clientTLS(t, "node-a")
	conn := env.dial(t, tlsCfg)
	caDir := filepath.Join(env.dir, "ca")
	if err := os.Chmod(caDir, 0o500); err != nil {
		t.Fatalf("chmod CA dir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(caDir, 0o700) })

	logs := captureLog(t)
	fake := startFakeAgentOnConn(t, conn, testHello("node-a", "1"), nil)
	eventually(t, "renewal failure log", func() bool {
		return strings.Contains(logs.String(), "renew certificate for node-a")
	})
	if fake.renewalCount() != 0 {
		t.Fatalf("a failed renewal must not be delivered, got %d", fake.renewalCount())
	}
	if _, ok := env.server.Registry().Get("node-a"); !ok {
		t.Fatal("a failed renewal must not close the session")
	}
}

func TestServerStopTimesOutWithHeldStream(t *testing.T) {
	env := newTestEnv(t, nil)
	conn := env.dial(t, env.clientTLS(t, "node-hold"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := agentv1.NewAgentServiceClient(conn).Connect(ctx)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if err := stream.Send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_Hello{Hello: testHello("node-hold", "1")}}); err != nil {
		t.Fatalf("send hello: %v", err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatalf("receive ServerHello: %v", err)
	}
	eventually(t, "session", func() bool { _, ok := env.server.Registry().Get("node-hold"); return ok })

	// The client never closes the stream, so GracefulStop cannot finish and
	// Stop must force the shutdown after the grace period.
	start := time.Now()
	env.server.Stop()
	elapsed := time.Since(start)
	if elapsed < agent.DefaultShutdownGracePeriod {
		t.Fatalf("Stop returned in %s, want at least the %s grace period", elapsed, agent.DefaultShutdownGracePeriod)
	}
	if _, ok := env.server.Registry().Get("node-hold"); ok {
		t.Fatal("Stop must empty the session registry")
	}
}

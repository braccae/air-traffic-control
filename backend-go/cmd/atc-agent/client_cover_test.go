package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	"air-traffic-control/backend/pkg/agent"
	agentv1 "air-traffic-control/backend/pkg/agent/proto/agentv1"
)

// Documented ceilings in client.go, deliberately left uncovered:
//
//   - client.go:139-140 (send hello error): the hello is the first write on a
//     freshly opened stream, and a real gRPC stream only fails that write if
//     the server has already torn it down. Any server-side close races the
//     send, so no deterministic in-process ordering exists without a seam that
//     injects a failing Send into runSession.

// fakeConnectStream is an in-memory agentv1.AgentService_ConnectClient: Recv
// is scripted and Send records what the client wrote. Shared state is
// mutex-guarded because request goroutines call Send concurrently with the test.
type fakeConnectStream struct {
	ctx     context.Context
	recv    func() (*agentv1.ServerMessage, error)
	mu      sync.Mutex
	sent    []*agentv1.AgentMessage
	sendErr error
}

func (f *fakeConnectStream) Send(msg *agentv1.AgentMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, msg)
	return f.sendErr
}

func (f *fakeConnectStream) Recv() (*agentv1.ServerMessage, error) { return f.recv() }
func (f *fakeConnectStream) Context() context.Context              { return f.ctx }
func (f *fakeConnectStream) Header() (metadata.MD, error)          { return metadata.MD{}, nil }
func (f *fakeConnectStream) Trailer() metadata.MD                  { return metadata.MD{} }
func (f *fakeConnectStream) CloseSend() error                      { return nil }

// SendMsg and RecvMsg complete the grpc.ClientStream half of the interface;
// the code under test only uses the typed Send and Recv.
func (f *fakeConnectStream) SendMsg(m any) error {
	msg, ok := m.(*agentv1.AgentMessage)
	if !ok {
		return fmt.Errorf("fakeConnectStream: unexpected SendMsg(%T)", m)
	}
	return f.Send(msg)
}

func (f *fakeConnectStream) RecvMsg(m any) error {
	msg, err := f.Recv()
	if err != nil {
		return err
	}
	out, ok := m.(*agentv1.ServerMessage)
	if !ok {
		return fmt.Errorf("fakeConnectStream: unexpected RecvMsg(%T)", m)
	}
	proto.Merge(out, msg)
	return nil
}

// scriptedRecv yields msgs in order and then err.
func scriptedRecv(msgs []*agentv1.ServerMessage, err error) func() (*agentv1.ServerMessage, error) {
	var mu sync.Mutex
	next := 0
	return func() (*agentv1.ServerMessage, error) {
		mu.Lock()
		defer mu.Unlock()
		if next < len(msgs) {
			msg := msgs[next]
			next++
			return msg, nil
		}
		return nil, err
	}
}

// newFakeAgentClient builds an agentClient over stream with an initialized
// request registry, exactly as runSession does after the handshake.
func newFakeAgentClient(stream *fakeConnectStream, cfg clientConfig) *agentClient {
	if cfg.Logger == nil {
		cfg.Logger = discardLogger()
	}
	return &agentClient{cfg: cfg, stream: stream, running: map[string]context.CancelFunc{}}
}

func (c *agentClient) runningCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.running)
}

func cancelMessage(requestID string) *agentv1.ServerMessage {
	return &agentv1.ServerMessage{Payload: &agentv1.ServerMessage_Cancel{Cancel: &agentv1.CancelRequest{RequestId: requestID}}}
}

func renewalMessage(certPEM, keyPEM []byte, notAfter time.Time) *agentv1.ServerMessage {
	return &agentv1.ServerMessage{Payload: &agentv1.ServerMessage_CertificateRenewal{CertificateRenewal: &agentv1.CertificateRenewal{
		CertificatePem: certPEM,
		PrivateKeyPem:  keyPEM,
		NotAfterUnix:   notAfter.Unix(),
	}}}
}

func helloMessage(hostID string, heartbeat int32) *agentv1.ServerMessage {
	return &agentv1.ServerMessage{Payload: &agentv1.ServerMessage_Hello{Hello: &agentv1.ServerHello{HostId: hostID, HeartbeatIntervalSeconds: heartbeat}}}
}

func heartbeatAckMessage() *agentv1.ServerMessage {
	return &agentv1.ServerMessage{Payload: &agentv1.ServerMessage_HeartbeatAck{HeartbeatAck: &agentv1.HeartbeatAck{}}}
}

// writeCredentials stores a CA bundle and a client identity in a temp
// directory and returns their resolved paths.
func writeCredentials(t *testing.T, caPEM, certPEM, keyPEM []byte) credentialPaths {
	t.Helper()
	dir := t.TempDir()
	paths := credentialPaths{
		Cert: filepath.Join(dir, certFileName),
		Key:  filepath.Join(dir, keyFileName),
		CA:   filepath.Join(dir, caFileName),
	}
	for path, data := range map[string][]byte{paths.CA: caPEM, paths.Cert: certPEM, paths.Key: keyPEM} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	return paths
}

// TestValidateErrors pins validate's host-id and executor guards.
func TestValidateErrors(t *testing.T) {
	tests := []struct {
		name string
		cfg  clientConfig
		want string
	}{
		{"missing host id", clientConfig{ServerAddress: "127.0.0.1:1", Executor: &Executor{}}, "--host-id"},
		{"missing executor", clientConfig{ServerAddress: "127.0.0.1:1", HostID: "node-a"}, "executor is required"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validate(%s) = %v, want %q", tc.name, err, tc.want)
			}
		})
	}
}

// TestClientCredentialsCertificateLoadError pins the identity load error.
func TestClientCredentialsCertificateLoadError(t *testing.T) {
	issued := issueClientCertificate(t, "node-creds")
	dir := t.TempDir()
	caPath := filepath.Join(dir, caFileName)
	if err := os.WriteFile(caPath, issued.CertificatePEM, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := clientConfig{HostID: "node-creds", ServerName: "atc-agent", Credentials: credentialPaths{
		CA: caPath, Cert: filepath.Join(dir, "missing.crt"), Key: filepath.Join(dir, "missing.key"),
	}}
	if _, err := clientCredentials(cfg); err == nil || !strings.Contains(err.Error(), "load agent certificate") {
		t.Fatalf("clientCredentials(missing identity) = %v, want the load agent certificate error", err)
	}
}

// TestRunSessionDialError pins runSession's dial error return: grpc.NewClient
// rejects a target url.Parse cannot decode (an invalid percent escape).
func TestRunSessionDialError(t *testing.T) {
	issued := issueClientCertificate(t, "node-dial")
	err := runSession(context.Background(), clientConfig{
		ServerAddress: "invalid%zz",
		HostID:        "node-dial",
		ServerName:    "atc-agent",
		Credentials:   writeCredentials(t, issued.CertificatePEM, issued.CertificatePEM, issued.PrivateKeyPEM),
		Executor:      &Executor{Shell: "/bin/sh"},
		Logger:        discardLogger(),
	})
	if err == nil || !strings.Contains(err.Error(), "agent: dial invalid%zz") {
		t.Fatalf("runSession(unparseable target) = %v, want the dial error", err)
	}
}

// TestRunSessionConnectStreamError pins the stream-open error.
func TestRunSessionConnectStreamError(t *testing.T) {
	lis := bufconn.Listen(1 << 20)
	if err := lis.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	issued := issueClientCertificate(t, "node-connect")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := runSession(ctx, clientConfig{
		ServerAddress: "passthrough:///closed-listener",
		HostID:        "node-connect",
		ServerName:    "atc-agent",
		Credentials:   writeCredentials(t, issued.CertificatePEM, issued.CertificatePEM, issued.PrivateKeyPEM),
		Executor:      &Executor{Shell: "/bin/sh"},
		DialContext:   bufconnDialer(lis),
		Logger:        discardLogger(),
	})
	if err == nil || !strings.Contains(err.Error(), "agent: open control stream") {
		t.Fatalf("runSession(closed listener) = %v, want the open control stream error", err)
	}
}

// scriptedAgentService is an AgentService server whose Connect behavior the
// test supplies.
type scriptedAgentService struct {
	agentv1.UnimplementedAgentServiceServer
	connect func(agentv1.AgentService_ConnectServer) error
}

func (s *scriptedAgentService) Connect(stream agentv1.AgentService_ConnectServer) error {
	return s.connect(stream)
}

// newScriptedAgentServer starts an in-process mTLS AgentService on bufconn and
// returns a dialer plus client credentials that trust it.
func newScriptedAgentServer(t *testing.T, connect func(agentv1.AgentService_ConnectServer) error) (func(context.Context, string) (net.Conn, error), credentialPaths) {
	t.Helper()
	ca, err := agent.OpenFileCA(t.TempDir(), time.Hour)
	if err != nil {
		t.Fatalf("OpenFileCA: %v", err)
	}
	serverCert, err := ca.Issue(t.Context(), agent.IssueRequest{Kind: agent.CertificateServer, HostID: "atc-agent"})
	if err != nil {
		t.Fatalf("issue server certificate: %v", err)
	}
	clientCert, err := ca.Issue(t.Context(), agent.IssueRequest{Kind: agent.CertificateClient, HostID: "node-scripted"})
	if err != nil {
		t.Fatalf("issue client certificate: %v", err)
	}
	serverPair, err := tls.X509KeyPair(serverCert.CertificatePEM, serverCert.PrivateKeyPEM)
	if err != nil {
		t.Fatalf("load server key pair: %v", err)
	}
	lis := bufconn.Listen(1 << 20)
	gs := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{serverPair},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    ca.Pool(),
		MinVersion:   tls.VersionTLS12,
	})))
	agentv1.RegisterAgentServiceServer(gs, &scriptedAgentService{connect: connect})
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	return bufconnDialer(lis), writeCredentials(t, ca.TrustBundlePEM(), clientCert.CertificatePEM, clientCert.PrivateKeyPEM)
}

// TestRunSessionHandshakeErrors pins the handshake arms after the hello send:
// a stream ending early, a non-hello reply, a host mismatch and a zero interval.
func TestRunSessionHandshakeErrors(t *testing.T) {
	readHello := func(stream agentv1.AgentService_ConnectServer) error {
		_, err := stream.Recv()
		return err
	}
	tests := []struct {
		name    string
		connect func(agentv1.AgentService_ConnectServer) error
		want    string
	}{
		{
			name: "stream ends before hello",
			connect: func(stream agentv1.AgentService_ConnectServer) error {
				return readHello(stream)
			},
			want: "agent: handshake",
		},
		{
			name: "first reply is not a hello",
			connect: func(stream agentv1.AgentService_ConnectServer) error {
				if err := readHello(stream); err != nil {
					return err
				}
				return stream.Send(heartbeatAckMessage())
			},
			want: "expected ServerHello",
		},
		{
			name: "server acknowledges another host",
			connect: func(stream agentv1.AgentService_ConnectServer) error {
				if err := readHello(stream); err != nil {
					return err
				}
				return stream.Send(helloMessage("node-other", 1))
			},
			want: `server acknowledged host "node-other"`,
		},
		{
			name: "zero heartbeat interval uses the default",
			connect: func(stream agentv1.AgentService_ConnectServer) error {
				if err := readHello(stream); err != nil {
					return err
				}
				if err := stream.Send(helloMessage("node-scripted", 0)); err != nil {
					return err
				}
				return nil // end the stream so serve returns at once
			},
			want: "agent: control stream ended",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dial, paths := newScriptedAgentServer(t, tc.connect)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			err := runSession(ctx, clientConfig{
				ServerAddress: "passthrough:///scripted",
				HostID:        "node-scripted",
				ServerName:    "atc-agent",
				Credentials:   paths,
				Executor:      &Executor{Shell: "/bin/sh"},
				DialContext:   dial,
				Logger:        discardLogger(),
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("runSession = %v, want %q", err, tc.want)
			}
		})
	}
}

// TestServeProtocolArms pins serve's single-message arms: a HeartbeatAck is
// ignored while a second ServerHello and an empty payload are violations.
func TestServeProtocolArms(t *testing.T) {
	tests := []struct {
		name string
		msgs []*agentv1.ServerMessage
		want string
	}{
		{"heartbeat ack then stream end", []*agentv1.ServerMessage{heartbeatAckMessage()}, "control stream ended"},
		{"second server hello", []*agentv1.ServerMessage{helloMessage("node-fake", 1)}, "unexpected second ServerHello"},
		{"empty payload", []*agentv1.ServerMessage{{}}, "unsupported server message"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stream := &fakeConnectStream{ctx: context.Background(), recv: scriptedRecv(tc.msgs, io.EOF)}
			err := newFakeAgentClient(stream, clientConfig{}).serve(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("serve(%s) = %v, want %q", tc.name, err, tc.want)
			}
		})
	}
}

// TestServeReceiveErrorAfterCancel pins serve's silent return after a cancel.
func TestServeReceiveErrorAfterCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stream := &fakeConnectStream{ctx: ctx, recv: scriptedRecv(nil, io.EOF)}
	if err := newFakeAgentClient(stream, clientConfig{}).serve(ctx); err != nil {
		t.Fatalf("serve(cancelled context) = %v, want nil", err)
	}
}

// TestServeCancelStopsRequest pins serve's Cancel arm stopping a request.
func TestServeCancelStopsRequest(t *testing.T) {
	stream := &fakeConnectStream{ctx: context.Background(), recv: scriptedRecv([]*agentv1.ServerMessage{cancelMessage("req-cancel")}, io.EOF)}
	c := newFakeAgentClient(stream, clientConfig{})
	c.dispatch(context.Background(), "req-cancel", func(ctx context.Context) { <-ctx.Done() }, 0)
	if err := c.serve(context.Background()); err == nil || !strings.Contains(err.Error(), "control stream ended") {
		t.Fatalf("serve = %v, want the control stream ended error", err)
	}
	c.waitRequests(time.Second)
	if got := c.runningCount(); got != 0 {
		t.Errorf("%d requests still registered after the cancel, want 0", got)
	}
}

// TestServeCertificateRenewal pins both renewal log arms: unusable PEM is
// reported, a real pair is persisted and logged with its expiry.
func TestServeCertificateRenewal(t *testing.T) {
	issued := issueClientCertificate(t, "node-renew")
	dir := t.TempDir()
	paths := credentialPaths{Cert: filepath.Join(dir, certFileName), Key: filepath.Join(dir, keyFileName)}
	var logs syncBuffer
	notAfter := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	stream := &fakeConnectStream{ctx: context.Background(), recv: scriptedRecv([]*agentv1.ServerMessage{
		renewalMessage([]byte("not a certificate"), []byte("not a key"), notAfter),
		renewalMessage(issued.CertificatePEM, issued.PrivateKeyPEM, notAfter),
	}, io.EOF)}
	c := newFakeAgentClient(stream, clientConfig{Credentials: paths, Logger: log.New(&logs, "", 0)})
	if err := c.serve(context.Background()); err == nil || !strings.Contains(err.Error(), "control stream ended") {
		t.Fatalf("serve = %v, want the control stream ended error", err)
	}
	for _, want := range []string{"persist renewed certificate", "certificate renewed, valid until " + notAfter.Format(time.RFC3339)} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs = %q, want %q", logs.String(), want)
		}
	}
	assertFile(t, paths.Cert, issued.CertificatePEM, 0o644)
	assertFile(t, paths.Key, issued.PrivateKeyPEM, 0o600)
}

// TestTimeoutForPositiveSeconds pins the positive-seconds arm of timeoutFor.
func TestTimeoutForPositiveSeconds(t *testing.T) {
	c := newFakeAgentClient(&fakeConnectStream{ctx: context.Background()}, clientConfig{ExecTimeout: time.Minute})
	if got := c.timeoutFor(3); got != 3*time.Second {
		t.Errorf("timeoutFor(3) = %s, want 3s", got)
	}
	if got := c.timeoutFor(0); got != time.Minute {
		t.Errorf("timeoutFor(0) = %s, want the configured 1m", got)
	}
}

// TestDispatchReplacesExistingRequest pins dispatch's duplicate-id arm: the
// second dispatch cancels the first request.
func TestDispatchReplacesExistingRequest(t *testing.T) {
	oldDone := make(chan struct{})
	release := make(chan struct{})
	c := newFakeAgentClient(&fakeConnectStream{ctx: context.Background()}, clientConfig{})
	c.dispatch(context.Background(), "dup", func(ctx context.Context) { <-ctx.Done(); close(oldDone) }, 0)
	c.dispatch(context.Background(), "dup", func(context.Context) { <-release }, 0)
	select {
	case <-oldDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the first request was not cancelled by the second dispatch")
	}
	close(release)
	c.waitRequests(time.Second)
}

// TestCancelAndCancelAll pins the registry teardown arms: an unknown id is a
// no-op, a registered request is cancelled, and cancelAll stops the rest.
func TestCancelAndCancelAll(t *testing.T) {
	c := newFakeAgentClient(&fakeConnectStream{ctx: context.Background()}, clientConfig{})
	c.cancel("missing")
	c.dispatch(context.Background(), "live", func(ctx context.Context) { <-ctx.Done() }, 0)
	c.cancel("live")
	for _, id := range []string{"a", "b"} {
		c.dispatch(context.Background(), id, func(ctx context.Context) { <-ctx.Done() }, 0)
	}
	c.cancelAll()
	c.waitRequests(time.Second)
	if got := c.runningCount(); got != 0 {
		t.Errorf("%d requests still registered after cancelAll, want 0", got)
	}
}

// TestWaitRequestsTimeout pins waitRequests' bounded wait: a wedged handler is
// logged and abandoned instead of blocking reconnection.
func TestWaitRequestsTimeout(t *testing.T) {
	release := make(chan struct{})
	var logs syncBuffer
	c := newFakeAgentClient(&fakeConnectStream{ctx: context.Background()}, clientConfig{Logger: log.New(&logs, "", 0)})
	c.dispatch(context.Background(), "wedged", func(context.Context) { <-release }, 0)
	c.waitRequests(10 * time.Millisecond)
	if !strings.Contains(logs.String(), "did not stop within 10ms") {
		t.Errorf("logs = %q, want the waitRequests timeout line", logs.String())
	}
	close(release)
	c.waitRequests(time.Second)
}

// TestRecvWithTimeoutTimeout pins recvWithTimeout's timeout arm: a Recv that
// outlives the deadline yields the timeout error.
func TestRecvWithTimeoutTimeout(t *testing.T) {
	release := make(chan struct{})
	stream := &fakeConnectStream{ctx: context.Background(), recv: func() (*agentv1.ServerMessage, error) {
		<-release
		return nil, io.EOF
	}}
	msg, err := recvWithTimeout(stream, 10*time.Millisecond)
	if msg != nil || err == nil || !strings.Contains(err.Error(), "timed out after 10ms") {
		t.Fatalf("recvWithTimeout = %v, %v; want nil and the 10ms timeout error", msg, err)
	}
	close(release) // let the receive goroutine finish
}

// TestHeartbeatLoopStopsOnSendError pins heartbeatLoop's send error return.
func TestHeartbeatLoopStopsOnSendError(t *testing.T) {
	stream := &fakeConnectStream{ctx: context.Background(), sendErr: errors.New("send failed")}
	newFakeAgentClient(stream, clientConfig{}).heartbeatLoop(context.Background(), 10*time.Millisecond)
	if got := len(stream.sent); got != 1 { // heartbeatLoop has returned: no concurrent access
		t.Fatalf("heartbeatLoop sent %d messages, want 1 before stopping", got)
	}
}

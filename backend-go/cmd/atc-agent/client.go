package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"runtime"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	agentv1 "air-traffic-control/backend/pkg/agent/proto/agentv1"
)

// errRevoked ends the reconnect loop: a revoked identity must not come back.
var errRevoked = errors.New("agent identity revoked")

// clientConfig configures one agent runtime.
type clientConfig struct {
	ServerAddress    string
	HostID           string
	ServerName       string
	WireGuardAddress string
	Credentials      credentialPaths
	Executor         *Executor
	// DialContext overrides the gRPC dialer (in-process tests use bufconn).
	DialContext func(ctx context.Context, target string) (net.Conn, error)
	// HandshakeTimeout bounds the ClientHello/ServerHello exchange.
	HandshakeTimeout time.Duration
	// ExecTimeout applies when a request carries no timeout.
	ExecTimeout time.Duration
	// BackoffMin and BackoffMax bound reconnect backoff.
	BackoffMin time.Duration
	BackoffMax time.Duration
	// Logger receives reconnect diagnostics.
	Logger *log.Logger
}

func (c *clientConfig) withDefaults() {
	if c.ServerName == "" {
		c.ServerName = "atc-agent"
	}
	if c.HandshakeTimeout <= 0 {
		c.HandshakeTimeout = 15 * time.Second
	}
	if c.ExecTimeout <= 0 {
		c.ExecTimeout = 60 * time.Second
	}
	if c.BackoffMin <= 0 {
		c.BackoffMin = time.Second
	}
	if c.BackoffMax <= 0 {
		c.BackoffMax = time.Minute
	}
	if c.Logger == nil {
		c.Logger = log.Default()
	}
}

func (c clientConfig) validate() error {
	if c.ServerAddress == "" {
		return fmt.Errorf("agent: --server (or ATC_AGENT_SERVER) is required")
	}
	if c.HostID == "" {
		return fmt.Errorf("agent: --host-id (or ATC_AGENT_HOST_ID) is required")
	}
	if c.Executor == nil {
		return fmt.Errorf("agent: executor is required")
	}
	return nil
}

// clientCredentials builds the mTLS client configuration from the on-disk
// identity.
func clientCredentials(cfg clientConfig) (*tls.Config, error) {
	pool, _, err := loadCA(cfg.Credentials.CA)
	if err != nil {
		return nil, err
	}
	cert, err := loadClientCertificate(cfg.Credentials, cfg.HostID)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		RootCAs:      pool,
		ServerName:   cfg.ServerName,
		MinVersion:   tls.VersionTLS12,
	}, nil
}

// dialAgent opens the gRPC channel to ATC. The channel is lazy; errors surface
// on the first RPC.
func dialAgent(cfg clientConfig, tlsConfig *tls.Config) (*grpc.ClientConn, error) {
	opts := []grpc.DialOption{grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig))}
	if cfg.DialContext != nil {
		opts = append(opts, grpc.WithContextDialer(cfg.DialContext))
	}
	return grpc.NewClient(cfg.ServerAddress, opts...)
}

// runSession connects once and serves requests until the stream ends.
func runSession(ctx context.Context, cfg clientConfig) error {
	cfg.withDefaults()
	tlsConfig, err := clientCredentials(cfg)
	if err != nil {
		return err
	}
	conn, err := dialAgent(cfg, tlsConfig)
	if err != nil {
		return fmt.Errorf("agent: dial %s: %w", cfg.ServerAddress, err)
	}
	defer conn.Close()

	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := agentv1.NewAgentServiceClient(conn).Connect(streamCtx)
	if err != nil {
		return fmt.Errorf("agent: open control stream: %w", err)
	}

	c := &agentClient{cfg: cfg, stream: stream, running: map[string]context.CancelFunc{}}
	capabilities := []string{"exec", "file_read"}
	if cfg.Executor.AllowFileWrite {
		capabilities = append(capabilities, "file_write")
	}
	if err := c.send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_Hello{Hello: &agentv1.ClientHello{
		HostId:           cfg.HostID,
		AgentVersion:     agentVersion,
		Capabilities:     capabilities,
		WireguardAddress: cfg.WireGuardAddress,
		Platform:         runtime.GOOS + "/" + runtime.GOARCH,
	}}}); err != nil {
		return fmt.Errorf("agent: send hello: %w", err)
	}

	ack, err := recvWithTimeout(stream, cfg.HandshakeTimeout)
	if err != nil {
		return fmt.Errorf("agent: handshake: %w", err)
	}
	hello := ack.GetHello()
	if hello == nil {
		return fmt.Errorf("agent: handshake: expected ServerHello, got %T", ack.GetPayload())
	}
	if hello.GetHostId() != "" && hello.GetHostId() != cfg.HostID {
		return fmt.Errorf("agent: handshake: server acknowledged host %q, expected %q", hello.GetHostId(), cfg.HostID)
	}

	heartbeat := time.Duration(hello.GetHeartbeatIntervalSeconds()) * time.Second
	if heartbeat <= 0 {
		heartbeat = 30 * time.Second
	}
	hbCtx, stopHeartbeat := context.WithCancel(streamCtx)
	var hbWG sync.WaitGroup
	hbWG.Add(1)
	go func() {
		defer hbWG.Done()
		c.heartbeatLoop(hbCtx, heartbeat)
	}()
	defer func() {
		stopHeartbeat()
		hbWG.Wait()
	}()

	err = c.serve(streamCtx)
	c.cancelAll()
	c.waitRequests(5 * time.Second)
	return err
}

// agentClient multiplexes server requests over one stream.
type agentClient struct {
	cfg    clientConfig
	stream agentv1.AgentService_ConnectClient

	sendMu sync.Mutex

	mu      sync.Mutex
	running map[string]context.CancelFunc
	wg      sync.WaitGroup

	certMu sync.Mutex
}

func (c *agentClient) send(msg *agentv1.AgentMessage) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	return c.stream.Send(msg)
}

func (c *agentClient) heartbeatLoop(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := c.send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_Heartbeat{Heartbeat: &agentv1.Heartbeat{SentUnix: time.Now().Unix()}}}); err != nil {
				return
			}
		}
	}
}

// serve drains server messages until the stream ends or the identity is
// revoked.
func (c *agentClient) serve(ctx context.Context) error {
	for {
		msg, err := c.stream.Recv()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("agent: control stream ended: %w", err)
		}
		switch payload := msg.GetPayload().(type) {
		case *agentv1.ServerMessage_ExecRequest:
			req := payload.ExecRequest
			c.dispatch(ctx, req.GetRequestId(), func(reqCtx context.Context) {
				resp := c.cfg.Executor.Execute(reqCtx, req.GetCommand())
				resp.RequestId = req.GetRequestId()
				_ = c.send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_ExecResponse{ExecResponse: resp}})
			}, c.timeoutFor(req.GetTimeoutSeconds()))
		case *agentv1.ServerMessage_FileReadRequest:
			req := payload.FileReadRequest
			c.dispatch(ctx, req.GetRequestId(), func(context.Context) {
				resp := c.cfg.Executor.ReadFile(req.GetPath(), req.GetMaxBytes())
				resp.RequestId = req.GetRequestId()
				_ = c.send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_FileReadResponse{FileReadResponse: resp}})
			}, 0)
		case *agentv1.ServerMessage_FileWriteRequest:
			req := payload.FileWriteRequest
			c.dispatch(ctx, req.GetRequestId(), func(context.Context) {
				resp := c.cfg.Executor.WriteFile(req.GetPath(), req.GetContent(), req.GetMode(), req.GetCreateDirs())
				resp.RequestId = req.GetRequestId()
				_ = c.send(&agentv1.AgentMessage{Payload: &agentv1.AgentMessage_FileWriteResponse{FileWriteResponse: resp}})
			}, 0)
		case *agentv1.ServerMessage_Cancel:
			c.cancel(payload.Cancel.GetRequestId())
		case *agentv1.ServerMessage_CertificateRenewal:
			renewal := payload.CertificateRenewal
			if err := c.persistRenewal(renewal.GetCertificatePem(), renewal.GetPrivateKeyPem()); err != nil {
				c.cfg.Logger.Printf("agent: persist renewed certificate: %v", err)
			} else {
				c.cfg.Logger.Printf("agent: certificate renewed, valid until %s", time.Unix(renewal.GetNotAfterUnix(), 0).UTC().Format(time.RFC3339))
			}
		case *agentv1.ServerMessage_Revoke:
			c.cancelAll()
			return fmt.Errorf("%w: %s", errRevoked, payload.Revoke.GetReason())
		case *agentv1.ServerMessage_HeartbeatAck:
			// Liveness only; nothing to do.
		case *agentv1.ServerMessage_Hello:
			// A second hello is a protocol violation.
			return fmt.Errorf("agent: server sent an unexpected second ServerHello")
		default:
			return fmt.Errorf("agent: unsupported server message %T", payload)
		}
	}
}

func (c *agentClient) timeoutFor(seconds int32) time.Duration {
	if seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	return c.cfg.ExecTimeout
}

// dispatch runs one request in the background so a long command never blocks
// cancels or other operations. The request derives from the session context so
// it dies with the stream.
func (c *agentClient) dispatch(parent context.Context, requestID string, fn func(context.Context), timeout time.Duration) {
	base, baseCancel := context.WithCancel(parent)
	ctx := base
	var timeoutCancel context.CancelFunc
	if timeout > 0 {
		ctx, timeoutCancel = context.WithTimeout(base, timeout)
	}
	cancel := func() {
		if timeoutCancel != nil {
			timeoutCancel()
		}
		baseCancel()
	}
	c.mu.Lock()
	if old, exists := c.running[requestID]; exists {
		old()
	}
	c.running[requestID] = cancel
	c.mu.Unlock()

	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		defer func() {
			c.mu.Lock()
			delete(c.running, requestID)
			c.mu.Unlock()
			cancel()
		}()
		fn(ctx)
	}()
}

func (c *agentClient) cancel(requestID string) {
	c.mu.Lock()
	cancel, ok := c.running[requestID]
	c.mu.Unlock()
	if ok {
		cancel()
	}
}

func (c *agentClient) cancelAll() {
	c.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(c.running))
	for _, cancel := range c.running {
		cancels = append(cancels, cancel)
	}
	c.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

// waitRequests waits for in-flight request goroutines, bounded so a wedged
// child cannot block reconnection forever.
func (c *agentClient) waitRequests(timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		c.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		c.cfg.Logger.Printf("agent: request handlers did not stop within %s", timeout)
	}
}

// recvWithTimeout bounds the handshake receive.
func recvWithTimeout(stream agentv1.AgentService_ConnectClient, timeout time.Duration) (*agentv1.ServerMessage, error) {
	type result struct {
		msg *agentv1.ServerMessage
		err error
	}
	ch := make(chan result, 1)
	go func() {
		msg, err := stream.Recv()
		ch <- result{msg: msg, err: err}
	}()
	select {
	case r := <-ch:
		return r.msg, r.err
	case <-time.After(timeout):
		return nil, fmt.Errorf("timed out after %s", timeout)
	}
}

// persistRenewal stores a renewed certificate for the next connection.
func (c *agentClient) persistRenewal(certPEM, keyPEM []byte) error {
	c.certMu.Lock()
	defer c.certMu.Unlock()
	return persistCertificate(c.cfg.Credentials, certPEM, keyPEM)
}

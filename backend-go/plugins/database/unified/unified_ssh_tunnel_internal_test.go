package unified

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"air-traffic-control/backend/pkg/plugin"
)

const sshConnStubID = "connection/unified-ssh-stub"

// sshConnStub is a connection plugin that hands out a pre-dialed SSH client, so
// the tunnel branch of resolveEngineConfig runs without a real remote host.
type sshConnStub struct {
	mu     sync.Mutex
	client *ssh.Client
}

func (s *sshConnStub) Meta() plugin.Meta {
	return plugin.Meta{ID: sshConnStubID, Kind: plugin.KindConnection, Name: "unified-ssh-stub"}
}

func (s *sshConnStub) Compatible(plugin.HostFacts) bool { return true }

func (s *sshConnStub) Requirements() plugin.Requirements { return plugin.Requirements{} }

func (s *sshConnStub) Probe(context.Context, plugin.Runner, plugin.HostFacts) (plugin.Detection, error) {
	return plugin.Detection{}, nil
}

func (s *sshConnStub) GetClient(plugin.HostFacts) (*ssh.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client, nil
}

func (s *sshConnStub) setClient(client *ssh.Client) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.client = client
}

// installSSHConnStub registers the stub once and points it at client. Tests run
// repeatedly under -count, so re-registration must be a no-op.
func installSSHConnStub(t *testing.T, client *ssh.Client) {
	t.Helper()
	if p, ok := plugin.Get(sshConnStubID); ok {
		p.(*sshConnStub).setClient(client)
		return
	}
	if err := plugin.Register(&sshConnStub{client: client}); err != nil {
		t.Fatalf("register ssh connection stub: %v", err)
	}
}

// startSSHServer runs a minimal in-process SSH server on loopback. It accepts
// direct-tcpip channels (the channel ssh.Client.Dial opens) and discards their
// payload, which is all the tunnel dialer needs.
func startSSHServer(t *testing.T) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate host key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("host key signer: %v", err)
	}
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) { return nil, nil },
	}
	cfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen ssh: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		sconn, chans, reqs, err := ssh.NewServerConn(conn, cfg)
		if err != nil {
			return
		}
		defer func() { _ = sconn.Close() }()
		go ssh.DiscardRequests(reqs)
		for newChannel := range chans {
			if newChannel.ChannelType() != "direct-tcpip" {
				_ = newChannel.Reject(ssh.UnknownChannelType, "unsupported channel")
				continue
			}
			ch, requests, err := newChannel.Accept()
			if err != nil {
				continue
			}
			go ssh.DiscardRequests(requests)
			go func() {
				_, _ = io.Copy(io.Discard, ch)
				_ = ch.Close()
			}()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-done
	})
	return ln.Addr().String()
}

// TestResolveEngineConfigSSHTunnel covers the SSH-tunnel branch of the config
// resolver: tunnel target construction, the dialer closure it installs, and
// the dial error path once the SSH transport is gone.
func TestResolveEngineConfigSSHTunnel(t *testing.T) {
	addr := startSSHServer(t)
	client, err := ssh.Dial("tcp", addr, &ssh.ClientConfig{
		User:            "tester",
		Auth:            []ssh.AuthMethod{ssh.Password("secret")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("dial ssh server: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	installSSHConnStub(t, client)

	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("split ssh addr: %v", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("parse ssh port: %v", err)
	}

	h := plugin.HostFacts{HostRoute: "127.0.0.1", ActiveConnection: sshConnStubID}
	cfg := resolveEngineConfig(specFor("postgres"), plugin.QueryRequest{Port: port}, h)
	if cfg.tunnel == nil || cfg.tunnel.host != "127.0.0.1" || cfg.tunnel.port != port {
		t.Fatalf("expected a tunnel to the ssh server, got %+v", cfg.tunnel)
	}
	if cfg.DialFunc == nil {
		t.Fatal("expected the tunnel dialer to be installed")
	}

	conn, err := cfg.DialFunc(context.Background(), "tcp", "203.0.113.1:5432")
	if err != nil {
		t.Fatalf("dial through the ssh tunnel: %v", err)
	}
	if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Errorf("deadline on an ssh channel must be a no-op, got %v", err)
	}
	_ = conn.Close()

	// A spec without a default port exercises the port guard: the tunnel keeps
	// the resolved zero port instead of a negative one.
	rocks := resolveEngineConfig(specFor("rocksdb"), plugin.QueryRequest{}, h)
	if rocks.tunnel == nil || rocks.tunnel.port != 0 {
		t.Errorf("expected a zero-port tunnel for rocksdb, got %+v", rocks.tunnel)
	}

	// After the SSH transport is closed the same dialer must return the error
	// instead of a half-open connection.
	_ = client.Close()
	if _, err := cfg.DialFunc(context.Background(), "tcp", "203.0.113.1:5432"); err == nil {
		t.Fatal("expected a dial error after the ssh client was closed")
	}
}

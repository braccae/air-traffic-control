package terminal

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"air-traffic-control/backend/pkg/nodeapi"
	sshclient "air-traffic-control/backend/pkg/ssh"
)

// fakeSSHOptions controls how the in-process SSH server answers channel and
// session requests, so error branches can be exercised without a real host.
type fakeSSHOptions struct {
	rejectChannelOpen bool
	rejectPTY         bool
	rejectShell       bool
	// closeAfterPTY accepts the pty request and then closes the session
	// channel, simulating a session that dies between pty setup and shell.
	closeAfterPTY bool
}

// fakeSSHServer is a minimal in-process SSH server: it accepts session
// channels, answers pty/shell/window-change requests, and echoes channel data.
type fakeSSHServer struct {
	listener net.Listener
	config   *ssh.ServerConfig
	opts     fakeSSHOptions

	mu      sync.Mutex
	ptys    [][2]int // cols, rows recorded from pty-req
	windows [][2]int // cols, rows recorded from window-change
}

func newFakeSSHServer(t *testing.T, opts fakeSSHOptions) *fakeSSHServer {
	t.Helper()

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate host key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}

	config := &ssh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(signer)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	s := &fakeSSHServer{listener: listener, config: config, opts: opts}
	go s.serve()
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func (s *fakeSSHServer) Close() error {
	return s.listener.Close()
}

func (s *fakeSSHServer) port() int {
	return s.listener.Addr().(*net.TCPAddr).Port
}

func (s *fakeSSHServer) lastWindow() (cols, rows int, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.windows) == 0 {
		return 0, 0, false
	}
	last := s.windows[len(s.windows)-1]
	return last[0], last[1], true
}

func (s *fakeSSHServer) lastPTY() (cols, rows int, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.ptys) == 0 {
		return 0, 0, false
	}
	last := s.ptys[len(s.ptys)-1]
	return last[0], last[1], true
}

func (s *fakeSSHServer) serve() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		go s.handleConn(conn)
	}
}

func (s *fakeSSHServer) handleConn(conn net.Conn) {
	defer conn.Close()

	serverConn, chans, reqs, err := ssh.NewServerConn(conn, s.config)
	if err != nil {
		return
	}
	defer serverConn.Close()
	go ssh.DiscardRequests(reqs)

	for newChannel := range chans {
		if s.opts.rejectChannelOpen || newChannel.ChannelType() != "session" {
			_ = newChannel.Reject(ssh.UnknownChannelType, "unsupported channel")
			continue
		}
		channel, requests, err := newChannel.Accept()
		if err != nil {
			continue
		}
		go s.handleChannel(channel, requests)
	}
}

func (s *fakeSSHServer) handleChannel(channel ssh.Channel, requests <-chan *ssh.Request) {
	defer channel.Close()

	for req := range requests {
		switch req.Type {
		case "pty-req":
			var payload struct {
				Term   string
				Cols   uint32
				Rows   uint32
				Width  uint32
				Height uint32
				Modes  string
			}
			_ = ssh.Unmarshal(req.Payload, &payload)
			s.mu.Lock()
			s.ptys = append(s.ptys, [2]int{int(payload.Cols), int(payload.Rows)})
			s.mu.Unlock()
			req.Reply(!s.opts.rejectPTY, nil)
			if s.opts.closeAfterPTY {
				return
			}
		case "shell":
			ok := !s.opts.rejectShell
			req.Reply(ok, nil)
			if ok {
				go func() { _, _ = io.Copy(channel, channel) }()
			}
		case "window-change":
			var payload struct {
				Cols   uint32
				Rows   uint32
				Width  uint32
				Height uint32
			}
			_ = ssh.Unmarshal(req.Payload, &payload)
			s.mu.Lock()
			s.windows = append(s.windows, [2]int{int(payload.Cols), int(payload.Rows)})
			s.mu.Unlock()
			req.Reply(true, nil)
		default:
			req.Reply(true, nil)
		}
	}
}

func dialFakeSSH(t *testing.T, s *fakeSSHServer) *ssh.Client {
	t.Helper()
	client, err := ssh.Dial("tcp", s.listener.Addr().String(), &ssh.ClientConfig{
		User:            "tester",
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("ssh.Dial: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func readExactly(t *testing.T, r io.Reader, buf []byte) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := io.ReadFull(r, buf)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("read: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out reading from PTY session")
	}
}

func newTestPool(t *testing.T) *sshclient.ClientPool {
	t.Helper()
	pool := sshclient.NewClientPool(sshclient.PoolConfig{
		MaxSessionsPerHost: 2,
		HeartbeatInterval:  time.Hour,
		HeartbeatTimeout:   time.Second,
	})
	t.Cleanup(func() { _ = pool.Close() })
	return pool
}

func TestOpenSSHPTYWithClientSession(t *testing.T) {
	server := newFakeSSHServer(t, fakeSSHOptions{})
	client := dialFakeSSH(t, server)

	// Zero dimensions exercise the rows/cols defaults inside
	// OpenSSHPTYWithClient.
	session, err := OpenSSHPTYWithClient(client, 0, 0)
	if err != nil {
		t.Fatalf("OpenSSHPTYWithClient: %v", err)
	}

	cols, rows, ok := server.lastPTY()
	if !ok || cols != 80 || rows != 24 {
		t.Fatalf("pty request = (%d, %d, %v), want (80, 24)", cols, rows, ok)
	}

	if _, err := session.Write([]byte("ping")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	buf := make([]byte, 4)
	readExactly(t, session, buf)
	if string(buf) != "ping" {
		t.Fatalf("read %q, want %q", buf, "ping")
	}

	if err := session.Resize(120, 40); err != nil {
		t.Fatalf("Resize: %v", err)
	}
	// window-change requests are sent without a reply, so wait briefly for the
	// server side to record the resize.
	deadline := time.Now().Add(5 * time.Second)
	for {
		cols, rows, ok := server.lastWindow()
		if ok && cols == 120 && rows == 40 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("window-change = (%d, %d, %v), want (120, 40)", cols, rows, ok)
		}
		time.Sleep(time.Millisecond)
	}

	if err := session.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestOpenSSHPTYWithClientErrors(t *testing.T) {
	cases := []struct {
		name    string
		opts    fakeSSHOptions
		wantErr string
	}{
		{name: "new session", opts: fakeSSHOptions{rejectChannelOpen: true}, wantErr: "ssh new session failed"},
		{name: "request pty", opts: fakeSSHOptions{rejectPTY: true}, wantErr: "request pty failed"},
		{name: "shell", opts: fakeSSHOptions{rejectShell: true}, wantErr: "ssh shell failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := newFakeSSHServer(t, tc.opts)
			client := dialFakeSSH(t, server)

			session, err := OpenSSHPTYWithClient(client, 80, 24)
			if err == nil {
				session.Close()
				t.Fatal("expected an error")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestOpenSSHPTYThroughClientPool(t *testing.T) {
	server := newFakeSSHServer(t, fakeSSHOptions{})
	pool := newTestPool(t)

	node := nodeapi.NewObject()
	node.SetString("name", "fake-remote")
	node.SetString("tailscaleIp", "127.0.0.1")
	node.SetString("sshUser", "apps")
	if err := node.SetJSON("port", server.port()); err != nil {
		t.Fatalf("SetJSON port: %v", err)
	}

	session, err := OpenSSHPTY(context.Background(), pool, node, 90, 25)
	if err != nil {
		t.Fatalf("OpenSSHPTY: %v", err)
	}
	if err := session.Resize(100, 30); err != nil {
		t.Fatalf("Resize: %v", err)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestOpenSSHPTYWrapsPoolClientError(t *testing.T) {
	// Reserve then release a port so the dial is refused immediately.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()

	pool := newTestPool(t)
	node := nodeapi.NewObject()
	node.SetString("name", "unreachable")
	node.SetString("tailscaleIp", "127.0.0.1")
	if err := node.SetJSON("port", port); err != nil {
		t.Fatalf("SetJSON port: %v", err)
	}

	session, err := OpenSSHPTY(context.Background(), pool, node, 80, 24)
	if session != nil {
		session.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "ssh get client failed") {
		t.Fatalf("OpenSSHPTY error = %v, want ssh get client failed", err)
	}
}

func TestOpenSSHPTYLocalNodeUsesLocalPTY(t *testing.T) {
	// /bin/true keeps this a short-lived command instead of an interactive
	// shell while still exercising the local-PTY fallback.
	t.Setenv("SHELL", "/bin/true")
	pool := newTestPool(t)

	node := nodeapi.NewObject()
	node.SetString("ip", "127.0.0.1")

	session, err := OpenSSHPTY(context.Background(), pool, node, 80, 24)
	if err != nil {
		t.Fatalf("OpenSSHPTY local: %v", err)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

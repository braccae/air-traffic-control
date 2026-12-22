package nodeapi_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"air-traffic-control/backend/pkg/nodeapi"
	atcssh "air-traffic-control/backend/pkg/ssh"
)

// fakeExecSSHServer is a minimal in-process SSH server that accepts "none"
// authentication and executes session commands locally, so the SSH test
// handler can be exercised end to end without leaving the machine.
type fakeExecSSHServer struct {
	listener net.Listener
	config   *ssh.ServerConfig
}

func newFakeExecSSHServer(t *testing.T) *fakeExecSSHServer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate host key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("host signer: %v", err)
	}
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(signer)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	s := &fakeExecSSHServer{listener: listener, config: cfg}
	t.Cleanup(func() { _ = listener.Close() })
	go s.serve()
	return s
}

func (s *fakeExecSSHServer) port() int {
	return s.listener.Addr().(*net.TCPAddr).Port
}

func (s *fakeExecSSHServer) serve() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		go s.handleConn(conn)
	}
}

func (s *fakeExecSSHServer) handleConn(conn net.Conn) {
	defer conn.Close()
	sshConn, chans, reqs, err := ssh.NewServerConn(conn, s.config)
	if err != nil {
		return
	}
	defer sshConn.Close()
	go ssh.DiscardRequests(reqs)
	for newChannel := range chans {
		if newChannel.ChannelType() != "session" {
			_ = newChannel.Reject(ssh.UnknownChannelType, "only session channels")
			continue
		}
		channel, requests, err := newChannel.Accept()
		if err != nil {
			continue
		}
		go s.handleSession(channel, requests)
	}
}

func (s *fakeExecSSHServer) handleSession(channel ssh.Channel, requests <-chan *ssh.Request) {
	defer channel.Close()
	for req := range requests {
		switch req.Type {
		case "exec":
			// Payload: uint32 command length followed by the command string.
			if len(req.Payload) < 4 {
				_ = req.Reply(false, nil)
				continue
			}
			n := binary.BigEndian.Uint32(req.Payload[:4])
			if int(n) > len(req.Payload)-4 {
				_ = req.Reply(false, nil)
				continue
			}
			command := string(req.Payload[4 : 4+n])
			_ = req.Reply(true, nil)

			cmd := exec.Command("sh", "-c", command)
			cmd.Stdout = channel
			cmd.Stderr = channel.Stderr()
			runErr := cmd.Run()
			status := uint32(0)
			if runErr != nil {
				status = 1
			}
			payload := make([]byte, 4)
			binary.BigEndian.PutUint32(payload, status)
			_, _ = channel.SendRequest("exit-status", false, payload)
			return
		default:
			_ = req.Reply(false, nil)
		}
	}
}

// closedLocalPort reserves and immediately releases a localhost port so a dial
// to it fails fast with connection refused.
func closedLocalPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

func newSSHTestPool(t *testing.T) *atcssh.ClientPool {
	t.Helper()
	// Node SSH paths verify host keys by default (accept-new against
	// ~/.ssh/known_hosts): keep tests from touching the real file.
	t.Setenv("HOME", t.TempDir())
	pool := atcssh.NewClientPool(atcssh.PoolConfig{HeartbeatInterval: time.Hour})
	t.Cleanup(func() { _ = pool.Close() })
	return pool
}

func TestSSHTestHandlerRunsCommandThroughPool(t *testing.T) {
	server := newFakeExecSSHServer(t)
	handler := nodeapi.NewSSHTestHandler(newSSHTestPool(t))

	body := fmt.Sprintf(`{"host":"127.0.0.1","port":%d,"sshUser":"core"}`, server.port())
	rec, data := sshTestRequest(t, handler, http.MethodPost, body)
	if rec.Code != http.StatusOK || data["success"] != true {
		t.Fatalf("POST /api/ssh/test = %d %+v", rec.Code, data)
	}
	output, _ := data["output"].(string)
	if !strings.Contains(output, "user=") || !strings.Contains(output, "host=") {
		t.Errorf("output = %q, want the remote identity report", output)
	}
	if latency, _ := data["latencyMs"].(float64); latency < 0 {
		t.Errorf("latencyMs = %v", data["latencyMs"])
	}
}

func TestSSHTestHandlerReportsPoolDialFailure(t *testing.T) {
	handler := nodeapi.NewSSHTestHandler(newSSHTestPool(t))

	body := fmt.Sprintf(`{"host":"127.0.0.1","port":%d,"sshUser":"core"}`, closedLocalPort(t))
	rec, data := sshTestRequest(t, handler, http.MethodPost, body)
	if rec.Code != http.StatusBadGateway || data["success"] != false {
		t.Fatalf("POST /api/ssh/test = %d %+v", rec.Code, data)
	}
	errText, _ := data["error"].(string)
	if !strings.Contains(errText, "ssh handshake failed") {
		t.Errorf("error = %q, want the transport failure", errText)
	}
}

package tailscale

import (
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"air-traffic-control/backend/pkg/plugin"
)

// deadSSHConn is an ssh.Conn whose keepalive request fails, like a pooled
// client whose underlying connection died.
type deadSSHConn struct{ *stubSSHConn }

func (deadSSHConn) SendRequest(string, bool, []byte) (bool, []byte, error) {
	return false, nil, io.EOF
}

func newDeadSSHClient(t *testing.T) *ssh.Client {
	t.Helper()
	chans := make(chan ssh.NewChannel)
	close(chans)
	reqs := make(chan *ssh.Request)
	close(reqs)
	return ssh.NewClient(deadSSHConn{&stubSSHConn{stubConn: &stubConn{}}}, chans, reqs)
}

func TestGetClientReplacesDeadCachedClient(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("HOME", t.TempDir())
	p := New()
	p.SetDialer(failingDialer{err: errors.New("dial boom")})

	facts := plugin.HostFacts{
		HostRoute: "100.64.0.1",
		Overrides: map[string]string{"port": "22", "timeout": "250ms"},
	}
	_, credentialID, err := authMethodsForHost(facts)
	if err != nil {
		t.Fatalf("authMethodsForHost: %v", err)
	}
	p.clients[fmt.Sprintf("root@100.64.0.1:22#%s", credentialID)] = newDeadSSHClient(t)

	if _, err := p.GetClient(facts); err == nil || !strings.Contains(err.Error(), "tailscale dial to") {
		t.Fatalf("GetClient error = %v, want the redial failure", err)
	}
	if len(p.clients) != 0 {
		t.Fatalf("dead client stayed pooled: %d entries", len(p.clients))
	}
}

func TestGetClientReportsCredentialResolutionError(t *testing.T) {
	p := New()
	_, err := p.GetClient(plugin.HostFacts{
		HostRoute: "100.64.0.1",
		Overrides: map[string]string{"vaultSecretId": "missing-secret"},
	})
	if err == nil {
		t.Fatal("GetClient succeeded although the vault secret cannot be resolved")
	}
}

func TestGetClientReportsEnsureTsnetError(t *testing.T) {
	withSettingsStore(t)
	t.Setenv("TS_AUTHKEY", "")
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(t.TempDir(), "absent"))

	p := New(WithStateDir(nonTmpDir(t)))
	if _, err := p.GetClient(plugin.HostFacts{HostRoute: "100.64.0.1"}); err == nil ||
		!strings.Contains(err.Error(), "failed to initialize tsnet dialer") {
		t.Fatalf("GetClient error = %v", err)
	}
}

func TestGetClientReportsHandshakeFailureWithCredential(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("HOME", t.TempDir())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()

	p := New()
	p.SetDialer(directDialer{})
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	_, err = p.GetClient(plugin.HostFacts{
		HostRoute: host,
		Overrides: map[string]string{"port": port, "password": "hunter2"},
	})
	if err == nil || !strings.Contains(err.Error(), "tailscale ssh handshake failed") {
		t.Fatalf("GetClient error = %v", err)
	}
	if strings.Contains(err.Error(), "no credential offered") {
		t.Fatalf("error blames missing credentials although a password was offered: %v", err)
	}
}

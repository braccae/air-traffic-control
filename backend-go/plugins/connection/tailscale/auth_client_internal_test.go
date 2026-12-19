package tailscale

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"tailscale.com/tsnet"

	"air-traffic-control/backend/pkg/plugin"
)

// generateEncryptedPrivateKeyPEM returns a real passphrase-protected OpenSSH
// key so the auth resolver exercises both parse branches.
func generateEncryptedPrivateKeyPEM(t *testing.T, passphrase string) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	block, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "", []byte(passphrase))
	if err != nil {
		t.Fatalf("marshal encrypted key: %v", err)
	}
	return string(pem.EncodeToMemory(block))
}

// startFakeSSHAgent serves the ssh-agent protocol on a unix socket.
func startFakeSSHAgent(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/var/tmp", "atc-agent-")
	if err != nil {
		t.Fatalf("create agent dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "agent.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen agent socket: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	keyring := agent.NewKeyring()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = agent.ServeAgent(keyring, c)
			}(conn)
		}
	}()
	return sock
}

func TestGetSSHAgentAuthMethodUsesAgent(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", startFakeSSHAgent(t))

	method, closer := getSSHAgentAuthMethod()
	if method == nil {
		t.Fatal("no auth method for a live ssh-agent")
	}
	if closer == nil {
		t.Fatal("no closer for a live ssh-agent")
	}
	if err := closer.Close(); err != nil {
		t.Fatalf("close agent connection: %v", err)
	}
}

func TestGetSSHAgentAuthMethodIgnoresUndialableSocket(t *testing.T) {
	// A regular file passes the Stat probe but cannot be dialed as a socket.
	notASocket := filepath.Join(t.TempDir(), "agent.sock")
	if err := os.WriteFile(notASocket, []byte("x"), 0o600); err != nil {
		t.Fatalf("write fake socket: %v", err)
	}
	t.Setenv("SSH_AUTH_SOCK", notASocket)

	method, closer := getSSHAgentAuthMethod()
	if method != nil || closer != nil {
		t.Fatalf("got (%v, %v) for an undialable agent socket", method, closer)
	}
}

func TestResolveAgentSocketPathFallsBackToUserCandidates(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")
	uid := os.Getuid()
	hasCandidate := false
	for _, candidate := range []string{
		fmt.Sprintf("/run/user/%d/ssh-agent.socket", uid),
		fmt.Sprintf("/run/user/%d/keyring/ssh", uid),
		fmt.Sprintf("/run/user/%d/gnupg/S.gpg-agent.ssh", uid),
	} {
		if _, err := os.Stat(candidate); err == nil {
			hasCandidate = true
		}
	}
	if hasCandidate && resolveAgentSocketPath() == "" {
		t.Fatal("resolveAgentSocketPath ignored an existing user agent socket")
	}
}

func TestAuthMethodsForHostPrivateKeyAndPassword(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(t.TempDir(), "absent"))
	key := generatePrivateKeyPEM(t)

	methods, fingerprint, err := authMethodsForHost(plugin.HostFacts{
		Overrides: map[string]string{"private_key": key},
	})
	if err != nil {
		t.Fatalf("authMethodsForHost(private_key): %v", err)
	}
	if len(methods) == 0 || !strings.HasPrefix(fingerprint, "key:") {
		t.Fatalf("methods = %d fingerprint = %q", len(methods), fingerprint)
	}

	_, fingerprint, err = authMethodsForHost(plugin.HostFacts{
		Overrides: map[string]string{"password": "hunter2"},
	})
	if err != nil {
		t.Fatalf("authMethodsForHost(password): %v", err)
	}
	if !strings.HasPrefix(fingerprint, "pw:") {
		t.Fatalf("password fingerprint = %q", fingerprint)
	}

	// A key wins over a password for the cache identity.
	_, fingerprint, err = authMethodsForHost(plugin.HostFacts{
		Overrides: map[string]string{"private_key": key, "password": "hunter2"},
	})
	if err != nil {
		t.Fatalf("authMethodsForHost(key+password): %v", err)
	}
	if !strings.HasPrefix(fingerprint, "key:") {
		t.Fatalf("combined fingerprint = %q, want the key identity", fingerprint)
	}
}

func TestAuthMethodsForHostEncryptedPrivateKey(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(t.TempDir(), "absent"))
	encrypted := generateEncryptedPrivateKeyPEM(t, "correct horse")

	if _, _, err := authMethodsForHost(plugin.HostFacts{
		Overrides: map[string]string{"private_key": encrypted, "passphrase": "correct horse"},
	}); err != nil {
		t.Fatalf("authMethodsForHost with the right passphrase: %v", err)
	}
	if _, _, err := authMethodsForHost(plugin.HostFacts{
		Overrides: map[string]string{"private_key": encrypted, "passphrase": "wrong"},
	}); err == nil {
		t.Fatal("authMethodsForHost accepted the wrong passphrase")
	}
}

func TestAuthMethodsForHostRejectsInvalidPrivateKey(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(t.TempDir(), "absent"))
	_, _, err := authMethodsForHost(plugin.HostFacts{
		Overrides: map[string]string{"private_key": "not-a-key"},
	})
	if err == nil || !strings.Contains(err.Error(), "private_key override") {
		t.Fatalf("error = %v, want the private_key diagnostic", err)
	}
}

func TestAuthMethodsForHostVaultPassword(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(t.TempDir(), "absent"))
	withVault(t, "node_password", "hunter2")

	methods, fingerprint, err := authMethodsForHost(plugin.HostFacts{
		Overrides: map[string]string{"vaultSecretId": "node_password"},
	})
	if err != nil {
		t.Fatalf("authMethodsForHost: %v", err)
	}
	if len(methods) == 0 {
		t.Fatalf("methods = 0, want the vault password")
	}
	if !strings.HasPrefix(fingerprint, "vault:node_password:") {
		t.Fatalf("fingerprint = %q", fingerprint)
	}
}

func TestAuthMethodsForHostUsesAgent(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", startFakeSSHAgent(t))

	methods, fingerprint, err := authMethodsForHost(plugin.HostFacts{})
	if err != nil {
		t.Fatalf("authMethodsForHost: %v", err)
	}
	if len(methods) != 1 {
		t.Fatalf("methods = %d, want the agent method", len(methods))
	}
	if fingerprint != "agent" {
		t.Fatalf("fingerprint = %q, want agent", fingerprint)
	}
}

type stubConn struct {
	closed bool
}

func (c *stubConn) Read([]byte) (int, error)         { return 0, io.EOF }
func (c *stubConn) Write(b []byte) (int, error)      { return len(b), nil }
func (c *stubConn) Close() error                     { c.closed = true; return nil }
func (c *stubConn) LocalAddr() net.Addr              { return stubAddr("local") }
func (c *stubConn) RemoteAddr() net.Addr             { return stubAddr("remote") }
func (c *stubConn) SetDeadline(time.Time) error      { return nil }
func (c *stubConn) SetReadDeadline(time.Time) error  { return nil }
func (c *stubConn) SetWriteDeadline(time.Time) error { return nil }

type stubAddr string

func (a stubAddr) Network() string { return "stub" }
func (a stubAddr) String() string  { return string(a) }

// stubSSHConn dresses the in-memory connection as an ssh.Conn so a real
// *ssh.Client can be built without a handshake.
type stubSSHConn struct{ *stubConn }

func (c *stubSSHConn) User() string          { return "root" }
func (c *stubSSHConn) SessionID() []byte     { return nil }
func (c *stubSSHConn) ClientVersion() []byte { return []byte("stub-client") }
func (c *stubSSHConn) ServerVersion() []byte { return []byte("stub-server") }
func (c *stubSSHConn) SendRequest(string, bool, []byte) (bool, []byte, error) {
	return false, nil, nil
}
func (c *stubSSHConn) OpenChannel(string, []byte) (ssh.Channel, <-chan *ssh.Request, error) {
	return nil, nil, io.EOF
}
func (c *stubSSHConn) Wait() error { return nil }

// newStubSSHClient builds a real *ssh.Client over an in-memory connection whose
// Close is observable. Both mux input channels are closed so no goroutine is
// left behind.
func newStubSSHClient(t *testing.T) (*ssh.Client, *stubConn) {
	t.Helper()
	conn := &stubConn{}
	chans := make(chan ssh.NewChannel)
	close(chans)
	reqs := make(chan *ssh.Request)
	close(reqs)
	return ssh.NewClient(&stubSSHConn{stubConn: conn}, chans, reqs), conn
}

func TestEvictClientClosesPooledClient(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(t.TempDir(), "absent"))

	p := New()
	facts := plugin.HostFacts{
		HostRoute: "100.64.0.1",
		Overrides: map[string]string{"user": "root", "port": "22"},
	}
	_, credentialID, err := authMethodsForHost(facts)
	if err != nil {
		t.Fatalf("authMethodsForHost: %v", err)
	}
	client, conn := newStubSSHClient(t)
	key := fmt.Sprintf("root@100.64.0.1:22#%s", credentialID)
	p.clients[key] = client

	p.EvictClient(facts)

	if !conn.closed {
		t.Fatal("pooled client was not closed")
	}
	if len(p.clients) != 0 {
		t.Fatalf("client pool still holds %d entries", len(p.clients))
	}
}

func TestEvictClientIgnoresEmptyRouteAndUnknownClient(t *testing.T) {
	p := New()
	p.EvictClient(plugin.HostFacts{})
	p.EvictClient(plugin.HostFacts{HostRoute: "100.64.0.1"})
	if len(p.clients) != 0 {
		t.Fatalf("clients = %d", len(p.clients))
	}
}

func TestEvictClientStopsOnCredentialError(t *testing.T) {
	p := New()
	withVault(t, "present", "hunter2")
	// The referenced secret does not exist, so the credential cannot be
	// resolved and the pool is left untouched.
	p.EvictClient(plugin.HostFacts{
		HostRoute: "100.64.0.1",
		Overrides: map[string]string{"vaultSecretId": "absent"},
	})
}

func TestCloseClosesClientsAndProxies(t *testing.T) {
	p := New()
	client, conn := newStubSSHClient(t)
	p.clients["pooled"] = client

	p.mu.Lock()
	p.ensureProxiesLocked(tsnetSettings{
		ProxyMode:        "both",
		ProxySocksListen: "127.0.0.1:0",
		ProxyHTTPListen:  "127.0.0.1:0",
	}, directDialer{})
	p.mu.Unlock()
	if p.proxyStatus().Mode != "both" {
		t.Fatalf("proxy did not start: %+v", p.proxyStatus())
	}

	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !conn.closed {
		t.Fatal("pooled client survived Close")
	}
	if len(p.clients) != 0 {
		t.Fatalf("client pool after Close = %d", len(p.clients))
	}
	if st := p.proxyStatus(); st.Mode != "off" || st.Socks != "" || st.HTTP != "" {
		t.Fatalf("proxy status after Close = %+v", st)
	}
}

func TestCloseClearsTsnetServer(t *testing.T) {
	p := New()
	p.tsServer = &tsnet.Server{}
	p.tsnetFP = "fingerprint"
	p.tsnetAuth = "auth"

	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if p.tsServer != nil || p.tsnetFP != "" || p.tsnetAuth != "" {
		t.Fatalf("Close left tsnet state behind: server=%v fp=%q auth=%q", p.tsServer, p.tsnetFP, p.tsnetAuth)
	}
}

package ssh

// Offline coverage for the pooled SSH transport. Every server below is an
// in-process SSH implementation on loopback TCP reached through Config.Dialer:
// no external process, no non-loopback network, no root, no sleeps used for
// synchronization.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/secrets"
)

// ---------------------------------------------------------------------------
// In-process SSH server on loopback TCP
// ---------------------------------------------------------------------------

// fakeBehavior configures one SSH connection served by fakeDialer.
type fakeBehavior struct {
	closeImmediately bool
	rejectPTY        bool
	onExec           func(ch ssh.Channel, req *ssh.Request)
}

// fakeDialer accepts on a loopback listener and serves a scripted SSH
// handshake/session per dial.
type fakeDialer struct {
	signer    ssh.Signer
	behaviors []fakeBehavior

	mu    sync.Mutex
	calls int
}

func newFakeDialer(t *testing.T, behaviors ...fakeBehavior) *fakeDialer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate host key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("host signer: %v", err)
	}
	return &fakeDialer{signer: signer, behaviors: behaviors}
}

func (d *fakeDialer) Dial(_ context.Context, _, address string) (net.Conn, error) {
	d.mu.Lock()
	call := d.calls
	d.calls++
	d.mu.Unlock()
	if call >= len(d.behaviors) {
		return nil, fmt.Errorf("unexpected dial %d to %s", call+1, address)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	go func() {
		defer ln.Close()
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		d.serve(conn, d.behaviors[call])
	}()
	return net.Dial("tcp", ln.Addr().String())
}

func (d *fakeDialer) Calls() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

func (d *fakeDialer) serve(conn net.Conn, b fakeBehavior) {
	defer conn.Close()
	if b.closeImmediately {
		return
	}
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(d.signer)
	serverConn, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	defer serverConn.Close()
	go ssh.DiscardRequests(reqs)
	for newChannel := range chans {
		if newChannel.ChannelType() != "session" {
			newChannel.Reject(ssh.UnknownChannelType, "unsupported")
			continue
		}
		ch, chReqs, err := newChannel.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer ch.Close()
			for req := range chReqs {
				switch req.Type {
				case "pty-req":
					if req.WantReply {
						req.Reply(!b.rejectPTY, nil)
					}
				case "exec":
					if b.onExec != nil {
						b.onExec(ch, req)
						return
					}
					if req.WantReply {
						req.Reply(true, nil)
					}
					io.WriteString(ch, "executed: "+string(req.Payload[4:])+"\n")
					sendExitStatusOn(ch, 0)
					return
				case "signal":
					// No reply is expected for signals.
				default:
					if req.WantReply {
						req.Reply(false, nil)
					}
				}
			}
		}()
	}
}

func sendExitStatusOn(ch ssh.Channel, code uint32) {
	ch.SendRequest("exit-status", false, []byte{
		byte(code >> 24), byte(code >> 16), byte(code >> 8), byte(code),
	})
}

func newFakePool(t *testing.T, d *fakeDialer) *ClientPool {
	t.Helper()
	p := NewClientPool(PoolConfig{HeartbeatInterval: time.Hour})
	t.Cleanup(func() { _ = p.Close() })
	return p
}

func fakeConfig(host string, d *fakeDialer) Config {
	return Config{Host: host, Dialer: d.Dial, Timeout: time.Second}
}

// lockedBuffer is a concurrency-safe writer: OpenPTY wires the same stdout
// writer into both the stdout and stderr copy goroutines of a session.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// ---------------------------------------------------------------------------
// Fake vault store and key helpers
// ---------------------------------------------------------------------------

type fakeVaultStore struct {
	vars map[string]hostcache.VaultVariable
	err  error
}

func (f *fakeVaultStore) GetVaultVariable(name string) (hostcache.VaultVariable, bool, error) {
	if f.err != nil {
		return hostcache.VaultVariable{}, false, f.err
	}
	v, ok := f.vars[name]
	return v, ok, nil
}

func (f *fakeVaultStore) RecordVaultAuditEvent(hostcache.VaultAuditEvent) error { return nil }

func installVaultResolver(t *testing.T, store *fakeVaultStore, decrypt secrets.DecryptFunc) {
	t.Helper()
	secrets.SetDefault(secrets.NewResolver(secrets.Options{Store: store, Decrypt: decrypt}))
	t.Cleanup(func() { secrets.SetDefault(nil) })
}

func testPrivateKeyPEM(t *testing.T, passphrase []byte) []byte {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate client key: %v", err)
	}
	var block *pem.Block
	if len(passphrase) > 0 {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(priv, "test", passphrase)
	} else {
		block, err = ssh.MarshalPrivateKey(priv, "test")
	}
	if err != nil {
		t.Fatalf("marshal client key: %v", err)
	}
	return pem.EncodeToMemory(block)
}

// nonAgentMethods drops ssh-agent, whose presence depends on the test runner.
func nonAgentMethods(methods []string) []string {
	out := []string{}
	for _, m := range methods {
		if m != "ssh-agent" {
			out = append(out, m)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Config and key construction
// ---------------------------------------------------------------------------

func TestPoolDefaultsAndKeys(t *testing.T) {
	p := NewClientPool(PoolConfig{})
	t.Cleanup(func() { _ = p.Close() })
	if p.cfg.MaxSessionsPerHost != DefaultMaxSessionsPerHost ||
		p.cfg.HeartbeatInterval != DefaultHeartbeatInterval ||
		p.cfg.HeartbeatTimeout != DefaultHeartbeatTimeout {
		t.Fatalf("defaults not applied: %+v", p.cfg)
	}

	custom := NewClientPool(PoolConfig{MaxSessionsPerHost: 3, HeartbeatInterval: time.Minute, HeartbeatTimeout: time.Second})
	t.Cleanup(func() { _ = custom.Close() })
	if custom.cfg.MaxSessionsPerHost != 3 || custom.cfg.HeartbeatInterval != time.Minute || custom.cfg.HeartbeatTimeout != time.Second {
		t.Fatalf("explicit config overwritten: %+v", custom.cfg)
	}

	if got, want := poolKey(Config{}, "agent"), "core@:22#agent"; got != want {
		t.Fatalf("poolKey defaults = %q, want %q", got, want)
	}
	if got, want := poolKey(Config{Host: "h", Port: 2222, User: "apps"}, "pw-x"), "apps@h:2222#pw-x"; got != want {
		t.Fatalf("poolKey explicit = %q, want %q", got, want)
	}
}

func TestResolvedSecret(t *testing.T) {
	ctx := context.Background()
	if sec, err := resolvedSecret(ctx, Config{}); sec != nil || err != nil {
		t.Fatalf("no vault id: got (%v, %v), want (nil, nil)", sec, err)
	}
	if _, err := resolvedSecret(ctx, Config{VaultSecretID: "missing"}); err == nil {
		t.Fatal("expected an error when no resolver is installed")
	}

	store := &fakeVaultStore{vars: map[string]hostcache.VaultVariable{
		"db_pw": {Name: "db_pw", VaultBlock: "block", UpdatedAt: 1},
	}}
	installVaultResolver(t, store, func(context.Context, string, string) (string, error) {
		return "hunter2", nil
	})

	sec, err := resolvedSecret(ctx, Config{VaultSecretID: " db_pw "})
	if err != nil {
		t.Fatalf("resolvedSecret: %v", err)
	}
	if sec == nil || sec.Name != "db_pw" || sec.Value != "hunter2" {
		t.Fatalf("unexpected secret: %+v", sec)
	}
	if _, err := resolvedSecret(ctx, Config{VaultSecretID: "absent"}); err == nil {
		t.Fatal("expected an error for a missing vault variable")
	}
}

func TestBuildClientConfig(t *testing.T) {
	plainKey := testPrivateKeyPEM(t, nil)
	encKey := testPrivateKeyPEM(t, []byte("passphrase"))

	cases := []struct {
		name    string
		cfg     Config
		sec     *secrets.Secret
		want    []string
		wantErr bool
	}{
		{"defaults", Config{}, nil, []string{}, false},
		{"password", Config{Password: "pw"}, nil, []string{"password"}, false},
		{"private key", Config{PrivateKey: plainKey}, nil, []string{"private-key"}, false},
		{"private key with passphrase", Config{PrivateKey: encKey, Passphrase: "passphrase"}, nil, []string{"private-key"}, false},
		{"invalid private key ignored", Config{PrivateKey: []byte("not a key")}, nil, []string{}, false},
		{"vault password", Config{}, &secrets.Secret{Name: "db_pw", Kind: secrets.KindPassword, Value: "pw"}, []string{"vault-password:db_pw"}, false},
		{"vault private key", Config{}, &secrets.Secret{Name: "ssh_key", Kind: secrets.KindPrivateKey, Value: string(plainKey)}, []string{"vault-private-key:ssh_key"}, false},
		{"vault private key with passphrase", Config{Passphrase: "passphrase"}, &secrets.Secret{Name: "ssh_key", Kind: secrets.KindPrivateKey, Value: string(encKey)}, []string{"vault-private-key:ssh_key"}, false},
		{"vault invalid private key", Config{}, &secrets.Secret{Name: "bad", Kind: secrets.KindPrivateKey, Value: "garbage"}, nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clientCfg, methods, err := buildClientConfig(tc.cfg, tc.sec)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatalf("buildClientConfig: %v", err)
			}
			if got := nonAgentMethods(methods); !slices.Equal(got, tc.want) {
				t.Fatalf("methods = %v, want %v (all: %v)", got, tc.want, methods)
			}
			if clientCfg.User != "core" || clientCfg.HostKeyCallback == nil {
				t.Fatalf("unexpected client config: %+v", clientCfg)
			}
			wantTimeout := tc.cfg.Timeout
			if wantTimeout == 0 {
				wantTimeout = 8 * time.Second
			}
			if clientCfg.Timeout != wantTimeout {
				t.Fatalf("timeout = %s, want %s", clientCfg.Timeout, wantTimeout)
			}
		})
	}

	clientCfg, _, err := buildClientConfig(Config{User: "apps", Timeout: time.Minute}, nil)
	if err != nil {
		t.Fatalf("buildClientConfig: %v", err)
	}
	if clientCfg.User != "apps" || clientCfg.Timeout != time.Minute {
		t.Fatalf("explicit user/timeout not honored: %+v", clientCfg)
	}
}

// ---------------------------------------------------------------------------
// dialSSH
// ---------------------------------------------------------------------------

func TestDialSSHErrors(t *testing.T) {
	dialErr := errors.New("mesh unavailable")
	cfg := Config{Host: "unreachable", Port: 2222, Timeout: time.Second, Dialer: func(context.Context, string, string) (net.Conn, error) {
		return nil, dialErr
	}}
	clientCfg, _, err := buildClientConfig(cfg, nil)
	if err != nil {
		t.Fatalf("buildClientConfig: %v", err)
	}

	if _, err := dialSSH(cfg, clientCfg, nil); !errors.Is(err, dialErr) || !strings.Contains(err.Error(), "no authentication method available") {
		t.Fatalf("expected no-auth-method error wrapping dial error, got %v", err)
	}
	if _, err := dialSSH(cfg, clientCfg, []string{"password"}); !strings.Contains(err.Error(), "using password") {
		t.Fatalf("missing method list: %v", err)
	}

	d := newFakeDialer(t, fakeBehavior{closeImmediately: true})
	cfg = fakeConfig("closed-handshake", d)
	if _, err := dialSSH(cfg, clientCfg, []string{"password"}); err == nil || !strings.Contains(err.Error(), "ssh handshake failed") {
		t.Fatalf("expected a handshake error, got %v", err)
	}
}

// ---------------------------------------------------------------------------
// ClientManager
// ---------------------------------------------------------------------------

func TestClientManager(t *testing.T) {
	d := newFakeDialer(t, fakeBehavior{})
	m := NewClientManager()
	t.Cleanup(func() { _ = m.Pool().Close() })
	if m.Pool() == nil {
		t.Fatal("Pool() returned nil")
	}

	cfg := fakeConfig("manager", d)
	out, err := m.RunCommand(cfg, "echo hi")
	if err != nil {
		t.Fatalf("RunCommand: %v", err)
	}
	if !strings.Contains(out, "executed: echo hi") {
		t.Fatalf("output = %q", out)
	}
	if client, err := m.GetClient(cfg); err != nil || client == nil {
		t.Fatalf("GetClient = (%v, %v)", client, err)
	}
	if d.Calls() != 1 {
		t.Fatalf("dial calls = %d, want 1 (pooled)", d.Calls())
	}

	bad := Config{Host: "bad", Timeout: time.Second, Dialer: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("boom")
	}}
	if _, err := m.GetClient(bad); err == nil {
		t.Fatal("expected GetClient error")
	}
	if _, err := m.RunCommand(bad, "echo hi"); err == nil {
		t.Fatal("expected RunCommand error")
	}
	if err := m.OpenPTY(bad, "xterm", 24, 80, nil, io.Discard); err == nil {
		t.Fatal("expected OpenPTY error")
	}
}

func TestClientManagerOpenPTY(t *testing.T) {
	t.Run("execs bash", func(t *testing.T) {
		execCmds := make(chan string, 1)
		d := newFakeDialer(t, fakeBehavior{onExec: func(ch ssh.Channel, req *ssh.Request) {
			execCmds <- string(req.Payload[4:])
			req.Reply(true, nil)
			io.WriteString(ch, "shell-ready")
			sendExitStatusOn(ch, 0)
		}})
		m := NewClientManager()
		t.Cleanup(func() { _ = m.Pool().Close() })
		var out lockedBuffer
		if err := m.OpenPTY(fakeConfig("pty", d), "xterm", 24, 80, nil, &out); err != nil {
			t.Fatalf("OpenPTY: %v", err)
		}
		if got := <-execCmds; got != "/bin/bash" {
			t.Fatalf("exec command = %q, want /bin/bash", got)
		}
		if out.String() != "shell-ready" {
			t.Fatalf("pty output = %q", out.String())
		}
	})

	t.Run("pty rejected", func(t *testing.T) {
		d := newFakeDialer(t, fakeBehavior{rejectPTY: true})
		m := NewClientManager()
		t.Cleanup(func() { _ = m.Pool().Close() })
		err := m.OpenPTY(fakeConfig("pty-rejected", d), "xterm", 24, 80, nil, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "request for pseudo terminal failed") {
			t.Fatalf("expected pty error, got %v", err)
		}
	})
}

// ---------------------------------------------------------------------------
// ClientPool lifecycle, retry and cancellation paths
// ---------------------------------------------------------------------------

func TestClientPoolLifecycle(t *testing.T) {
	ctx := context.Background()
	d := newFakeDialer(t, fakeBehavior{}, fakeBehavior{})
	p := NewClientPool(PoolConfig{})
	t.Cleanup(func() { _ = p.Close() })

	cfg := fakeConfig("evict", d)
	if _, err := p.GetClient(ctx, cfg); err != nil {
		t.Fatalf("GetClient: %v", err)
	}
	p.Evict("no-such-key")
	if p.ActiveCount() != 1 {
		t.Fatalf("active = %d, want 1", p.ActiveCount())
	}
	p.Evict(poolKey(cfg, "agent"))
	if p.ActiveCount() != 0 {
		t.Fatalf("active = %d, want 0 after Evict", p.ActiveCount())
	}

	cfg2 := fakeConfig("evict-config", d)
	if _, err := p.GetClient(ctx, cfg2); err != nil {
		t.Fatalf("GetClient: %v", err)
	}
	p.evictConfig(ctx, cfg2)
	if p.ActiveCount() != 0 {
		t.Fatalf("active = %d, want 0 after evictConfig", p.ActiveCount())
	}
	// An unresolved vault reference must not panic or evict anything.
	p.evictConfig(ctx, Config{VaultSecretID: "unresolved"})

	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := p.GetClient(ctx, cfg); err == nil || !strings.Contains(err.Error(), "pool is closed") {
		t.Fatalf("expected closed-pool error, got %v", err)
	}

	pc := &pooledClient{}
	pc.close()
	pc.close()
	if !pc.isClosed() {
		t.Fatal("expected the client to be marked closed")
	}
}

func TestClientPoolRedialsClosedClient(t *testing.T) {
	ctx := context.Background()
	d := newFakeDialer(t, fakeBehavior{}, fakeBehavior{})
	p := newFakePool(t, d)
	cfg := fakeConfig("redial", d)

	if _, err := p.GetClient(ctx, cfg); err != nil {
		t.Fatalf("GetClient: %v", err)
	}
	p.mu.RLock()
	pc := p.clients[poolKey(cfg, "agent")]
	p.mu.RUnlock()
	if pc == nil {
		t.Fatal("pooled client not found")
	}
	pc.close()

	if _, err := p.GetClient(ctx, cfg); err != nil {
		t.Fatalf("GetClient after close: %v", err)
	}
	if d.Calls() != 2 || p.ActiveCount() != 1 {
		t.Fatalf("dial calls = %d, active = %d, want 2 and 1", d.Calls(), p.ActiveCount())
	}
}

func TestClientPoolConnForErrors(t *testing.T) {
	ctx := context.Background()
	p := newFakePool(t, newFakeDialer(t))

	if _, err := p.GetClient(ctx, Config{Host: "novault", VaultSecretID: "missing"}); err == nil {
		t.Fatal("expected an error when no resolver is installed")
	}

	store := &fakeVaultStore{vars: map[string]hostcache.VaultVariable{
		"bad_key": {Name: "bad_key", VaultBlock: "block", UpdatedAt: 1},
	}}
	installVaultResolver(t, store, func(context.Context, string, string) (string, error) {
		return "-----BEGIN OPENSSH PRIVATE KEY-----\nnot a key\n-----END OPENSSH PRIVATE KEY-----", nil
	})
	if _, err := p.GetClient(ctx, Config{Host: "badkey", VaultSecretID: "bad_key"}); err == nil ||
		!strings.Contains(err.Error(), "not a usable SSH private key") {
		t.Fatalf("expected an unusable-key error, got %v", err)
	}

	dialErr := errors.New("mesh down")
	cfg := Config{Host: "dial-fails", Timeout: time.Second, Dialer: func(context.Context, string, string) (net.Conn, error) {
		return nil, dialErr
	}}
	if _, err := p.GetClient(ctx, cfg); !errors.Is(err, dialErr) {
		t.Fatalf("expected the dial error, got %v", err)
	}
}

func TestClientPoolRunCommandRetriesDeadSession(t *testing.T) {
	d := newFakeDialer(t,
		fakeBehavior{onExec: func(ch ssh.Channel, _ *ssh.Request) {
			// Close without replying: the pending exec request surfaces io.EOF.
			ch.Close()
		}},
		fakeBehavior{},
	)
	p := newFakePool(t, d)
	out, err := p.RunCommand(context.Background(), fakeConfig("retry", d), "echo test")
	if err != nil {
		t.Fatalf("RunCommand: %v", err)
	}
	if !strings.Contains(out, "executed: echo test") {
		t.Fatalf("output = %q", out)
	}
	if d.Calls() != 2 {
		t.Fatalf("dial calls = %d, want 2 (retry)", d.Calls())
	}
}

func TestClientPoolRunCommandContextCancelled(t *testing.T) {
	execSeen := make(chan struct{})
	// released keeps the command running until the test cancels. Session.Wait
	// half-closes stdin, so io.Copy returns on its own; without this the server
	// would close the channel and unblock Run before cancel() is guaranteed to
	// have run, making the outcome depend on the scheduler.
	released := make(chan struct{})
	d := newFakeDialer(t, fakeBehavior{onExec: func(ch ssh.Channel, req *ssh.Request) {
		req.Reply(true, nil)
		close(execSeen)
		io.Copy(io.Discard, ch)
		<-released
	}})
	p := newFakePool(t, d)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-execSeen
		cancel()
		close(released)
	}()

	_, err := p.runCommandOnce(ctx, fakeConfig("cancel", d), "block")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

// hiddenDoneContext is a canceled context whose Done channel is hidden.
// Select then always takes the done arm, which is the state the cancellation
// race produces when the session's wait error and the cancellation are both
// ready - except a real select would pick between the two at random, so only a
// loop would catch it reliably.
type hiddenDoneContext struct{ context.Context }

func (hiddenDoneContext) Done() <-chan struct{} { return nil }

// TestClientPoolRunCommandCancellationIsDeterministic pins the cancellation
// contract: once the context is canceled, the error surfaced to the caller is
// always context.Canceled, never the session's wait/EOF error. Before the fix
// every iteration returned the wrapped ssh error because the done arm ignored
// the canceled context.
func TestClientPoolRunCommandCancellationIsDeterministic(t *testing.T) {
	d := newFakeDialer(t, fakeBehavior{onExec: func(ch ssh.Channel, req *ssh.Request) {
		req.Reply(true, nil)
		ch.Close()
	}})
	p := newFakePool(t, d)
	cfg := fakeConfig("cancel-loop", d)

	const iterations = 200
	for i := 0; i < iterations; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := p.runCommandOnce(hiddenDoneContext{ctx}, cfg, "block")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("iteration %d: expected context.Canceled, got %v", i, err)
		}
	}
}

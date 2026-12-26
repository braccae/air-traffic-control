package onboarding

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/ssh"
	gossh "golang.org/x/crypto/ssh"
)

type fakeSSHCall struct {
	cfg ssh.Config
	cmd string
}

type fakeSSHPool struct {
	mu    sync.Mutex
	calls []fakeSSHCall
	fn    func(context.Context, ssh.Config, string) (string, error)
}

func (f *fakeSSHPool) RunCommand(ctx context.Context, cfg ssh.Config, command string) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, fakeSSHCall{cfg: cfg, cmd: command})
	f.mu.Unlock()
	if f.fn != nil {
		return f.fn(ctx, cfg, command)
	}
	return "", nil
}

func (f *fakeSSHPool) lastCall(t *testing.T) fakeSSHCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		t.Fatal("expected SSHPool call")
	}
	return f.calls[len(f.calls)-1]
}

type memBuf struct {
	mu     sync.Mutex
	cond   *sync.Cond
	buf    bytes.Buffer
	closed bool
}

func newMemBuf() *memBuf { b := &memBuf{}; b.cond = sync.NewCond(&b.mu); return b }

func (b *memBuf) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for b.buf.Len() == 0 && !b.closed {
		b.cond.Wait()
	}
	if b.buf.Len() == 0 {
		return 0, io.EOF
	}
	return b.buf.Read(p)
}

func (b *memBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return 0, io.ErrClosedPipe
	}
	n, err := b.buf.Write(p)
	b.cond.Broadcast()
	return n, err
}

func (b *memBuf) Close() error {
	b.mu.Lock()
	b.closed = true
	b.cond.Broadcast()
	b.mu.Unlock()
	return nil
}

type memConn struct{ r, w *memBuf }

func (c *memConn) Read(p []byte) (int, error)       { return c.r.Read(p) }
func (c *memConn) Write(p []byte) (int, error)      { return c.w.Write(p) }
func (c *memConn) Close() error                     { _ = c.r.Close(); return c.w.Close() }
func (c *memConn) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (c *memConn) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (c *memConn) SetDeadline(time.Time) error      { return nil }
func (c *memConn) SetReadDeadline(time.Time) error  { return nil }
func (c *memConn) SetWriteDeadline(time.Time) error { return nil }

// newSSHExitError builds an authentic *gossh.ExitError over an in-memory pipe (zero sockets/network).
func newSSHExitError(t *testing.T, status uint32) error {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519: %v", err)
	}
	signer, err := gossh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	srvCfg := &gossh.ServerConfig{NoClientAuth: true}
	srvCfg.AddHostKey(signer)
	a, b := newMemBuf(), newMemBuf()
	cConn, sConn := &memConn{r: a, w: b}, &memConn{r: b, w: a}
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		sc, chans, reqs, err := gossh.NewServerConn(sConn, srvCfg)
		if err != nil {
			return
		}
		defer sc.Close()
		go gossh.DiscardRequests(reqs)
		for nc := range chans {
			ch, chReqs, err := nc.Accept()
			if err != nil {
				return
			}
			for req := range chReqs {
				if req.Type == "exec" {
					if req.WantReply {
						_ = req.Reply(true, nil)
					}
					var p [4]byte
					binary.BigEndian.PutUint32(p[:], status)
					_, _ = ch.SendRequest("exit-status", false, p[:])
					_ = ch.Close()
					return
				}
			}
		}
	}()
	cc, chans, reqs, err := gossh.NewClientConn(cConn, "mem:22", &gossh.ClientConfig{User: "core", HostKeyCallback: gossh.InsecureIgnoreHostKey()})
	if err != nil {
		t.Fatalf("client handshake: %v", err)
	}
	client := gossh.NewClient(cc, chans, reqs)
	sess, err := client.NewSession()
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	runErr := sess.Run("probe")
	_ = sess.Close()
	_ = client.Close()
	_ = cConn.Close()
	_ = sConn.Close()
	<-srvDone
	var exitErr *gossh.ExitError
	if !errors.As(runErr, &exitErr) || exitErr.ExitStatus() != int(status) {
		t.Fatalf("got %v, want *gossh.ExitError(%d)", runErr, status)
	}
	return runErr
}

func TestSSHCommandRunnerFailClosedAndValidation(t *testing.T) {
	target := Target{Hostname: "host-1", Address: "10.0.0.10", SSHUser: "core"}
	var nilRunner *SSHCommandRunner
	if _, err := nilRunner.Run(context.Background(), target, "true"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("nil receiver = %v, want ErrUnavailable", err)
	}
	if _, err := NewSSHCommandRunner(nil, SSHRunnerOptions{}).Run(context.Background(), target, "true"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("nil pool = %v, want ErrUnavailable", err)
	}
	pool := &fakeSSHPool{}
	runner := NewSSHCommandRunner(pool, SSHRunnerOptions{})
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := runner.Run(canceled, target, "true"); !errors.Is(err, context.Canceled) || len(pool.calls) != 0 {
		t.Fatalf("canceled ctx = %v calls=%d", err, len(pool.calls))
	}
	for _, tc := range []struct {
		name   string
		target Target
		cmd    string
	}{
		{"empty address", Target{SSHUser: "SECRET_USER"}, "true"},
		{"whitespace address", Target{Address: "  ", SSHUser: "core"}, "true"},
		{"empty user", Target{Address: "10.0.0.10"}, "true"},
		{"empty cmd", Target{Address: "10.0.0.10", SSHUser: "core"}, "   "},
		{"negative port", Target{Address: "10.0.0.10", Port: -1, SSHUser: "core"}, "true"},
		{"port too high", Target{Address: "10.0.0.10", Port: 70000, SSHUser: "core"}, "true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := runner.Run(context.Background(), tc.target, tc.cmd)
			if !errors.Is(err, ErrValidation) || strings.Contains(err.Error(), "10.0.0.10") || strings.Contains(err.Error(), "SECRET_USER") {
				t.Fatalf("error = %v, want non-echoing ErrValidation", err)
			}
		})
	}
}

func TestSSHCommandRunnerConfigAndPolicyResolution(t *testing.T) {
	pool := &fakeSSHPool{fn: func(context.Context, ssh.Config, string) (string, error) { return "ok\n", nil }}
	target := Target{Hostname: "host-1", Address: " 10.0.0.20 ", SSHUser: " core "}

	res, err := NewSSHCommandRunner(pool, SSHRunnerOptions{}).Run(context.Background(), target, "echo ok")
	if err != nil || res.ExitCode != 0 || res.Stdout != "ok\n" {
		t.Fatalf("default Run = (%+v, %v)", res, err)
	}
	got := pool.lastCall(t).cfg
	if got.Host != "10.0.0.20" || got.User != "core" || got.Port != DefaultSSHPort || got.HostKeyPolicy != ssh.HostKeyPolicyAcceptNew || got.Timeout != defaultOperationTimeout || !strings.HasSuffix(got.KnownHostsFile, filepath.Join(".ssh", "known_hosts")) {
		t.Fatalf("default cfg = %+v", got)
	}

	for _, tc := range []struct {
		name            string
		opts            SSHRunnerOptions
		wantPol, wantKH string
	}{
		{"explicit strict", SSHRunnerOptions{HostKeyPolicy: ssh.HostKeyPolicyStrict, KnownHostsFile: "/etc/ssh/kh"}, ssh.HostKeyPolicyStrict, "/etc/ssh/kh"},
		{"explicit ignore", SSHRunnerOptions{HostKeyPolicy: ssh.HostKeyPolicyIgnore}, ssh.HostKeyPolicyIgnore, "/custom/kh"},
		{"invalid explicit fallback", SSHRunnerOptions{HostKeyPolicy: "bogus"}, ssh.HostKeyPolicyAcceptNew, "/custom/kh"},
		{"resolver strict", SSHRunnerOptions{ResolveHostKeyPolicy: func() string { return ssh.HostKeyPolicyStrict }}, ssh.HostKeyPolicyStrict, "/custom/kh"},
		{"resolver ignore", SSHRunnerOptions{ResolveHostKeyPolicy: func() string { return ssh.HostKeyPolicyIgnore }}, ssh.HostKeyPolicyIgnore, "/custom/kh"},
		{"resolver invalid fallback", SSHRunnerOptions{ResolveHostKeyPolicy: func() string { return "bad" }}, ssh.HostKeyPolicyAcceptNew, "/custom/kh"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			if tc.opts.ResolveHostKeyPolicy == nil {
				tc.opts.ResolveHostKeyPolicy = func() string { called = true; return ssh.HostKeyPolicyIgnore }
			}
			tc.opts.DefaultKnownHostsFile = func() string { return "/custom/kh" }
			if _, err := NewSSHCommandRunner(pool, tc.opts).Run(context.Background(), Target{Address: "10.0.0.21", Port: 2222, SSHUser: "admin"}, "id"); err != nil {
				t.Fatalf("Run: %v", err)
			}
			cfg := pool.lastCall(t).cfg
			if cfg.HostKeyPolicy != tc.wantPol || cfg.KnownHostsFile != tc.wantKH || cfg.Port != 2222 || (tc.opts.HostKeyPolicy != "" && called) {
				t.Fatalf("cfg = %+v called=%v, want pol=%q kh=%q", cfg, called, tc.wantPol, tc.wantKH)
			}
		})
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := NewSSHCommandRunner(pool, SSHRunnerOptions{Timeout: 20 * time.Second}).Run(ctx, target, "id"); err != nil {
		t.Fatalf("short deadline Run: %v", err)
	}
	if d := pool.lastCall(t).cfg.Timeout; d <= 0 || d > 2*time.Second {
		t.Fatalf("shortened timeout = %v, want (0, 2s]", d)
	}
}

func TestSSHCommandRunnerExitTranslationAndWorkflow(t *testing.T) {
	wrappedExit1 := fmt.Errorf("ssh command execution failed: %w (output: missing)", newSSHExitError(t, 1))
	pool := &fakeSSHPool{fn: func(_ context.Context, _ ssh.Config, command string) (string, error) {
		if command == "command -v sudo" || command == "command -v dnf" {
			return "/usr/bin/ok\n", nil
		}
		return "denied", wrappedExit1
	}}
	runner := NewSSHCommandRunner(pool, SSHRunnerOptions{HostKeyPolicy: ssh.HostKeyPolicyAcceptNew, KnownHostsFile: "/tmp/kh"})

	if res, err := runner.Run(context.Background(), Target{Address: "10.0.0.30", SSHUser: "core"}, "command -v python3"); err != nil || res.ExitCode != 1 {
		t.Fatalf("Run exit1 = (%+v, %v), want ExitCode=1", res, err)
	}
	wf := NewWorkflow(WorkflowOptions{Runner: runner})
	req := validRequest(t)
	prereq, err := wf.CheckAndStagePrerequisites(context.Background(), req)
	if err != nil || prereq.Capabilities != (Capabilities{Python3: false, Elevation: "sudo", PackageManager: "dnf"}) || len(prereq.Missing) != 1 || prereq.Missing[0] != "python3" || len(prereq.Steps) != 1 || prereq.Steps[0].Module != "ansible.builtin.dnf" {
		t.Fatalf("CheckAndStagePrerequisites = (%+v, %v)", prereq, err)
	}
	if _, err := wf.DeploySSHKey(context.Background(), req); !errors.Is(err, ErrCommandFailed) {
		t.Fatalf("DeploySSHKey non-zero = %v, want ErrCommandFailed", err)
	}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"dial failure", errors.New("dial tcp: connection refused")},
		{"exit missing", &gossh.ExitMissingError{}},
		{"context canceled", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool.fn = func(context.Context, ssh.Config, string) (string, error) { return "partial", tc.err }
			if got, err := runner.Run(context.Background(), Target{Address: "10.0.0.30", SSHUser: "core"}, "id"); !errors.Is(err, tc.err) || got != (CommandResult{}) {
				t.Fatalf("Run(%s) = (%+v, %v)", tc.name, got, err)
			}
		})
	}
}

type fakeHostStore struct {
	hosts             []hostcache.NodeRecord
	getErr, upsertErr error
	upserted          []hostcache.NodeRecord
}

func (f *fakeHostStore) GetAllHosts() ([]hostcache.NodeRecord, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	return append([]hostcache.NodeRecord(nil), f.hosts...), nil
}

func (f *fakeHostStore) UpsertHost(rec hostcache.NodeRecord) error {
	if f.upsertErr != nil {
		return f.upsertErr
	}
	f.upserted = append(f.upserted, rec)
	return nil
}

func TestHostCacheRegistrarFailClosedAndValidation(t *testing.T) {
	req := RegisterNodeRequest{Name: "node-a", Address: "10.0.0.5", SSHUser: "core"}
	var nilReg *HostCacheRegistrar
	if _, err := nilReg.Register(context.Background(), req); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("nil receiver = %v, want ErrUnavailable", err)
	}
	if _, err := NewHostCacheRegistrar(nil, HostCacheRegistrarOptions{}).Register(context.Background(), req); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("nil store = %v, want ErrUnavailable", err)
	}
	reg := NewHostCacheRegistrar(&fakeHostStore{}, HostCacheRegistrarOptions{})
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := reg.Register(canceled, req); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled = %v, want context.Canceled", err)
	}
	for _, tc := range []struct {
		name string
		req  RegisterNodeRequest
	}{
		{"empty name", RegisterNodeRequest{Address: "10.0.0.5", SSHUser: "core"}},
		{"empty address", RegisterNodeRequest{Name: "SECRET_NAME", SSHUser: "core"}},
		{"empty sshUser", RegisterNodeRequest{Name: "node-a", Address: "10.0.0.5"}},
		{"negative port", RegisterNodeRequest{Name: "node-a", Address: "10.0.0.5", Port: -2, SSHUser: "core"}},
		{"port too high", RegisterNodeRequest{Name: "node-a", Address: "10.0.0.5", Port: 65536, SSHUser: "core"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := reg.Register(context.Background(), tc.req); !errors.Is(err, ErrValidation) || strings.Contains(err.Error(), "SECRET_NAME") || strings.Contains(err.Error(), "10.0.0.5") {
				t.Fatalf("error = %v, want non-echoing ErrValidation", err)
			}
		})
	}
}

func TestHostCacheRegistrarSQLiteLifecycle(t *testing.T) {
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts.sqlite"))
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	defer store.Close()

	var added []hostcache.NodeRecord
	reg := NewHostCacheRegistrar(store, HostCacheRegistrarOptions{
		Now:         func() time.Time { return time.UnixMilli(1700000123456) },
		OnNodeAdded: func(rec hostcache.NodeRecord) { added = append(added, rec) },
	})
	got1, err := reg.Register(context.Background(), RegisterNodeRequest{Name: "worker-1 prod", Address: "100.64.10.5", SSHUser: "core"})
	if err != nil || got1.ID != "node-1700000123456" || got1.Port != DefaultSSHPort || !got1.Registered || len(added) != 1 {
		t.Fatalf("Register CGNAT = (%+v, %v, added=%d)", got1, err, len(added))
	}
	if p, ok, err := store.GetHostByID(got1.ID); err != nil || !ok || p.Status != "unmonitored" || p.ShortName != "worker-1" || p.TailscaleIP != "100.64.10.5" || p.Port != 22 || p.SSHUser != "core" {
		t.Fatalf("persisted = (%+v, %v, %v)", p, ok, err)
	}
	if all, err := store.GetAllHosts(); err != nil || len(all) != 1 {
		t.Fatalf("GetAllHosts = (%d, %v)", len(all), err)
	}

	gotLAN, err := NewHostCacheRegistrar(store, HostCacheRegistrarOptions{NewID: func() string { return "node-lan-1" }}).
		Register(context.Background(), RegisterNodeRequest{Name: "lan-box", Address: "192.168.1.50", Port: 2222, SSHUser: "admin"})
	if err != nil {
		t.Fatalf("Register LAN: %v", err)
	}
	if r, ok, err := store.GetHostByID(gotLAN.ID); err != nil || !ok || r.TailscaleIP != "" || r.Status != "unmonitored" || r.Port != 2222 {
		t.Fatalf("lanRec = (%+v, %v, %v)", r, ok, err)
	}

	richJSON := json.RawMessage(`{"id":"node-1700000123456","name":"worker-1 prod","shortName":"worker-1","group":"compute","folder":"rack-a","ip":"100.64.10.5","port":22,"sshUser":"core","tailscaleIp":"100.64.10.5","tailscaleHost":"worker-1.ts.net","status":"online","vaultSecretId":"vault-ssh-1","specs":{"cores":16},"tags":["prod","gpu"],"osDescription":"Fedora 41"}`)
	if err := store.UpsertHost(hostcache.NodeRecord{ID: got1.ID, VaultSecretID: "vault-ssh-1", NodeJSON: richJSON}); err != nil {
		t.Fatalf("seed rich host: %v", err)
	}
	if updated, err := reg.Register(context.Background(), RegisterNodeRequest{Name: "worker-1 updated", Address: "100.64.10.5", Port: 2200, SSHUser: "ops"}); err != nil || updated.ID != got1.ID || updated.Port != 2200 || updated.SSHUser != "ops" {
		t.Fatalf("re-register = (%+v, %v)", updated, err)
	}
	after, ok, err := store.GetHostByID(got1.ID)
	if err != nil || !ok || after.Name != "worker-1 updated" || after.ShortName != "worker-1" || after.Port != 2200 || after.SSHUser != "ops" || after.Group != "compute" || after.Folder != "rack-a" || after.VaultSecretID != "vault-ssh-1" || after.TailscaleHost != "worker-1.ts.net" || after.Status != "online" {
		t.Fatalf("after = (%+v, %v, %v)", after, ok, err)
	}
	var rawObj map[string]any
	if err := json.Unmarshal(after.NodeJSON, &rawObj); err != nil || rawObj["osDescription"] != "Fedora 41" || rawObj["specs"] == nil || rawObj["tags"] == nil {
		t.Fatalf("extra NodeJSON keys lost: %v (%v)", rawObj, err)
	}
}

func TestHostCacheRegistrarWorkflowAPIErrorsAndFallbackJSON(t *testing.T) {
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "api.sqlite"))
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	defer store.Close()

	mux := newAPIMux(NewWorkflow(WorkflowOptions{Registrar: NewHostCacheRegistrar(store, HostCacheRegistrarOptions{})}))
	req := validRequest(t)
	rec := doRequest(mux, http.MethodPost, "/api/onboarding/register", requestJSON(t, req))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST register = %d %s", rec.Code, rec.Body.String())
	}
	body := decodeJSON(t, rec)
	id, _ := body["id"].(string)
	if body["success"] != true || body["registered"] != true || id == "" {
		t.Fatalf("register body = %v", body)
	}
	if stored, ok, err := store.GetHostByID(id); err != nil || !ok || stored.IP != req.Address || stored.SSHUser != req.SSHUser {
		t.Fatalf("stored = (%+v, %v, %v)", stored, ok, err)
	}

	fake := &fakeHostStore{hosts: []hostcache.NodeRecord{
		{ID: "node-ci", Name: "Worker-CI", IP: "10.1.1.1", Group: "g1", Status: "online", NodeJSON: json.RawMessage("{invalid")},
		{ID: "node-empty", Name: "Worker-Empty", IP: "10.1.1.2", Status: "online"},
	}}
	fakeReg := NewHostCacheRegistrar(fake, HostCacheRegistrarOptions{})
	if got, err := fakeReg.Register(context.Background(), RegisterNodeRequest{Name: "worker-ci", Address: "10.2.2.2", SSHUser: "core"}); err != nil || got.ID != "node-ci" || fake.upserted[0].NodeJSON != nil || fake.upserted[0].Group != "g1" {
		t.Fatalf("case-insensitive invalid JSON = (%+v, %v)", got, err)
	}
	if got, err := fakeReg.Register(context.Background(), RegisterNodeRequest{Name: "worker-empty", Address: "10.2.2.3", SSHUser: "core"}); err != nil || got.ID != "node-empty" || fake.upserted[1].NodeJSON != nil {
		t.Fatalf("empty JSON = (%+v, %v)", got, err)
	}

	hookCalled := false
	errStore := &fakeHostStore{getErr: errors.New("sqlite busy")}
	errReg := NewHostCacheRegistrar(errStore, HostCacheRegistrarOptions{OnNodeAdded: func(hostcache.NodeRecord) { hookCalled = true }})
	if _, err := NewWorkflow(WorkflowOptions{Registrar: errReg}).RegisterHost(context.Background(), req); !errors.Is(err, ErrRegistration) {
		t.Fatalf("GetAllHosts error = %v, want ErrRegistration", err)
	}
	errStore.getErr, errStore.upsertErr = nil, errors.New("disk full")
	if _, err := NewWorkflow(WorkflowOptions{Registrar: errReg}).RegisterHost(context.Background(), req); !errors.Is(err, ErrRegistration) || hookCalled {
		t.Fatalf("UpsertHost error = %v hookCalled=%v", err, hookCalled)
	}
}

package tailscale

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

type stubRunner struct {
	out  string
	err  error
	cmds []string
}

func (r *stubRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	r.cmds = append(r.cmds, cmd)
	return r.out, r.err
}

func TestReadReportsLiveOverrides(t *testing.T) {
	withSettingsStore(t)
	t.Setenv("TS_AUTHKEY", "")

	p := New(WithHostname("atc-read"))
	facts := plugin.HostFacts{
		HostRoute: "100.64.0.1",
		Overrides: map[string]string{"port": "2222", "user": "core"},
	}
	runner := &stubRunner{out: "Linux 6.12\n"}

	raw, err := p.Read(context.Background(), runner, facts)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	conn := raw.(map[string]any)["connection"].(map[string]any)
	if conn["port"] != 2222 || conn["user"] != "core" {
		t.Fatalf("connection payload = %+v", conn)
	}
	if conn["hostname"] != "atc-read" {
		t.Fatalf("hostname = %v", conn["hostname"])
	}
	if conn["probeOutput"] != "Linux 6.12" {
		t.Fatalf("probeOutput = %q", conn["probeOutput"])
	}
	if len(runner.cmds) != 1 || runner.cmds[0] != "uname -s -r" {
		t.Fatalf("commands = %v", runner.cmds)
	}
}

func TestReadFallsBackToDefaultsForInvalidOverrides(t *testing.T) {
	withSettingsStore(t)
	t.Setenv("TS_AUTHKEY", "")

	p := New()
	facts := plugin.HostFacts{
		HostRoute: "100.64.0.1",
		Overrides: map[string]string{"port": "not-a-port", "user": ""},
	}
	raw, err := p.Read(context.Background(), &stubRunner{}, facts)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	conn := raw.(map[string]any)["connection"].(map[string]any)
	if conn["port"] != 22 || conn["user"] != "root" {
		t.Fatalf("connection payload = %+v", conn)
	}

	// Port 0 is not a valid override either.
	raw, err = p.Read(context.Background(), &stubRunner{}, plugin.HostFacts{
		HostRoute: "100.64.0.1",
		Overrides: map[string]string{"port": "0"},
	})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if conn := raw.(map[string]any)["connection"].(map[string]any); conn["port"] != 22 {
		t.Fatalf("port = %v, want the default", conn["port"])
	}
}

func TestReadPropagatesRunnerAndConnectionErrors(t *testing.T) {
	withSettingsStore(t)
	t.Setenv("TS_AUTHKEY", "")

	p := New()
	if _, err := p.Read(context.Background(), &stubRunner{err: errors.New("exec boom")}, plugin.HostFacts{HostRoute: "100.64.0.1"}); err == nil {
		t.Fatal("Read succeeded although the runner failed")
	}

	// No runner supplied and no host route: NewRunner fails loudly.
	if _, err := p.Read(context.Background(), nil, plugin.HostFacts{}); err == nil || !strings.Contains(err.Error(), "hostRoute is required") {
		t.Fatalf("Read without a route = %v", err)
	}
}

func TestProbeReportsOnlineUnreachableAndOffline(t *testing.T) {
	withSettingsStore(t)
	t.Setenv("TS_AUTHKEY", "")
	p := New()
	facts := plugin.HostFacts{HostRoute: "100.64.0.1"}

	online, err := p.Probe(context.Background(), &stubRunner{out: "ATC_TAILSCALE_PROBE\n"}, facts)
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !online.Detected || online.Status != "ONLINE" || online.Details != "ATC_TAILSCALE_PROBE" {
		t.Fatalf("online detection = %+v", online)
	}

	unreachable, err := p.Probe(context.Background(), &stubRunner{err: errors.New("ssh refused")}, facts)
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if unreachable.Detected || unreachable.Status != "UNREACHABLE" || unreachable.Error == "" {
		t.Fatalf("unreachable detection = %+v", unreachable)
	}

	// Without a runner and without a route the plugin reports OFFLINE rather
	// than returning an error.
	offline, err := p.Probe(context.Background(), nil, plugin.HostFacts{})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if offline.Detected || offline.Status != "OFFLINE" || offline.Error == "" {
		t.Fatalf("offline detection = %+v", offline)
	}
}

func TestRunCommandErrors(t *testing.T) {
	if _, err := (&Runner{}).RunCommand(context.Background(), "echo hi"); err == nil {
		t.Fatal("RunCommand succeeded with a nil client")
	}

	client, _ := newStubSSHClient(t)
	if _, err := (&Runner{client: client}).RunCommand(context.Background(), "echo hi"); err == nil {
		t.Fatal("RunCommand succeeded although a session cannot be opened")
	}
}

func TestGetClientReturnsCachedLiveClient(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", t.TempDir()+"/absent")

	p := New()
	facts := plugin.HostFacts{
		HostRoute: "100.64.0.1",
		Overrides: map[string]string{"user": "root", "port": "22"},
	}
	_, credentialID, err := authMethodsForHost(facts)
	if err != nil {
		t.Fatalf("authMethodsForHost: %v", err)
	}
	cached, _ := newStubSSHClient(t)
	p.clients[fmt.Sprintf("root@100.64.0.1:22#%s", credentialID)] = cached

	got, err := p.GetClient(facts)
	if err != nil {
		t.Fatalf("GetClient: %v", err)
	}
	if got != cached {
		t.Fatal("GetClient did not return the pooled client")
	}
}

func TestGetClientReportsDialFailure(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", t.TempDir()+"/absent")
	t.Setenv("HOME", t.TempDir())

	p := New()
	p.SetDialer(failingDialer{err: errors.New("dial boom")})

	_, err := p.GetClient(plugin.HostFacts{HostRoute: "100.64.0.1"})
	if err == nil || !strings.Contains(err.Error(), "tailscale dial to") {
		t.Fatalf("GetClient error = %v", err)
	}
}

func TestGetClientReportsHandshakeFailure(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", t.TempDir()+"/absent")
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
			// Close immediately: the SSH version exchange cannot complete.
			_ = conn.Close()
		}
	}()

	p := New()
	p.SetDialer(directDialer{})
	host, port, _ := net.SplitHostPort(ln.Addr().String())

	_, err = p.GetClient(plugin.HostFacts{
		HostRoute: host,
		Overrides: map[string]string{"port": port},
	})
	if err == nil || !strings.Contains(err.Error(), "tailscale ssh handshake failed") {
		t.Fatalf("GetClient error = %v", err)
	}
}

func TestCompileTaskResolvesActionFromParams(t *testing.T) {
	p := New()
	spec, err := p.CompileTask(context.Background(), plugin.HostFacts{}, newapi.TaskRequest{
		Params: map[string]any{"action": "verify_connection"},
	})
	if err != nil {
		t.Fatalf("CompileTask: %v", err)
	}
	if len(spec.Steps) != 1 || spec.Steps[0].Module != "ansible.builtin.ping" {
		t.Fatalf("spec = %+v", spec)
	}

	if _, err := p.CompileTask(context.Background(), plugin.HostFacts{}, newapi.TaskRequest{}); err == nil {
		t.Fatal("CompileTask succeeded without an action")
	}
}

func TestCompileVariants(t *testing.T) {
	p := New()

	spec, err := p.Compile(plugin.HostFacts{}, "enable_tailscale_ssh", map[string]any{"enabled": false})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if spec.Steps[0].Params["cmd"] != "tailscale set --ssh=false" {
		t.Fatalf("cmd = %v", spec.Steps[0].Params["cmd"])
	}

	spec, err = p.Compile(plugin.HostFacts{}, "restart_tailscaled", nil)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if spec.Steps[0].Params["name"] != "tailscaled.service" {
		t.Fatalf("service = %v", spec.Steps[0].Params["name"])
	}

	if _, err := p.Compile(plugin.HostFacts{}, "unknown_action", nil); err == nil {
		t.Fatal("Compile succeeded for an unknown action")
	}
}

func TestValidateActionRejectsDashPrefixedService(t *testing.T) {
	p := New()
	err := p.ValidateAction(plugin.HostFacts{}, "restart_tailscaled", map[string]any{"service": "-evil"})
	if err == nil || !strings.Contains(err.Error(), "must not start with") {
		t.Fatalf("ValidateAction error = %v", err)
	}
}

func TestEffectiveSettingsHonoursExplicitStateDir(t *testing.T) {
	withSettingsStore(t)
	t.Setenv("TS_AUTHKEY", "")

	dir := nonTmpDir(t)
	cfg := New(WithStateDir(dir)).effectiveSettings()
	if cfg.StateDir != dir {
		t.Fatalf("StateDir = %q, want the explicit option %q", cfg.StateDir, dir)
	}
}

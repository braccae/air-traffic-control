package winrm

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/secrets"
	"air-traffic-control/backend/pkg/winshell"
)

func TestMeta(t *testing.T) {
	p := New()
	meta := p.Meta()
	if meta.ID != PluginID || meta.Kind != plugin.KindConnection || meta.Name != "winrm" {
		t.Fatalf("unexpected meta: %+v", meta)
	}
}

func TestCompatible(t *testing.T) {
	p := New()
	tests := []struct {
		name string
		h    plugin.HostFacts
		want bool
	}{
		{"windows node", plugin.HostFacts{OSFamily: "windows"}, true},
		{"explicit winrm connection", plugin.HostFacts{OSFamily: "linux", ActiveConnection: PluginID}, true},
		{"linux node with ssh", plugin.HostFacts{OSFamily: "linux", ActiveConnection: "connection/ssh"}, false},
		{"windows node pinned to ssh", plugin.HostFacts{OSFamily: "windows", ActiveConnection: "connection/ssh"}, false},
		{"router switch", plugin.HostFacts{OSFamily: "router_switch", ActiveConnection: "connection/ssh"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := p.Compatible(tt.h); got != tt.want {
				t.Fatalf("Compatible = %v, want %v", got, tt.want)
			}
		})
	}
}

// fakeSecretResolver records the requested vault variable name.
func fakeSecretResolver(sec secrets.Secret, err error, got *string) func(context.Context, string) (secrets.Secret, error) {
	return func(_ context.Context, name string) (secrets.Secret, error) {
		if got != nil {
			*got = name
		}
		return sec, err
	}
}

func TestResolveSettings(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		p := New()
		p.getenv = func(string) string { return "" }
		h := plugin.HostFacts{
			HostRoute: "10.0.0.5",
			OSFamily:  "windows",
			Overrides: map[string]string{OverridePassword: "s3cret"},
		}
		s, err := p.resolveSettings(context.Background(), h)
		if err != nil {
			t.Fatalf("resolveSettings: %v", err)
		}
		if s.Host != "10.0.0.5" || s.Port != DefaultPort || s.User != DefaultUser {
			t.Fatalf("unexpected defaults: %+v", s)
		}
		if s.HTTPS || s.Insecure || s.AuthMethod != AuthNTLM {
			t.Fatalf("unexpected transport defaults: %+v", s)
		}
		if s.Timeout != DefaultTimeoutSeconds*time.Second {
			t.Fatalf("timeout = %v", s.Timeout)
		}
		if s.Password != "s3cret" {
			t.Fatalf("password not resolved")
		}
	})

	t.Run("port 5986 implies https", func(t *testing.T) {
		p := New()
		h := plugin.HostFacts{
			HostRoute: "win.example",
			Overrides: map[string]string{OverrideWinRMPort: "5986", OverridePassword: "pw"},
		}
		s, err := p.resolveSettings(context.Background(), h)
		if err != nil {
			t.Fatalf("resolveSettings: %v", err)
		}
		if !s.HTTPS || s.Port != 5986 {
			t.Fatalf("expected https on 5986, got %+v", s)
		}
	})

	t.Run("explicit http override wins over 5986", func(t *testing.T) {
		p := New()
		h := plugin.HostFacts{
			HostRoute: "win.example",
			Overrides: map[string]string{
				OverrideWinRMPort:  "5986",
				OverrideWinRMHTTPS: "false",
				OverridePassword:   "pw",
			},
		}
		s, err := p.resolveSettings(context.Background(), h)
		if err != nil {
			t.Fatalf("resolveSettings: %v", err)
		}
		if s.HTTPS {
			t.Fatalf("expected explicit http override to win, got %+v", s)
		}
	})

	t.Run("tls and timeout overrides", func(t *testing.T) {
		p := New()
		h := plugin.HostFacts{
			HostRoute: "win.example",
			Overrides: map[string]string{
				OverridePassword:     "pw",
				OverrideWinRMTLS:     "false",
				overrideConnectTOKey: "90s",
				OverrideUser:         "svc-atc",
			},
		}
		s, err := p.resolveSettings(context.Background(), h)
		if err != nil {
			t.Fatalf("resolveSettings: %v", err)
		}
		if !s.Insecure {
			t.Fatalf("expected insecure TLS, got %+v", s)
		}
		if s.Timeout != 90*time.Second {
			t.Fatalf("timeout = %v", s.Timeout)
		}
		if s.User != "svc-atc" {
			t.Fatalf("user = %q", s.User)
		}
	})

	t.Run("password from environment", func(t *testing.T) {
		p := New()
		p.getenv = func(name string) string {
			if name == "ATC_WINRM_PASSWORD" {
				return "from-env"
			}
			return ""
		}
		h := plugin.HostFacts{HostRoute: "win", Overrides: map[string]string{OverridePasswordEnv: "ATC_WINRM_PASSWORD"}}
		s, err := p.resolveSettings(context.Background(), h)
		if err != nil {
			t.Fatalf("resolveSettings: %v", err)
		}
		if s.Password != "from-env" {
			t.Fatalf("password = %q", s.Password)
		}
	})

	t.Run("missing environment variable fails loudly", func(t *testing.T) {
		p := New()
		p.getenv = func(string) string { return "" }
		h := plugin.HostFacts{HostRoute: "win", Overrides: map[string]string{OverridePasswordEnv: "ATC_MISSING"}}
		if _, err := p.resolveSettings(context.Background(), h); err == nil || !strings.Contains(err.Error(), "ATC_MISSING") {
			t.Fatalf("expected a missing environment error, got %v", err)
		}
	})

	t.Run("vault secret password", func(t *testing.T) {
		p := New()
		var asked string
		p.resolveSecret = fakeSecretResolver(secrets.Secret{Name: "win_admin", Kind: secrets.KindPassword, Value: "vault-pw"}, nil, &asked)
		h := plugin.HostFacts{HostRoute: "win", Overrides: map[string]string{OverrideVaultSecret: "win_admin"}}
		s, err := p.resolveSettings(context.Background(), h)
		if err != nil {
			t.Fatalf("resolveSettings: %v", err)
		}
		if s.Password != "vault-pw" || asked != "win_admin" {
			t.Fatalf("password = %q, asked = %q", s.Password, asked)
		}
	})

	t.Run("vault private key is rejected", func(t *testing.T) {
		p := New()
		p.resolveSecret = fakeSecretResolver(secrets.Secret{Kind: secrets.KindPrivateKey, Value: "-----BEGIN OPENSSH PRIVATE KEY-----"}, nil, nil)
		h := plugin.HostFacts{HostRoute: "win", Overrides: map[string]string{OverrideVaultSecret: "ssh_key"}}
		if _, err := p.resolveSettings(context.Background(), h); err == nil || !strings.Contains(err.Error(), "private key") {
			t.Fatalf("expected a private key rejection, got %v", err)
		}
	})

	t.Run("vault error propagates", func(t *testing.T) {
		p := New()
		p.resolveSecret = fakeSecretResolver(secrets.Secret{}, errors.New("vault locked"), nil)
		h := plugin.HostFacts{HostRoute: "win", Overrides: map[string]string{OverrideVaultSecret: "win_admin"}}
		if _, err := p.resolveSettings(context.Background(), h); err == nil || !strings.Contains(err.Error(), "vault locked") {
			t.Fatalf("expected the vault error, got %v", err)
		}
	})

	t.Run("no credential fails loudly", func(t *testing.T) {
		p := New()
		h := plugin.HostFacts{HostRoute: "win"}
		if _, err := p.resolveSettings(context.Background(), h); err == nil || !strings.Contains(err.Error(), "no WinRM credential") {
			t.Fatalf("expected a missing credential error, got %v", err)
		}
	})

	t.Run("missing host route", func(t *testing.T) {
		p := New()
		if _, err := p.resolveSettings(context.Background(), plugin.HostFacts{Overrides: map[string]string{OverridePassword: "pw"}}); err == nil {
			t.Fatal("expected a hostRoute error")
		}
	})

	t.Run("certificate auth is unsupported", func(t *testing.T) {
		p := New()
		h := plugin.HostFacts{HostRoute: "win", Overrides: map[string]string{OverridePassword: "pw", OverrideAuthMethod: "certificate"}}
		if _, err := p.resolveSettings(context.Background(), h); err == nil || !strings.Contains(err.Error(), "certificate") {
			t.Fatalf("expected an unsupported certificate error, got %v", err)
		}
	})
}

func TestTransportFor(t *testing.T) {
	tests := []struct {
		name    string
		auth    string
		realm   string
		config  string
		wantNil bool
		wantErr bool
	}{
		{name: "basic", auth: AuthBasic, wantNil: true},
		{name: "ntlm", auth: AuthNTLM},
		{name: "credssp", auth: AuthCredSSP},
		{name: "kerberos with settings", auth: AuthKerberos, realm: "EXAMPLE.COM", config: "/etc/krb5.conf"},
		{name: "kerberos missing settings", auth: AuthKerberos, wantErr: true},
		{name: "unknown", auth: "nope", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := Settings{AuthMethod: tt.auth, KerberosRealm: tt.realm, KerberosConfig: tt.config, Host: "win", Port: 5985, User: "u", Password: "p"}
			decorator, err := transportFor(s)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatalf("transportFor: %v", err)
			}
			if tt.wantNil {
				if decorator != nil {
					t.Fatal("expected the default basic transport")
				}
				return
			}
			if decorator == nil {
				t.Fatal("expected a transport decorator")
			}
			if decorator() == nil {
				t.Fatal("transport decorator returned nil")
			}
		})
	}
}

// fakeExecutor is an offline stand-in for the WinRM client.
type fakeExecutor struct {
	command string
	stdout  string
	stderr  string
	exit    int
	err     error
}

func (f *fakeExecutor) RunWithContextWithInput(_ context.Context, command string, stdout, stderr io.Writer, _ io.Reader) (int, error) {
	f.command = command
	_, _ = io.WriteString(stdout, f.stdout)
	_, _ = io.WriteString(stderr, f.stderr)
	return f.exit, f.err
}

func TestRunnerRunPowerShellEncodesScript(t *testing.T) {
	exec := &fakeExecutor{stdout: "out", stderr: "warn", exit: 0}
	r := &Runner{exec: exec}

	script := `$name = "vm 'one'"; Get-VM -Name $name | Select-Object Name | ConvertTo-Json -Compress`
	res, err := r.RunPowerShell(context.Background(), script)
	if err != nil {
		t.Fatalf("RunPowerShell: %v", err)
	}
	if res.Stdout != "out" || res.Stderr != "warn" || res.ExitCode != 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
	decoded, err := winshell.DecodeCommand(exec.command)
	if err != nil {
		t.Fatalf("command is not an encoded powershell invocation: %v (%q)", err, exec.command)
	}
	if decoded != script {
		t.Fatalf("decoded script = %q, want %q", decoded, script)
	}
}

func TestRunnerRunCommandNonZeroExit(t *testing.T) {
	r := &Runner{exec: &fakeExecutor{stdout: "partial", stderr: "boom", exit: 3}}
	out, err := r.RunCommand(context.Background(), "Get-Service missing")
	if err == nil || !strings.Contains(err.Error(), "code 3") {
		t.Fatalf("expected an exit code error, got %v", err)
	}
	if out != "partial\nboom" {
		t.Fatalf("out = %q", out)
	}
}

func TestRunnerRunCommandTransportError(t *testing.T) {
	r := &Runner{exec: &fakeExecutor{err: errors.New("connection reset")}}
	if _, err := r.RunCommand(context.Background(), "Get-Date"); err == nil || !strings.Contains(err.Error(), "connection reset") {
		t.Fatalf("expected the transport error, got %v", err)
	}
}

func TestRunnerNilExecutor(t *testing.T) {
	r := &Runner{}
	if _, err := r.RunCommand(context.Background(), "Get-Date"); err == nil {
		t.Fatal("expected a nil executor error")
	}
}

func TestNewRunnerUsesExecutorFactory(t *testing.T) {
	p := New()
	p.newExecutor = func(h plugin.HostFacts) (executor, error) {
		return &fakeExecutor{stdout: "hello"}, nil
	}
	runner, err := p.NewRunner(plugin.HostFacts{HostRoute: "win"})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	out, err := runner.RunCommand(context.Background(), "Write-Output hello")
	if err != nil {
		t.Fatalf("RunCommand: %v", err)
	}
	if out != "hello" {
		t.Fatalf("out = %q", out)
	}
}

func TestNewRunnerPropagatesFactoryError(t *testing.T) {
	p := New()
	p.newExecutor = func(plugin.HostFacts) (executor, error) { return nil, errors.New("no credential") }
	if _, err := p.NewRunner(plugin.HostFacts{HostRoute: "win"}); err == nil || !strings.Contains(err.Error(), "no credential") {
		t.Fatalf("expected the factory error, got %v", err)
	}
}

// fakePluginRunner is an offline plugin.Runner + winshell.PowerShellRunner.
type fakePluginRunner struct {
	command string
	result  winshell.Result
	err     error
}

func (f *fakePluginRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	f.command = cmd
	return f.result.Stdout, f.err
}

func (f *fakePluginRunner) RunPowerShell(_ context.Context, script string) (winshell.Result, error) {
	f.command = script
	return f.result, f.err
}

func TestProbe(t *testing.T) {
	p := New()
	t.Run("online", func(t *testing.T) {
		r := &fakePluginRunner{result: winshell.Result{Stdout: "5.1.20348.1\n"}}
		det, err := p.Probe(context.Background(), r, plugin.HostFacts{OSFamily: "windows"})
		if err != nil {
			t.Fatalf("Probe: %v", err)
		}
		if !det.Detected || det.Status != "ONLINE" || !strings.Contains(det.Details, "5.1") {
			t.Fatalf("unexpected detection: %+v", det)
		}
		if !strings.Contains(r.command, "PSVersion") {
			t.Fatalf("probe did not ask for the PowerShell version: %q", r.command)
		}
	})

	t.Run("unreachable", func(t *testing.T) {
		r := &fakePluginRunner{err: errors.New("winrm dial timeout")}
		det, err := p.Probe(context.Background(), r, plugin.HostFacts{OSFamily: "windows"})
		if err != nil {
			t.Fatalf("Probe: %v", err)
		}
		if det.Detected || det.Status != "UNREACHABLE" || !strings.Contains(det.Error, "dial timeout") {
			t.Fatalf("unexpected detection: %+v", det)
		}
	})
}

func TestRead(t *testing.T) {
	p := New()
	payload := `{"computerName":"WIN-DC01","caption":"Microsoft Windows Server 2022 Standard","version":"10.0.20348","build":"20348","psVersion":"5.1.20348.1","isAdmin":true}`
	r := &fakePluginRunner{result: winshell.Result{Stdout: payload}}
	data, err := p.Read(context.Background(), r, plugin.HostFacts{HostRoute: "10.0.0.5", Overrides: map[string]string{OverrideWinRMPort: "5986"}})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	root, ok := data.(map[string]any)
	if !ok {
		t.Fatalf("unexpected payload type %T", data)
	}
	info, ok := root["winrm"].(map[string]any)
	if !ok {
		t.Fatalf("missing winrm payload: %+v", root)
	}
	if info["computerName"] != "WIN-DC01" || info["status"] != "ONLINE" || info["isAdmin"] != true {
		t.Fatalf("unexpected payload: %+v", info)
	}
	if info["port"] != 5986 || info["https"] != true {
		t.Fatalf("port/https not reflected: %+v", info)
	}
	if _, leaked := info["password"]; leaked {
		t.Fatal("Read must never expose the password")
	}
	if _, warned := info["warning"]; warned {
		t.Fatalf("admin session must not warn: %+v", info)
	}
}

func TestReadWarnsWhenNotAdmin(t *testing.T) {
	p := New()
	r := &fakePluginRunner{result: winshell.Result{Stdout: `{"computerName":"WIN","psVersion":"5.1","isAdmin":false}`}}
	data, err := p.Read(context.Background(), r, plugin.HostFacts{HostRoute: "10.0.0.5"})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	info := data.(map[string]any)["winrm"].(map[string]any)
	warning, _ := info["warning"].(string)
	if !strings.Contains(warning, "Administrators") {
		t.Fatalf("expected an administrator warning, got %+v", info)
	}
}

func TestReadFailsOnGarbageOutput(t *testing.T) {
	p := New()
	r := &fakePluginRunner{result: winshell.Result{Stdout: "not json"}}
	if _, err := p.Read(context.Background(), r, plugin.HostFacts{HostRoute: "10.0.0.5"}); err == nil {
		t.Fatal("expected a parse error")
	}
}

func TestCompile(t *testing.T) {
	p := New()
	h := plugin.HostFacts{OSFamily: "windows", HostRoute: "win"}
	tests := []struct {
		name       string
		action     string
		opts       map[string]any
		wantModule string
		wantErr    bool
	}{
		{name: "test connection", action: "test_connection", wantModule: "ansible.windows.win_ping"},
		{name: "gather facts", action: "gather_facts", opts: map[string]any{"filter": "ansible_os_family"}, wantModule: "ansible.builtin.setup"},
		{name: "unsupported", action: "explode", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec, err := p.Compile(h, tt.action, tt.opts)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatalf("Compile: %v", err)
			}
			if len(spec.Steps) != 1 || spec.Steps[0].Module != tt.wantModule {
				t.Fatalf("unexpected steps: %+v", spec.Steps)
			}
		})
	}
}

func TestContextMenuEntries(t *testing.T) {
	p := New()
	entries := p.ContextMenuEntries(context.Background(), plugin.HostFacts{OSFamily: "windows", ActiveConnection: PluginID})
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %+v", entries)
	}
	if got := p.ContextMenuEntries(context.Background(), plugin.HostFacts{OSFamily: "linux", ActiveConnection: "connection/ssh"}); len(got) != 0 {
		t.Fatalf("expected no entries for a linux ssh host, got %+v", got)
	}
}

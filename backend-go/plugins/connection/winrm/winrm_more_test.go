package winrm

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/secrets"
)

func TestMetadataAccessors(t *testing.T) {
	p := New()

	req := p.Requirements()
	if len(req.ControllerCollections) != 1 || req.ControllerCollections[0] != "ansible.windows" {
		t.Fatalf("unexpected requirements: %+v", req)
	}

	sched := p.CollectionSchedule()
	if sched.Interval <= 0 || sched.Interval != sched.TTL {
		t.Fatalf("unexpected schedule: %+v", sched)
	}

	schema := p.CollectionSchema()
	if schema.Version != "v2" || schema.RootKey != "winrm" || schema.Description == "" {
		t.Fatalf("unexpected schema: %+v", schema)
	}

	page := p.SettingsPage()
	if page.ID != SettingsPageID {
		t.Fatalf("SettingsPage ID = %q, want %q", page.ID, SettingsPageID)
	}

	actions := p.Actions()
	mgmt := p.ManagementActions()
	if len(actions) != len(mgmt) || len(actions) != 2 {
		t.Fatalf("actions = %d, management actions = %d", len(actions), len(mgmt))
	}
	for i, a := range actions {
		if a.Name != mgmt[i].Name {
			t.Fatalf("action %d = %q, want %q", i, a.Name, mgmt[i].Name)
		}
	}
}

func TestSettingsScheme(t *testing.T) {
	if got := (Settings{HTTPS: true}).scheme(); got != "https" {
		t.Fatalf("scheme = %q, want https", got)
	}
	if got := (Settings{}).scheme(); got != "http" {
		t.Fatalf("scheme = %q, want http", got)
	}
}

func TestParseOverrideBoolUnparsable(t *testing.T) {
	h := plugin.HostFacts{Overrides: map[string]string{OverrideWinRMHTTPS: "definitely-not-a-bool"}}
	if v, ok := parseOverrideBool(h, OverrideWinRMHTTPS); ok || v {
		t.Fatalf("expected an unparsable override to be ignored, got %v, %v", v, ok)
	}
}

func TestNormalizeAuthMethodBranches(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		fallback string
		want     string
		wantErr  bool
	}{
		{name: "empty uses fallback", raw: "  ", fallback: AuthCredSSP, want: AuthCredSSP},
		{name: "ntlm", raw: "NTLM", fallback: AuthBasic, want: AuthNTLM},
		{name: "negotiate", raw: "negotiate", fallback: AuthBasic, want: AuthNTLM},
		{name: "basic", raw: "Basic", fallback: AuthNTLM, want: AuthBasic},
		{name: "plaintext", raw: "plaintext", fallback: AuthNTLM, want: AuthBasic},
		{name: "kerberos", raw: "Kerberos", fallback: AuthNTLM, want: AuthKerberos},
		{name: "krb5", raw: "krb5", fallback: AuthNTLM, want: AuthKerberos},
		{name: "credssp", raw: "CredSSP", fallback: AuthNTLM, want: AuthCredSSP},
		{name: "certificate is rejected", raw: "certificate", fallback: AuthNTLM, wantErr: true},
		{name: "ssh-style value falls back", raw: "publickey", fallback: AuthNTLM, want: AuthNTLM},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := normalizeAuthMethod(tt.raw, tt.fallback)
			if tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), "certificate") {
					t.Fatalf("expected a certificate error, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("normalizeAuthMethod: %v", err)
			}
			if got != tt.want {
				t.Fatalf("normalizeAuthMethod(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

func TestResolveSettingsPortAndTimeoutEdges(t *testing.T) {
	t.Run("generic port override is honoured", func(t *testing.T) {
		p := New()
		h := plugin.HostFacts{
			HostRoute: "win.example",
			Overrides: map[string]string{"port": "5990", OverridePassword: "pw"},
		}
		s, err := p.resolveSettings(context.Background(), h)
		if err != nil {
			t.Fatalf("resolveSettings: %v", err)
		}
		if s.Port != 5990 {
			t.Fatalf("port = %d, want 5990", s.Port)
		}
	})

	t.Run("out-of-range port falls back to the default", func(t *testing.T) {
		p := New()
		h := plugin.HostFacts{
			HostRoute: "win.example",
			Overrides: map[string]string{OverrideWinRMPort: "70000", OverridePassword: "pw"},
		}
		s, err := p.resolveSettings(context.Background(), h)
		if err != nil {
			t.Fatalf("resolveSettings: %v", err)
		}
		if s.Port != DefaultPort {
			t.Fatalf("port = %d, want %d", s.Port, DefaultPort)
		}
	})

	t.Run("invalid duration override keeps the default timeout", func(t *testing.T) {
		p := New()
		h := plugin.HostFacts{
			HostRoute: "win.example",
			Overrides: map[string]string{overrideConnectTOKey: "not-a-duration", OverridePassword: "pw"},
		}
		s, err := p.resolveSettings(context.Background(), h)
		if err != nil {
			t.Fatalf("resolveSettings: %v", err)
		}
		if s.Timeout != DefaultTimeoutSeconds*time.Second {
			t.Fatalf("timeout = %v", s.Timeout)
		}
	})

	t.Run("kerberos gets a default SPN", func(t *testing.T) {
		p := New()
		h := plugin.HostFacts{
			HostRoute: "win.example",
			Overrides: map[string]string{
				OverridePassword:  "pw",
				OverrideWinRMType: "kerberos",
				OverrideKrbRealm:  "EXAMPLE.COM",
				OverrideKrbConfig: "/etc/krb5.conf",
			},
		}
		s, err := p.resolveSettings(context.Background(), h)
		if err != nil {
			t.Fatalf("resolveSettings: %v", err)
		}
		if s.AuthMethod != AuthKerberos || s.KerberosSPN != "HTTP/win.example" {
			t.Fatalf("unexpected kerberos settings: %+v", s)
		}
	})

	t.Run("out-of-range default port from the global settings store is clamped", func(t *testing.T) {
		prev := plugin.GlobalSettingsStore()
		store, err := plugin.NewSettingsStore(t.TempDir() + "/settings.sqlite")
		if err != nil {
			t.Fatalf("NewSettingsStore: %v", err)
		}
		defer func() {
			plugin.SetGlobalSettingsStore(prev)
			_ = store.Close()
		}()
		if err := store.Save(SettingsPageID, map[string]any{FieldDefaultPort: "70000"}); err != nil {
			t.Fatalf("Save: %v", err)
		}
		plugin.SetGlobalSettingsStore(store)

		p := New()
		s, err := p.resolveSettings(context.Background(), plugin.HostFacts{
			HostRoute: "win.example",
			Overrides: map[string]string{OverridePassword: "pw"},
		})
		if err != nil {
			t.Fatalf("resolveSettings: %v", err)
		}
		if s.Port != DefaultPort {
			t.Fatalf("port = %d, want %d", s.Port, DefaultPort)
		}
	})

	t.Run("zero timeout from the global settings store is clamped", func(t *testing.T) {
		prev := plugin.GlobalSettingsStore()
		store, err := plugin.NewSettingsStore(t.TempDir() + "/settings.sqlite")
		if err != nil {
			t.Fatalf("NewSettingsStore: %v", err)
		}
		defer func() {
			plugin.SetGlobalSettingsStore(prev)
			_ = store.Close()
		}()
		if err := store.Save(SettingsPageID, map[string]any{FieldConnectTimeoutSecs: "0"}); err != nil {
			t.Fatalf("Save: %v", err)
		}
		plugin.SetGlobalSettingsStore(store)

		p := New()
		s, err := p.resolveSettings(context.Background(), plugin.HostFacts{
			HostRoute: "win.example",
			Overrides: map[string]string{OverridePassword: "pw"},
		})
		if err != nil {
			t.Fatalf("resolveSettings: %v", err)
		}
		if s.Timeout != DefaultTimeoutSeconds*time.Second {
			t.Fatalf("timeout = %v, want %v", s.Timeout, DefaultTimeoutSeconds*time.Second)
		}
	})
}

func TestResolvePasswordEdges(t *testing.T) {
	t.Run("nil getenv falls back to os.Getenv", func(t *testing.T) {
		const envName = "ATC_WINRM_UNSET_FOR_TEST"
		t.Setenv(envName, "")
		p := New()
		p.getenv = nil
		h := plugin.HostFacts{HostRoute: "win", Overrides: map[string]string{OverridePasswordEnv: envName}}
		if _, err := p.resolvePassword(context.Background(), h); err == nil || !strings.Contains(err.Error(), envName) {
			t.Fatalf("expected an empty environment error, got %v", err)
		}
	})

	t.Run("nil resolveSecret falls back to secrets.Resolve", func(t *testing.T) {
		prev := secrets.Default()
		secrets.SetDefault(nil)
		defer secrets.SetDefault(prev)

		p := New()
		p.resolveSecret = nil
		h := plugin.HostFacts{HostRoute: "win", Overrides: map[string]string{OverrideVaultSecret: "win_admin"}}
		if _, err := p.resolvePassword(context.Background(), h); err == nil || !strings.Contains(err.Error(), "not configured") {
			t.Fatalf("expected a resolver-not-configured error, got %v", err)
		}
	})

	t.Run("empty vault value is rejected", func(t *testing.T) {
		p := New()
		p.resolveSecret = fakeSecretResolver(secrets.Secret{Kind: secrets.KindPassword, Value: "   "}, nil, nil)
		h := plugin.HostFacts{HostRoute: "win", Overrides: map[string]string{OverrideVaultSecret: "win_admin"}}
		if _, err := p.resolvePassword(context.Background(), h); err == nil || !strings.Contains(err.Error(), "empty WinRM password") {
			t.Fatalf("expected an empty password error, got %v", err)
		}
	})
}

func TestBuildExecutor(t *testing.T) {
	t.Run("missing host route", func(t *testing.T) {
		p := New()
		if _, err := p.buildExecutor(plugin.HostFacts{Overrides: map[string]string{OverridePassword: "pw"}}); err == nil || !strings.Contains(err.Error(), "hostRoute") {
			t.Fatalf("expected a hostRoute error, got %v", err)
		}
	})

	t.Run("kerberos without realm and config", func(t *testing.T) {
		p := New()
		h := plugin.HostFacts{HostRoute: "win", Overrides: map[string]string{
			OverridePassword:  "pw",
			OverrideWinRMType: "kerberos",
		}}
		if _, err := p.buildExecutor(h); err == nil || !strings.Contains(err.Error(), "krb_realm") {
			t.Fatalf("expected a kerberos settings error, got %v", err)
		}
	})

	t.Run("constructs a client without dialing", func(t *testing.T) {
		p := New()
		h := plugin.HostFacts{HostRoute: "win.example", Overrides: map[string]string{
			OverridePassword:   "pw",
			OverrideAuthMethod: "basic",
		}}
		exec, err := p.buildExecutor(h)
		if err != nil {
			t.Fatalf("buildExecutor: %v", err)
		}
		if exec == nil {
			t.Fatal("expected a non-nil executor")
		}
	})
}

func TestRunnerRunPowerShellEmptyScript(t *testing.T) {
	r := &Runner{exec: &fakeExecutor{}}
	if _, err := r.RunPowerShell(context.Background(), "   "); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("expected an empty script error, got %v", err)
	}
}

func TestIsTailnetRoute(t *testing.T) {
	tests := []struct {
		host string
		want bool
	}{
		{"", false},
		{"   ", false},
		{"win.example.ts.net", true},
		{"100.64.0.1", true},
		{"100.127.255.255", true},
		{"100.63.0.1", false},
		{"100.128.0.1", false},
		{"100.notanumber.0.1", false},
		{"101.64.0.1", false},
		{"100.64.0", false},
		{"192.168.1.10", false},
	}
	for _, tt := range tests {
		if got := isTailnetRoute(tt.host); got != tt.want {
			t.Errorf("isTailnetRoute(%q) = %v, want %v", tt.host, got, tt.want)
		}
	}
}

// fakeTailnetDialer stands in for the tailscale connection plugin so the
// tailnet branch of Dial can be exercised offline.
type fakeTailnetDialer struct {
	called  bool
	address string
}

func (f *fakeTailnetDialer) Meta() plugin.Meta {
	return plugin.Meta{ID: "connection/tailscale", Kind: plugin.KindConnection, Name: "fake-tailscale"}
}

func (f *fakeTailnetDialer) Compatible(plugin.HostFacts) bool { return true }

func (f *fakeTailnetDialer) Requirements() plugin.Requirements { return plugin.Requirements{} }

func (f *fakeTailnetDialer) Probe(context.Context, plugin.Runner, plugin.HostFacts) (plugin.Detection, error) {
	return plugin.Detection{Detected: true, Status: "ONLINE"}, nil
}

func (f *fakeTailnetDialer) Dial(_ context.Context, _, address string) (net.Conn, error) {
	f.called = true
	f.address = address
	return nil, errors.New("fake tailnet dial")
}

func TestDial(t *testing.T) {
	t.Run("non-tailnet address uses the host stack", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		defer ln.Close()

		conn, err := New().Dial(context.Background(), "tcp", ln.Addr().String())
		if err != nil {
			t.Fatalf("Dial: %v", err)
		}
		_ = conn.Close()
	})

	t.Run("tailnet address uses the resolved dialer", func(t *testing.T) {
		fake := &fakeTailnetDialer{}
		if existing, ok := plugin.Get("connection/tailscale"); ok {
			if d, ok := existing.(*fakeTailnetDialer); ok {
				fake = d
			} else {
				t.Fatalf("connection/tailscale is already registered as %T", existing)
			}
		} else if err := plugin.Register(fake); err != nil {
			t.Fatalf("register fake tailscale dialer: %v", err)
		}

		if _, err := New().Dial(context.Background(), "tcp", "100.64.0.1:5985"); err == nil || !strings.Contains(err.Error(), "fake tailnet dial") {
			t.Fatalf("expected the fake tailnet dialer error, got %v", err)
		}
		if !fake.called || fake.address != "100.64.0.1:5985" {
			t.Fatalf("fake dialer not used: called=%v address=%q", fake.called, fake.address)
		}
	})
}

func TestProbeWithoutRunnerOffline(t *testing.T) {
	p := New()
	det, err := p.Probe(context.Background(), nil, plugin.HostFacts{})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "OFFLINE" || det.Error == "" {
		t.Fatalf("unexpected detection: %+v", det)
	}
}

func TestProbeWithoutRunnerBuildsFakeExecutor(t *testing.T) {
	p := New()
	p.newExecutor = func(plugin.HostFacts) (executor, error) {
		return &fakeExecutor{stdout: "7.4.0\n"}, nil
	}
	det, err := p.Probe(context.Background(), nil, plugin.HostFacts{HostRoute: "win", Overrides: map[string]string{OverridePassword: "pw"}})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !det.Detected || det.Status != "ONLINE" || !strings.Contains(det.Details, "7.4.0") {
		t.Fatalf("unexpected detection: %+v", det)
	}
}

func TestReadEdges(t *testing.T) {
	p := New()
	if _, err := p.Read(context.Background(), nil, plugin.HostFacts{HostRoute: "win"}); err == nil || !strings.Contains(err.Error(), "runner is nil") {
		t.Fatalf("expected a nil runner error, got %v", err)
	}

	r := &fakePluginRunner{err: errors.New("winrm shell closed")}
	if _, err := p.Read(context.Background(), r, plugin.HostFacts{HostRoute: "win"}); err == nil || !strings.Contains(err.Error(), "winrm shell closed") {
		t.Fatalf("expected the runner error, got %v", err)
	}
}

func TestEffectiveDisplayOverrides(t *testing.T) {
	h := plugin.HostFacts{Overrides: map[string]string{OverrideAuthMethod: "certificate"}}
	if got := effectiveAuthForDisplay(h); got != "unsupported" {
		t.Fatalf("effectiveAuthForDisplay = %q, want unsupported", got)
	}

	if got := effectivePortForDisplay(plugin.HostFacts{Overrides: map[string]string{"port": "5999"}}); got != 5999 {
		t.Fatalf("effectivePortForDisplay = %d, want 5999", got)
	}

	if got := effectiveHTTPSForDisplay(plugin.HostFacts{Overrides: map[string]string{OverrideWinRMHTTPS: "true"}}); !got {
		t.Fatal("expected the explicit https override to win")
	}
}

func TestCompileTask(t *testing.T) {
	p := New()
	h := plugin.HostFacts{OSFamily: "windows", HostRoute: "win"}

	spec, err := p.CompileTask(context.Background(), h, newapiTaskRequest("", map[string]any{"action": "test_connection"}))
	if err != nil {
		t.Fatalf("CompileTask: %v", err)
	}
	if len(spec.Steps) != 1 || spec.Steps[0].Module != "ansible.windows.win_ping" {
		t.Fatalf("unexpected spec: %+v", spec)
	}

	if _, err := p.CompileTask(context.Background(), h, newapiTaskRequest("", nil)); err == nil || !strings.Contains(err.Error(), "action is required") {
		t.Fatalf("expected an action-required error, got %v", err)
	}

	spec, err = p.CompileTask(context.Background(), h, newapiTaskRequest("gather_facts", map[string]any{"filter": "ansible_os_family"}))
	if err != nil {
		t.Fatalf("CompileTask: %v", err)
	}
	if len(spec.Steps) != 1 || spec.Steps[0].Module != "ansible.builtin.setup" {
		t.Fatalf("unexpected spec: %+v", spec)
	}
}

// TestCompileDefaultArm reaches the unsupported-action default: ValidateAction
// compares names with strings.EqualFold, while the Compile switch lowercases the
// action. The long s (U+017F) folds to "s" but lowercases to itself, so the
// validation accepts "teſt_connection" while the switch does not match it.
func TestCompileDefaultArm(t *testing.T) {
	p := New()
	_, err := p.Compile(plugin.HostFacts{OSFamily: "windows"}, "teſt_connection", nil)
	if err == nil || !strings.Contains(err.Error(), "unsupported winrm action") {
		t.Fatalf("expected the default unsupported-action error, got %v", err)
	}
}

func TestDecodeSingle(t *testing.T) {
	var target map[string]any
	if err := decodeSingle("  \n\t ", &target); err == nil || !strings.Contains(err.Error(), "empty output") {
		t.Fatalf("expected an empty output error, got %v", err)
	}
	if err := decodeSingle("\ufeff {\"name\":\"win\"} ", &target); err != nil {
		t.Fatalf("decodeSingle with BOM: %v", err)
	}
	if target["name"] != "win" {
		t.Fatalf("unexpected decoded value: %+v", target)
	}
}

// newapiTaskRequest is a tiny helper so the CompileTask table stays readable.
func newapiTaskRequest(action string, params map[string]any) newapi.TaskRequest {
	return newapi.TaskRequest{Action: action, Params: params}
}

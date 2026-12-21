// Package winrm implements the WinRM (Windows Remote Management) connection
// plugin: Basic, NTLM, Kerberos and CredSSP authentication over HTTP 5985 or
// HTTPS 5986, with every PowerShell command sent as an encoded command instead
// of being spliced into a shell string.
package winrm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	winrmlib "github.com/masterzen/winrm"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
	"air-traffic-control/backend/pkg/secrets"
	"air-traffic-control/backend/pkg/winshell"
)

const (
	// PluginID is the canonical identifier for the WinRM connection plugin.
	PluginID = "connection/winrm"
	// SettingsPageID is the settings page identifier for WinRM transport defaults.
	SettingsPageID = "connection/winrm"

	// DefaultUser is the Windows account used when neither the node nor the
	// datacenter settings name one.
	DefaultUser = "Administrator"
	// DefaultPort is the plain HTTP WinRM listener port (5985).
	DefaultPort = 5985
	// DefaultHTTPSPort is the TLS WinRM listener port (5986).
	DefaultHTTPSPort = 5986
	// DefaultTimeoutSeconds bounds the WinRM TCP/TLS handshake and response
	// headers when nothing else is configured.
	DefaultTimeoutSeconds = 15
)

// Settings field keys for the connection/winrm datacenter settings page.
const (
	FieldDefaultUser        = "defaultUser"
	FieldDefaultPort        = "defaultPort"
	FieldUseHTTPS           = "useHttps"
	FieldAuthMethod         = "authMethod"
	FieldConnectTimeoutSecs = "connectTimeoutSeconds"
	FieldTLSVerify          = "tlsVerify"
)

// Supported WinRM authentication methods.
const (
	AuthBasic    = "basic"
	AuthNTLM     = "ntlm"
	AuthKerberos = "kerberos"
	AuthCredSSP  = "credssp"
)

// Per-host override keys read from HostFacts.Overrides.
const (
	OverrideUser         = "user"
	OverrideWinRMUser    = "winrm_user"
	OverridePassword     = "password"
	OverridePasswordEnv  = "password_env"
	OverrideVaultSecret  = "vaultSecretId"
	OverrideWinRMPort    = "winrm_port"
	OverrideWinRMHTTPS   = "winrm_https"
	OverrideWinRMType    = "winrm_transport"
	OverrideWinRMTLS     = "winrm_tls_verify"
	OverrideKrbRealm     = "krb_realm"
	OverrideKrbConfig    = "krb_config"
	OverrideKrbSPN       = "krb_spn"
	OverrideAuthMethod   = "authMethod"
	overrideConnectTOKey = "timeout"
)

var (
	_ plugin.Plugin                      = (*Plugin)(nil)
	_ plugin.Dialer                      = (*Plugin)(nil)
	_ plugin.Reader                      = (*Plugin)(nil)
	_ plugin.Actor                       = (*Plugin)(nil)
	_ plugin.SettingsPageProvider        = (*Plugin)(nil)
	_ newapi.DataCollectionPlugin        = (*Plugin)(nil)
	_ newapi.ManagementPlugin            = (*Plugin)(nil)
	_ newapi.CategorizedSettingsProvider = (*Plugin)(nil)
	_ newapi.ContextMenuProvider         = (*Plugin)(nil)
	_ newapi.TaskCompileProvider         = (*Plugin)(nil)
)

func init() {
	_ = plugin.Register(New())
}

// executor is the subset of the WinRM client used by the runner. Keeping it an
// interface lets the offline unit tests drive a fake transport without a
// Windows host.
type executor interface {
	RunWithContextWithInput(ctx context.Context, command string, stdout, stderr io.Writer, stdin io.Reader) (int, error)
}

// Plugin implements plugin.Plugin, plugin.Dialer and the v2 contracts for
// Windows hosts managed over WinRM.
type Plugin struct {
	// newExecutor builds the WinRM client for a host. Tests replace it.
	newExecutor func(h plugin.HostFacts) (executor, error)
	// resolveSecret resolves an Ansible Vault variable. Tests replace it.
	resolveSecret func(ctx context.Context, name string) (secrets.Secret, error)
	// getenv reads process environment variables. Tests replace it.
	getenv func(string) string
	// openShell starts the interactive PowerShell command behind a WinRM
	// terminal. It defaults to openWinRMShell; tests replace it with a fake.
	openShell func(ctx context.Context, h plugin.HostFacts) (shellSession, error)
}

// New returns a new WinRM connection plugin.
func New() *Plugin {
	p := &Plugin{}
	p.newExecutor = p.buildExecutor
	p.resolveSecret = secrets.Resolve
	p.getenv = os.Getenv
	p.openShell = p.openWinRMShell
	return p
}

// Meta returns metadata for the WinRM plugin.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindConnection,
		Name:        "winrm",
		Label:       "Windows Remote Management (WinRM)",
		Icon:        "desktop_windows",
		Description: "Native WinRM transport for Windows hosts: Basic, NTLM, Kerberos and CredSSP auth over HTTP 5985 / HTTPS 5986 with encoded PowerShell commands",
		Order:       20,
	}
}

// Compatible reports whether the host should be reached over WinRM: the node
// explicitly selected it, or it is a Windows node with no other connection
// pinned.
func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	if h.ActiveConnection != "" && h.ActiveConnection != PluginID {
		return false
	}
	if h.ActiveConnection == PluginID {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(h.OSFamily), "windows")
}

// Requirements returns dependencies for the WinRM plugin.
func (p *Plugin) Requirements() plugin.Requirements {
	return plugin.Requirements{
		ControllerCollections: []string{
			"ansible.windows",
		},
	}
}

// CollectionSchedule returns the standard polling cadence and cache TTL
// schedule for WinRM transport status inspection.
func (p *Plugin) CollectionSchedule() newapi.CollectionSchedule {
	return newapi.DefaultScheduleForKind(p.Meta().Kind)
}

// CollectionSchema documents the v2 payload structure emitted by Read.
func (p *Plugin) CollectionSchema() newapi.CollectionSchema {
	return newapi.CollectionSchema{
		Version:     "v2",
		RootKey:     "winrm",
		Description: p.Meta().Description,
	}
}

// CategorizedSettingsPage declares datacenter-wide WinRM transport defaults.
func (p *Plugin) CategorizedSettingsPage() newapi.CategorizedSettingsPage {
	meta := p.Meta()
	return settingsframework.NewPageBuilder(SettingsPageID, "WinRM Connection Defaults").
		WithIcon(meta.Icon).
		WithCategory(string(meta.Kind)).
		WithScope(newapi.SettingsScopeDatacenter).
		WithOrder(meta.Order).
		WithDescription("Datacenter-wide WinRM account, listener port, authentication, TLS verification and handshake timeout defaults.").
		StringField(
			FieldDefaultUser,
			"Default WinRM User",
			DefaultUser,
			settingsframework.WithRequired(true),
			settingsframework.WithPlaceholder(DefaultUser),
			settingsframework.WithDescription("Default Windows account used when a node does not override the WinRM user."),
		).
		IntField(
			FieldDefaultPort,
			"Default WinRM Port",
			DefaultPort,
			settingsframework.WithMinMax(1, 65535),
			settingsframework.WithDescription("Default WinRM listener port (5985 plain HTTP, 5986 HTTPS). A node port override still wins."),
		).
		BoolField(
			FieldUseHTTPS,
			"Use HTTPS (TLS)",
			false,
			settingsframework.WithDescription("Dial the WinRM listener over HTTPS. Port 5986 always implies HTTPS unless a node explicitly overrides it."),
		).
		SelectField(
			FieldAuthMethod,
			"Authentication Method",
			AuthNTLM,
			[]plugin.SettingsFieldOption{
				{Value: AuthNTLM, Label: "NTLM / Negotiate (default)"},
				{Value: AuthBasic, Label: "Basic (local accounts, plaintext unless HTTPS)"},
				{Value: AuthKerberos, Label: "Kerberos (domain accounts)"},
				{Value: AuthCredSSP, Label: "CredSSP (credential delegation)"},
			},
			settingsframework.WithDescription("Default WinRM authentication transport. A node's winrm_transport override still wins."),
		).
		IntField(
			FieldConnectTimeoutSecs,
			"Connection Timeout (Seconds)",
			DefaultTimeoutSeconds,
			settingsframework.WithMinMax(1, 300),
			settingsframework.WithDescription("TCP/TLS handshake and HTTP response-header timeout before marking a Windows host unreachable."),
		).
		BoolField(
			FieldTLSVerify,
			"Verify TLS Certificates",
			true,
			settingsframework.WithDescription("Validate the WinRM HTTPS server certificate. Disable only for self-signed lab certificates; the read view reports the effective value."),
		).
		BuildCategorized()
}

// SettingsPage returns the underlying plugin.SettingsPage for legacy consumers.
func (p *Plugin) SettingsPage() plugin.SettingsPage {
	return p.CategorizedSettingsPage().SettingsPage
}

func settingsAdapter() *settingsframework.StoreAdapter {
	return settingsframework.NewStoreAdapter(nil)
}

// Settings is the fully resolved WinRM connection configuration for one host.
// Password is plaintext and must never be logged or serialized.
type Settings struct {
	Host           string
	Port           int
	User           string
	Password       string
	HTTPS          bool
	Insecure       bool
	AuthMethod     string
	Timeout        time.Duration
	KerberosRealm  string
	KerberosConfig string
	KerberosSPN    string
}

// scheme returns the WinRM URL scheme for diagnostics.
func (s Settings) scheme() string {
	if s.HTTPS {
		return "https"
	}
	return "http"
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func overrideValue(h plugin.HostFacts, key string) (string, bool) {
	if h.Overrides == nil {
		return "", false
	}
	v, ok := h.Overrides[key]
	if !ok || strings.TrimSpace(v) == "" {
		return "", false
	}
	return strings.TrimSpace(v), true
}

func parseOverrideBool(h plugin.HostFacts, key string) (bool, bool) {
	raw, ok := overrideValue(h, key)
	if !ok {
		return false, false
	}
	parsed, err := strconv.ParseBool(raw)
	if err != nil {
		return false, false
	}
	return parsed, true
}

// normalizeAuthMethod maps operator spellings onto the supported transports.
// An unrecognized authMethod override (the SSH-oriented values the node editor
// also stores there) is ignored in favour of the datacenter default; an
// explicitly unsupported Windows method fails loudly.
func normalizeAuthMethod(raw, fallback string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return fallback, nil
	case "ntlm", "negotiate":
		return AuthNTLM, nil
	case "basic", "plaintext":
		return AuthBasic, nil
	case "kerberos", "krb5":
		return AuthKerberos, nil
	case "credssp":
		return AuthCredSSP, nil
	case "certificate":
		return "", fmt.Errorf("WinRM certificate authentication is not supported by the Go transport; use NTLM, Basic, Kerberos or CredSSP")
	default:
		return fallback, nil
	}
}

// resolveSettings merges per-host overrides over the datacenter defaults and
// resolves the credential (vault secret, environment variable or literal
// override). It fails loudly when no credential is available.
func (p *Plugin) resolveSettings(ctx context.Context, h plugin.HostFacts) (Settings, error) {
	if strings.TrimSpace(h.HostRoute) == "" {
		return Settings{}, fmt.Errorf("hostRoute is required for connection/winrm")
	}

	adapter := settingsAdapter()
	userOverride, _ := overrideValue(h, OverrideUser)
	winrmUserOverride, _ := overrideValue(h, OverrideWinRMUser)
	user := firstNonEmpty(
		userOverride,
		winrmUserOverride,
		adapter.StringOrDefault(SettingsPageID, FieldDefaultUser, DefaultUser),
	)

	https := adapter.BoolOrDefault(SettingsPageID, FieldUseHTTPS, false)
	if v, ok := parseOverrideBool(h, OverrideWinRMHTTPS); ok {
		https = v
	}

	port := adapter.IntOrDefault(SettingsPageID, FieldDefaultPort, DefaultPort)
	portRaw := ""
	if raw, ok := overrideValue(h, OverrideWinRMPort); ok {
		portRaw = raw
	} else if raw, ok := overrideValue(h, "port"); ok {
		portRaw = raw
	}
	if portRaw != "" {
		if parsed, err := strconv.Atoi(portRaw); err == nil && parsed > 0 && parsed <= 65535 {
			port = parsed
		}
	}
	// The standard TLS listener port implies HTTPS unless the node said otherwise.
	if port == DefaultHTTPSPort {
		if _, ok := parseOverrideBool(h, OverrideWinRMHTTPS); !ok {
			https = true
		}
	}
	if port <= 0 || port > 65535 {
		port = DefaultPort
	}

	verify := adapter.BoolOrDefault(SettingsPageID, FieldTLSVerify, true)
	if v, ok := parseOverrideBool(h, OverrideWinRMTLS); ok {
		verify = v
	}

	timeout := time.Duration(adapter.IntOrDefault(SettingsPageID, FieldConnectTimeoutSecs, DefaultTimeoutSeconds)) * time.Second
	if timeout <= 0 {
		timeout = DefaultTimeoutSeconds * time.Second
	}
	if raw, ok := overrideValue(h, overrideConnectTOKey); ok {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			timeout = d
		}
	}

	transportOverride, _ := overrideValue(h, OverrideWinRMType)
	authOverride, _ := overrideValue(h, OverrideAuthMethod)
	auth, err := normalizeAuthMethod(
		firstNonEmpty(transportOverride, authOverride),
		adapter.StringOrDefault(SettingsPageID, FieldAuthMethod, AuthNTLM),
	)
	if err != nil {
		return Settings{}, err
	}

	password, err := p.resolvePassword(ctx, h)
	if err != nil {
		return Settings{}, err
	}

	krbRealm, _ := overrideValue(h, OverrideKrbRealm)
	krbConfig, _ := overrideValue(h, OverrideKrbConfig)
	krbSPN, _ := overrideValue(h, OverrideKrbSPN)
	if auth == AuthKerberos && krbSPN == "" {
		krbSPN = "HTTP/" + strings.TrimSpace(h.HostRoute)
	}

	return Settings{
		Host:           strings.TrimSpace(h.HostRoute),
		Port:           port,
		User:           user,
		Password:       password,
		HTTPS:          https,
		Insecure:       !verify,
		AuthMethod:     auth,
		Timeout:        timeout,
		KerberosRealm:  krbRealm,
		KerberosConfig: krbConfig,
		KerberosSPN:    krbSPN,
	}, nil
}

// resolvePassword resolves the WinRM credential in precedence order: literal
// override, environment variable, Ansible Vault secret. Password bytes are
// preserved exactly (never trimmed) because whitespace can be significant.
func (p *Plugin) resolvePassword(ctx context.Context, h plugin.HostFacts) (string, error) {
	if h.Overrides != nil {
		if v := h.Overrides[OverridePassword]; v != "" {
			return v, nil
		}
		if envName := strings.TrimSpace(h.Overrides[OverridePasswordEnv]); envName != "" {
			getenv := p.getenv
			if getenv == nil {
				getenv = os.Getenv
			}
			if v := getenv(envName); v != "" {
				return v, nil
			}
			return "", fmt.Errorf("WinRM password environment variable %q is empty or unset", envName)
		}
	}
	if vaultID, ok := overrideValue(h, OverrideVaultSecret); ok {
		resolve := p.resolveSecret
		if resolve == nil {
			resolve = secrets.Resolve
		}
		sec, err := resolve(ctx, vaultID)
		if err != nil {
			return "", err
		}
		if sec.Kind == secrets.KindPrivateKey {
			return "", fmt.Errorf("vault secret %q holds an SSH private key; WinRM needs a password or certificate", vaultID)
		}
		if strings.TrimSpace(sec.Value) == "" {
			return "", fmt.Errorf("vault secret %q resolved to an empty WinRM password", vaultID)
		}
		return sec.Value, nil
	}
	return "", fmt.Errorf(
		"no WinRM credential for %s: assign an Ansible Vault password secret to the node, set a password override, or set password_env",
		h.HostRoute,
	)
}

// transportFor selects the WinRM authentication transport. A nil decorator
// means the library's default Basic transport.
func transportFor(s Settings) (func() winrmlib.Transporter, error) {
	switch s.AuthMethod {
	case AuthBasic:
		return nil, nil
	case AuthNTLM:
		return func() winrmlib.Transporter { return &winrmlib.ClientNTLM{} }, nil
	case AuthCredSSP:
		return func() winrmlib.Transporter { return winrmlib.NewClientCredSSP() }, nil
	case AuthKerberos:
		if strings.TrimSpace(s.KerberosRealm) == "" || strings.TrimSpace(s.KerberosConfig) == "" {
			return nil, fmt.Errorf("kerberos authentication requires the krb_realm and krb_config node overrides (realm and krb5.conf path)")
		}
		proto := s.scheme()
		krbSettings := &winrmlib.Settings{
			WinRMUsername: s.User,
			WinRMPassword: s.Password,
			WinRMHost:     s.Host,
			WinRMPort:     s.Port,
			WinRMProto:    proto,
			WinRMInsecure: s.Insecure,
			KrbRealm:      s.KerberosRealm,
			KrbConfig:     s.KerberosConfig,
			KrbSpn:        s.KerberosSPN,
		}
		return func() winrmlib.Transporter { return winrmlib.NewClientKerberos(krbSettings) }, nil
	default:
		return nil, fmt.Errorf("unsupported WinRM authentication method %q", s.AuthMethod)
	}
}

// buildExecutor dials a WinRM client for the host.
func (p *Plugin) buildExecutor(h plugin.HostFacts) (executor, error) {
	s, err := p.resolveSettings(context.Background(), h)
	if err != nil {
		return nil, err
	}
	decorator, err := transportFor(s)
	if err != nil {
		return nil, err
	}
	params := *winrmlib.DefaultParameters
	params.TransportDecorator = decorator
	// Route the HTTP(S) dial through the same transport selection as SSH so
	// tailnet addresses go over ATC's tsnet node when the controller has no
	// host-level tailscaled route.
	params.Dial = func(network, addr string) (net.Conn, error) {
		return p.Dial(context.Background(), network, addr)
	}
	endpoint := winrmlib.NewEndpoint(s.Host, s.Port, s.HTTPS, s.Insecure, nil, nil, nil, s.Timeout)
	client, err := winrmlib.NewClientWithParameters(endpoint, s.User, s.Password, &params)
	if err != nil {
		return nil, fmt.Errorf("create WinRM client for %s:%d: %w", s.Host, s.Port, err)
	}
	return client, nil
}

// Runner executes PowerShell on a Windows host over WinRM.
type Runner struct {
	exec executor
}

// RunPowerShell executes a PowerShell script and keeps stdout, stderr and the
// exit code separate.
func (r *Runner) RunPowerShell(ctx context.Context, script string) (winshell.Result, error) {
	if r == nil || r.exec == nil {
		return winshell.Result{}, fmt.Errorf("winrm executor is nil")
	}
	command, err := winshell.EncodedCommand(script)
	if err != nil {
		return winshell.Result{}, err
	}
	var stdout, stderr bytes.Buffer
	exit, execErr := r.exec.RunWithContextWithInput(ctx, command, &stdout, &stderr, nil)
	res := winshell.Result{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: exit}
	if execErr != nil {
		return res, fmt.Errorf("winrm command failed: %w", execErr)
	}
	return res, nil
}

// RunCommand satisfies plugin.Runner: it runs the command as PowerShell and
// returns stdout followed by stderr, failing on a transport error or a
// non-zero exit code (the same contract as the SSH runner).
func (r *Runner) RunCommand(ctx context.Context, cmd string) (string, error) {
	res, err := r.RunPowerShell(ctx, cmd)
	combined := res.Stdout
	if res.Stderr != "" {
		if combined != "" && !strings.HasSuffix(combined, "\n") {
			combined += "\n"
		}
		combined += res.Stderr
	}
	if err != nil {
		return combined, err
	}
	if res.ExitCode != 0 {
		return combined, fmt.Errorf("winrm command exited with code %d: %s", res.ExitCode, strings.TrimSpace(combined))
	}
	return combined, nil
}

// NewRunner creates a WinRM command runner for the specified host.
func (p *Plugin) NewRunner(h plugin.HostFacts) (plugin.Runner, error) {
	exec, err := p.newExecutor(h)
	if err != nil {
		return nil, err
	}
	return &Runner{exec: exec}, nil
}

// interactivePowerShellScript is the line-oriented PowerShell host behind a
// WinRM terminal. It reads the shell's stdin one character at a time and runs
// each line as soon as CR or LF ends it, so output streams while the terminal
// is still open; a failing line is reported without ending the session.
//
// A plain `powershell.exe ... -Command -` cannot do this. With -NoExit,
// PowerShell leaves its stdin loop after the first chunk and waits on a
// console prompt WinRM does not provide, so later keystrokes are silently
// dropped. Without it, an incomplete statement (an open brace, a dangling
// quote) wedges the parser waiting for console continuation input. Reading
// [Console]::OpenStandardInput directly keeps every line independent.
//
// The read is character-by-character on purpose: a browser terminal sends a
// bare CR for Enter, and StreamReader.ReadLine peeks past a trailing CR to
// decide whether an LF follows, which blocks until more input arrives.
const interactivePowerShellScript = `$ProgressPreference = 'SilentlyContinue'
$reader = New-Object System.IO.StreamReader([Console]::OpenStandardInput(), [System.Text.Encoding]::UTF8)
$line = ''
while (($ch = $reader.Read()) -ge 0) {
  $c = [char]$ch
  if ($c -eq [char]13 -or $c -eq [char]10) {
    if ($line.Length -gt 0) {
      try {
        Invoke-Expression $line
      } catch {
        [Console]::Error.WriteLine($_.ToString())
      }
      $line = ''
    }
  } elseif ($c -eq [char]8 -or $c -eq [char]127) {
    if ($line.Length -gt 0) {
      $line = $line.Substring(0, $line.Length - 1)
    }
  } else {
    $line += $c
  }
}`

// interactivePowerShellCommand renders the terminal host as one encoded
// powershell.exe invocation, so no quoting layer can mangle the script. The
// invocation is -NonInteractive: a cmdlet that prompts would race the line
// reader for the same stdin, so it must fail instead of hang.
func interactivePowerShellCommand() (string, error) {
	return winshell.EncodedCommand(interactivePowerShellScript)
}

// InteractiveOperationTimeout is the WinRM OperationTimeout of the shell that
// backs the interactive terminal.
//
// The WinRM library reads a command's output with a background GetOutput
// request that the server holds open for the OperationTimeout. WinRM
// serializes operations on one shell, so a keystroke (SendInput) queued behind
// that poll waits for it to finish: with the library default of 60s the
// terminal appears dead until the HTTP response-header timeout expires (15s
// with the default connect timeout) or stdin closes and flushes everything at
// once. Releasing the poll every second keeps input and output flowing.
const InteractiveOperationTimeout = "PT1S"

// interactiveCommand is the running-command subset the terminal consumes:
// streaming pipes plus a way to stop the remote command.
type interactiveCommand interface {
	Stdin() io.WriteCloser
	Stdout() io.Reader
	Stderr() io.Reader
	Close() error
}

// interactiveShell starts a command on an already-open WinRM shell.
type interactiveShell interface {
	ExecuteWithContext(ctx context.Context, command string) (interactiveCommand, error)
	Close() error
}

// shellSession pairs a running interactive command with the shell that owns it.
type shellSession struct {
	cmd   interactiveCommand
	shell interactiveShell
}

// winrmCommand adapts *winrmlib.Command to interactiveCommand.
type winrmCommand struct{ cmd *winrmlib.Command }

func (c *winrmCommand) Stdin() io.WriteCloser { return c.cmd.Stdin }
func (c *winrmCommand) Stdout() io.Reader     { return c.cmd.Stdout }
func (c *winrmCommand) Stderr() io.Reader     { return c.cmd.Stderr }
func (c *winrmCommand) Close() error          { return c.cmd.Close() }

// winrmShell adapts *winrmlib.Shell to interactiveShell.
type winrmShell struct{ shell *winrmlib.Shell }

func (s *winrmShell) ExecuteWithContext(ctx context.Context, command string) (interactiveCommand, error) {
	cmd, err := s.shell.ExecuteWithContext(ctx, command)
	if err != nil {
		return nil, err
	}
	return &winrmCommand{cmd: cmd}, nil
}

func (s *winrmShell) Close() error { return s.shell.Close() }

// PowerShellStream is an open interactive PowerShell command: Stdin receives
// keystrokes, Stdout and Stderr deliver the host's output, and Close ends the
// command and deletes its WinRM shell exactly once.
type PowerShellStream struct {
	cmd   interactiveCommand
	shell interactiveShell
	once  sync.Once
	err   error
}

func (s *PowerShellStream) Stdin() io.WriteCloser { return s.cmd.Stdin() }
func (s *PowerShellStream) Stdout() io.Reader     { return s.cmd.Stdout() }
func (s *PowerShellStream) Stderr() io.Reader     { return s.cmd.Stderr() }

// Close signals EOF to the remote stdin, stops the command and deletes the
// shell. It is idempotent: only the first call talks to the host.
func (s *PowerShellStream) Close() error {
	s.once.Do(func() {
		if stdin := s.cmd.Stdin(); stdin != nil {
			_ = stdin.Close()
		}
		_ = s.cmd.Close()
		if s.shell != nil {
			s.err = s.shell.Close()
		}
	})
	return s.err
}

// OpenPowerShellStream starts a persistent interactive PowerShell command on
// the host. The returned stream's Close tears the command and shell down.
func (p *Plugin) OpenPowerShellStream(ctx context.Context, h plugin.HostFacts) (*PowerShellStream, error) {
	open := p.openShell
	if open == nil {
		open = p.openWinRMShell
	}
	s, err := open(ctx, h)
	if err != nil {
		return nil, err
	}
	if s.cmd == nil {
		if s.shell != nil {
			_ = s.shell.Close()
		}
		return nil, fmt.Errorf("winrm: interactive shell returned no command")
	}
	return &PowerShellStream{cmd: s.cmd, shell: s.shell}, nil
}

// openWinRMShell dials the host and starts the persistent PowerShell command
// under ctx. Cancelling ctx stops the remote command.
func (p *Plugin) openWinRMShell(ctx context.Context, h plugin.HostFacts) (shellSession, error) {
	exec, err := p.newExecutor(h)
	if err != nil {
		return shellSession{}, err
	}
	client, err := interactiveClient(exec)
	if err != nil {
		return shellSession{}, err
	}
	command, err := interactivePowerShellCommand()
	if err != nil {
		return shellSession{}, fmt.Errorf("winrm: build interactive PowerShell command: %w", err)
	}
	shell, err := client.CreateShell()
	if err != nil {
		return shellSession{}, fmt.Errorf("winrm: create shell: %w", err)
	}
	adapter := &winrmShell{shell: shell}
	cmd, err := adapter.ExecuteWithContext(ctx, command)
	if err != nil {
		_ = shell.Close()
		return shellSession{}, fmt.Errorf("winrm: start PowerShell: %w", err)
	}
	return shellSession{cmd: cmd, shell: adapter}, nil
}

// interactiveClient narrows a plugin executor to the WinRM client that backs
// an interactive shell and shortens its OperationTimeout so the background
// output poll cannot starve stdin (see InteractiveOperationTimeout).
func interactiveClient(exec executor) (*winrmlib.Client, error) {
	client, ok := exec.(*winrmlib.Client)
	if !ok {
		return nil, fmt.Errorf("winrm: executor %T cannot open an interactive shell", exec)
	}
	client.Parameters.Timeout = InteractiveOperationTimeout
	return client, nil
}

// Dial satisfies plugin.Dialer. Tailnet addresses are dialed through ATC's
// tsnet node when the controller has no host-level tailscaled route (the same
// selection the SSH transport uses); everything else uses the host stack.
func (p *Plugin) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	if host, _, err := net.SplitHostPort(address); err == nil && isTailnetRoute(host) {
		if d, derr := plugin.ResolveDialer(plugin.HostFacts{HostRoute: host}); derr == nil {
			return d.Dial(ctx, network, address)
		}
	}
	var d net.Dialer
	return d.DialContext(ctx, network, address)
}

// isTailnetRoute reports whether the address is a Tailscale CGNAT IP or a
// MagicDNS name, i.e. something that may need dialing through tsnet.
func isTailnetRoute(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" {
		return false
	}
	if strings.HasSuffix(host, ".ts.net") {
		return true
	}
	parts := strings.Split(host, ".")
	if len(parts) != 4 || parts[0] != "100" {
		return false
	}
	second, err := strconv.Atoi(parts[1])
	return err == nil && second >= 64 && second <= 127
}

// Probe checks WinRM connectivity and reports the remote PowerShell version.
func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	if r == nil {
		runner, err := p.NewRunner(h)
		if err != nil {
			return plugin.Detection{Detected: false, Status: "OFFLINE", Error: err.Error()}, nil
		}
		r = runner
	}
	out, err := winshell.Run(ctx, r, h, "$PSVersionTable.PSVersion.ToString()")
	if err != nil {
		return plugin.Detection{Detected: false, Status: "UNREACHABLE", Error: err.Error()}, nil
	}
	return plugin.Detection{
		Detected: true,
		Status:   "ONLINE",
		Details:  "PowerShell " + strings.TrimSpace(out),
	}, nil
}

// winrmHostInfo is the Windows identity projection returned by Read.
type winrmHostInfo struct {
	ComputerName string `json:"computerName"`
	Caption      string `json:"caption"`
	Version      string `json:"version"`
	Build        string `json:"build"`
	PSVersion    string `json:"psVersion"`
	IsAdmin      bool   `json:"isAdmin"`
}

const hostInfoScript = `$os = Get-CimInstance Win32_OperatingSystem
[pscustomobject]@{
  computerName = $env:COMPUTERNAME
  caption = $os.Caption
  version = $os.Version
  build = $os.BuildNumber
  psVersion = $PSVersionTable.PSVersion.ToString()
  isAdmin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
} | ConvertTo-Json -Compress`

// Read inspects the live WinRM transport and Windows identity of the target.
func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	if r == nil {
		return nil, fmt.Errorf("runner is nil")
	}
	out, err := winshell.Run(ctx, r, h, hostInfoScript)
	if err != nil {
		return nil, fmt.Errorf("winrm status read failed: %w", err)
	}
	var info winrmHostInfo
	if err := decodeSingle(out, &info); err != nil {
		return nil, fmt.Errorf("winrm status read returned unparseable output: %w", err)
	}

	// Connection settings are re-resolved for display only; a missing
	// credential must not hide the fact that the transport itself worked.
	payload := map[string]any{
		"status":       "ONLINE",
		"host":         h.HostRoute,
		"computerName": info.ComputerName,
		"osCaption":    info.Caption,
		"osVersion":    info.Version,
		"osBuild":      info.Build,
		"powershell":   info.PSVersion,
		"isAdmin":      info.IsAdmin,
		"authMethod":   effectiveAuthForDisplay(h),
		"port":         effectivePortForDisplay(h),
		"https":        effectiveHTTPSForDisplay(h),
	}
	if !info.IsAdmin {
		payload["warning"] = "the WinRM account is not a member of the local Administrators group; service and Hyper-V mutations will be rejected by Windows"
	}
	return map[string]any{"winrm": payload}, nil
}

func effectiveAuthForDisplay(h plugin.HostFacts) string {
	adapter := settingsAdapter()
	transportOverride, _ := overrideValue(h, OverrideWinRMType)
	authOverride, _ := overrideValue(h, OverrideAuthMethod)
	auth, err := normalizeAuthMethod(firstNonEmpty(transportOverride, authOverride), adapter.StringOrDefault(SettingsPageID, FieldAuthMethod, AuthNTLM))
	if err != nil {
		return "unsupported"
	}
	return auth
}

func effectivePortForDisplay(h plugin.HostFacts) int {
	if raw, ok := overrideValue(h, OverrideWinRMPort); ok {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			return parsed
		}
	}
	if raw, ok := overrideValue(h, "port"); ok {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			return parsed
		}
	}
	return settingsAdapter().IntOrDefault(SettingsPageID, FieldDefaultPort, DefaultPort)
}

func effectiveHTTPSForDisplay(h plugin.HostFacts) bool {
	if v, ok := parseOverrideBool(h, OverrideWinRMHTTPS); ok {
		return v
	}
	return effectivePortForDisplay(h) == DefaultHTTPSPort ||
		settingsAdapter().BoolOrDefault(SettingsPageID, FieldUseHTTPS, false)
}

// ManagementActions returns structured v2 actions for WinRM diagnostics.
func (p *Plugin) ManagementActions() []newapi.ManagementActionSpec {
	return []newapi.ManagementActionSpec{
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "test_connection",
				Label:       "Test WinRM Connection",
				Description: "Ping the Windows host over WinRM with ansible.windows.win_ping",
				Options:     []plugin.OptionSchema{},
			},
			Category:         newapi.ActionCategoryDiagnostic,
			Idempotent:       true,
			InvalidatesKinds: []plugin.Kind{plugin.KindConnection},
		},
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "gather_facts",
				Label:       "Gather Windows Facts",
				Description: "Collect Windows host facts via ansible.builtin.setup",
				Options: []plugin.OptionSchema{
					{
						Name:        "filter",
						Type:        "string",
						Required:    false,
						Default:     "*",
						Description: "Optional fact filter pattern passed to setup",
					},
				},
			},
			Category:         newapi.ActionCategoryDiagnostic,
			Idempotent:       true,
			InvalidatesKinds: []plugin.Kind{plugin.KindConnection},
		},
	}
}

// Actions enumerates mutation actions supported by the WinRM plugin.
func (p *Plugin) Actions() []plugin.ActionSpec {
	mgmt := p.ManagementActions()
	specs := make([]plugin.ActionSpec, len(mgmt))
	for i, m := range mgmt {
		specs[i] = m.ActionSpec
	}
	return specs
}

// ValidateAction validates options against the declared ManagementActionSpec.
func (p *Plugin) ValidateAction(h plugin.HostFacts, action string, opts map[string]any) error {
	norm := strings.TrimSpace(action)
	for _, spec := range p.ManagementActions() {
		if strings.EqualFold(spec.Name, norm) {
			return newapi.ValidateManagementOptions(spec, opts)
		}
	}
	return fmt.Errorf("unsupported %s action: %s", p.Meta().Name, action)
}

// ContextMenuEntries provides node-level WinRM context menu actions.
func (p *Plugin) ContextMenuEntries(ctx context.Context, h plugin.HostFacts) []newapi.ContextMenuEntry {
	if !p.Compatible(h) {
		return nil
	}
	meta := p.Meta()
	return newapi.NewContextMenuBuilder(meta.ID).
		WithTarget(newapi.TargetNode).
		WithGroup(string(meta.Kind)).
		AddAction("test_connection", "Test WinRM Connectivity", "network_check", "test_connection", 10).
		AddAction("gather_facts", "Gather Windows Facts", "info", "gather_facts", 20).
		Build()
}

// CompileTask adapts a typed v2 TaskRequest to the declarative TaskSpec compiler.
func (p *Plugin) CompileTask(ctx context.Context, h plugin.HostFacts, req newapi.TaskRequest) (plugin.TaskSpec, error) {
	action := strings.TrimSpace(req.Action)
	if action == "" && req.Params != nil {
		if a, ok := req.Params["action"].(string); ok {
			action = strings.TrimSpace(a)
		}
	}
	if action == "" {
		return plugin.TaskSpec{}, fmt.Errorf("action is required for plugin %s", p.Meta().ID)
	}
	return p.Compile(h, action, req.Params)
}

// Compile compiles a WinRM management action into a declarative Ansible TaskSpec.
func (p *Plugin) Compile(h plugin.HostFacts, action string, opts map[string]any) (plugin.TaskSpec, error) {
	if opts == nil {
		opts = map[string]any{}
	}
	if err := p.ValidateAction(h, action, opts); err != nil {
		return plugin.TaskSpec{}, err
	}

	switch strings.ToLower(strings.TrimSpace(action)) {
	case "test_connection":
		return plugin.TaskSpec{
			Name: "Verify WinRM connectivity",
			Steps: []plugin.TaskStep{
				{
					Name:   "Ping Windows host over WinRM",
					Module: "ansible.windows.win_ping",
					Params: map[string]any{},
				},
			},
		}, nil
	case "gather_facts":
		filter := "*"
		if v, ok := opts["filter"].(string); ok && strings.TrimSpace(v) != "" {
			filter = strings.TrimSpace(v)
		}
		return plugin.TaskSpec{
			Name: "Gather Windows host facts",
			Steps: []plugin.TaskStep{
				{
					Name:   "Collect facts via setup",
					Module: "ansible.builtin.setup",
					Params: map[string]any{"filter": filter},
				},
			},
		}, nil
	default:
		return plugin.TaskSpec{}, fmt.Errorf("unsupported winrm action: %s", action)
	}
}

// decodeSingle unmarshals a single JSON object, tolerating PowerShell's
// surrounding whitespace and BOM.
func decodeSingle(raw string, target any) error {
	trimmed := strings.TrimSpace(strings.TrimPrefix(raw, "\ufeff"))
	if trimmed == "" {
		return fmt.Errorf("empty output")
	}
	return json.Unmarshal([]byte(trimmed), target)
}

package nodeapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/cockpit"
	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
	"air-traffic-control/backend/pkg/ssh"
)

// CommandRunner defines the execution contract for dispatching commands to nodes.
type CommandRunner interface {
	RunNodeCommand(ctx context.Context, node *Object, command string, timeout time.Duration) (string, error)
}

type sshRunner struct {
	pool *ssh.ClientPool
}

// NewSSHRunner builds a CommandRunner backed by a persistent SSH connection pool,
// with a local execution shortcut matching TypeScript liveCluster.ts.
func NewSSHRunner(pool *ssh.ClientPool) CommandRunner {
	return &sshRunner{pool: pool}
}

// extractConnectionOverride reports the connection plugin a node pins in its
// plugin overrides (or its legacy activeConnection/connectionProtocol fields).
// An empty result means "probe automatically".
func extractConnectionOverride(node *Object) string {
	if node == nil {
		return ""
	}
	for _, field := range []string{"pluginOverrides", "overrides"} {
		if raw, ok := node.Get(field); ok && len(raw) > 0 && string(raw) != "null" {
			var m map[string]string
			if err := json.Unmarshal(raw, &m); err == nil {
				if conn := strings.TrimSpace(m["connection"]); conn != "" {
					return conn
				}
			}
		}
	}
	if activeConn, ok := node.GetString("activeConnection"); ok && strings.TrimSpace(activeConn) != "" {
		return strings.TrimSpace(activeConn)
	}
	if connProto, ok := node.GetString("connectionProtocol"); ok && strings.TrimSpace(connProto) != "" {
		return strings.TrimSpace(connProto)
	}
	return ""
}

// nodeStringOverrides merges a node's pluginOverrides and legacy overrides
// maps. pluginOverrides wins per key, mirroring extractConnectionOverride.
func nodeStringOverrides(node *Object) map[string]string {
	out := make(map[string]string)
	if node == nil {
		return out
	}
	for _, field := range []string{"pluginOverrides", "overrides"} {
		raw, ok := node.Get(field)
		if !ok || len(raw) == 0 || string(raw) == "null" {
			continue
		}
		var m map[string]string
		if err := json.Unmarshal(raw, &m); err != nil {
			continue
		}
		for k, v := range m {
			if _, taken := out[k]; !taken {
				out[k] = v
			}
		}
	}
	return out
}

// defaultKnownHostsFile returns ~/.ssh/known_hosts, or "" when the home
// directory cannot be resolved so pkg/ssh can report the error while building
// the host key callback (an ignore policy needs no file at all).
func defaultKnownHostsFile() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".ssh", "known_hosts")
}

// resolveHostKeyPolicy returns the effective host key policy for an SSH
// connection, matching the connection plugin's precedence: a valid per-node
// override wins; a non-empty but unknown override fails safe to accept-new
// without consulting the stored value; otherwise the datacenter-wide
// connection/ssh setting applies, validated the same way.
func resolveHostKeyPolicy(override string) string {
	if override = strings.TrimSpace(override); override != "" {
		switch override {
		case ssh.HostKeyPolicyAcceptNew, ssh.HostKeyPolicyStrict, ssh.HostKeyPolicyIgnore:
			return override
		}
		return ssh.HostKeyPolicyAcceptNew
	}

	stored := settingsframework.NewStoreAdapter(nil).StringOrDefault(
		ssh.SettingsPageID, ssh.SettingHostKeyPolicy, ssh.HostKeyPolicyAcceptNew)
	switch stored {
	case ssh.HostKeyPolicyAcceptNew, ssh.HostKeyPolicyStrict, ssh.HostKeyPolicyIgnore:
		return stored
	}
	return ssh.HostKeyPolicyAcceptNew
}

// resolveNodeHostKey returns the host key policy and known_hosts file for a
// node's SSH connections. The policy honors a per-node override first, then the
// datacenter-wide connection/ssh hostKeyPolicy setting, defaulting to
// accept-new. The known_hosts file is the override or ~/.ssh/known_hosts.
func resolveNodeHostKey(node *Object) (policy, knownHostsFile string) {
	overrides := nodeStringOverrides(node)
	policy = resolveHostKeyPolicy(overrides[ssh.OverrideHostKeyPolicy])
	knownHostsFile = strings.TrimSpace(overrides[ssh.OverrideKnownHostsFile])
	if knownHostsFile == "" {
		knownHostsFile = defaultKnownHostsFile()
	}
	return policy, knownHostsFile
}

// IsLocalNode reports whether the given node targets the controller host itself,
// in which case remote protocols (SSH) must be bypassed in favor of the local
// execution provider. An explicit connection plugin override always wins over
// address sniffing.
func IsLocalNode(node *Object) bool {
	if node == nil {
		return true
	}
	if connOverride := extractConnectionOverride(node); connOverride != "" {
		switch strings.ToLower(strings.TrimSpace(connOverride)) {
		case "connection/local", "local":
			return true
		case "connection/ssh", "ssh", "connection/tailscale", "tailscale", "tailscale-ssh", "winrm":
			return false
		}
	}
	if badge, _ := node.GetString("badge"); strings.EqualFold(strings.TrimSpace(badge), "LOCAL") {
		return true
	}
	if authMethod, _ := node.GetString("authMethod"); strings.HasPrefix(strings.ToLower(strings.TrimSpace(authMethod)), "local") {
		return true
	}

	ip, _ := node.GetString("ip")
	tailscaleIp, _ := node.GetString("tailscaleIp")
	tailscaleHost, _ := node.GetString("tailscaleHost")
	shortName, _ := node.GetString("shortName")
	name, _ := node.GetString("name")
	route := ip
	if route == "" {
		route = tailscaleIp
	}
	if route == "" {
		route = tailscaleHost
	}
	switch route {
	case "127.0.0.1", "localhost", "::1", "":
		return true
	}
	if shortName == "localhost" || name == "localhost" {
		return true
	}
	return false
}

// ResolveTargetHost selects the address a node should be reached on, taking an
// explicit connection override into account and collapsing local nodes onto the
// loopback address.
func ResolveTargetHost(node *Object) string {
	if node == nil {
		return ""
	}
	if IsLocalNode(node) {
		return "127.0.0.1"
	}

	ip, _ := node.GetString("ip")
	tailscaleIp, _ := node.GetString("tailscaleIp")
	tailscaleHost, _ := node.GetString("tailscaleHost")

	ip = strings.TrimSpace(ip)
	tailscaleIp = strings.TrimSpace(tailscaleIp)
	tailscaleHost = strings.TrimSpace(tailscaleHost)

	if conn := strings.ToLower(strings.TrimSpace(extractConnectionOverride(node))); conn == "connection/ssh" || conn == "ssh" {
		for _, candidate := range []string{ip, tailscaleIp, tailscaleHost} {
			if candidate != "" && candidate != "127.0.0.1" && candidate != "localhost" {
				return candidate
			}
		}
	}

	for _, candidate := range []string{tailscaleIp, ip, tailscaleHost} {
		if candidate != "" {
			return candidate
		}
	}
	return ""
}

// LocalRunner is a CommandRunner that executes commands directly on the
// controller host via exec.CommandContext, bypassing SSH entirely. It
// implements the standard node management interface (exec) for localhost.
type LocalRunner struct {
	Shell      string
	WorkingDir string
}

// NewLocalRunner builds a CommandRunner that always runs locally.
func NewLocalRunner(shell, workingDir string) CommandRunner {
	return &LocalRunner{Shell: shell, WorkingDir: workingDir}
}

func (r *LocalRunner) RunNodeCommand(ctx context.Context, node *Object, command string, timeout time.Duration) (string, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	shell := "sh"
	if r != nil && strings.TrimSpace(r.Shell) != "" {
		shell = strings.TrimSpace(r.Shell)
	}
	effectiveCommand := command
	cmd := exec.CommandContext(ctx, shell, "-c", effectiveCommand)
	// The shell may leave grandchildren (a pipeline, sleep) holding the
	// output pipe after the context kills the shell itself. Bound that wait
	// so a timeout returns promptly instead of blocking on the grandchild.
	cmd.WaitDelay = time.Second
	if r != nil && strings.TrimSpace(r.WorkingDir) != "" {
		cmd.Dir = strings.TrimSpace(r.WorkingDir)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("local execution failed (%w): %s", err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// CompositeRunner selects the local execution provider for localhost nodes and
// falls back to the SSH runner for remote nodes, preserving the standard node
// management interface across both.
type CompositeRunner struct {
	Local CommandRunner
	SSH   CommandRunner
}

// NewCompositeRunner builds a CommandRunner that routes localhost nodes to the
// local driver and remote nodes to SSH.
func NewCompositeRunner(local, ssh CommandRunner) CommandRunner {
	return &CompositeRunner{Local: local, SSH: ssh}
}

func (r *CompositeRunner) RunNodeCommand(ctx context.Context, node *Object, command string, timeout time.Duration) (string, error) {
	if IsLocalNode(node) && r.Local != nil {
		return r.Local.RunNodeCommand(ctx, node, command, timeout)
	}
	if r.SSH != nil {
		return r.SSH.RunNodeCommand(ctx, node, command, timeout)
	}
	return "", errors.New("no command runner available")
}

// nodeSSHConfig assembles the pooled SSH transport config for a remote node.
// Host key verification defaults to accept-new against ~/.ssh/known_hosts and
// honors the node's hostKeyPolicy/knownHostsFile overrides.
func nodeSSHConfig(node *Object, targetHost string, port int, user, vaultSecretID, authMethod string, timeout time.Duration) ssh.Config {
	policy, knownHostsFile := resolveNodeHostKey(node)
	return ssh.Config{
		Host:           targetHost,
		Port:           port,
		User:           user,
		VaultSecretID:  vaultSecretID,
		AuthMethod:     authMethod,
		Timeout:        timeout,
		HostKeyPolicy:  policy,
		KnownHostsFile: knownHostsFile,
	}
}

func (r *sshRunner) RunNodeCommand(ctx context.Context, node *Object, command string, timeout time.Duration) (string, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	ip, _ := node.GetString("ip")
	nodeID, _ := node.GetString("id")
	tailscaleHost, _ := node.GetString("tailscaleHost")
	tailscaleIp, _ := node.GetString("tailscaleIp")
	sshUser, _ := node.GetString("sshUser")
	vaultSecretID, _ := node.GetString("vaultSecretId")
	authMethod, _ := node.GetString("authMethod")
	privMethod, _ := node.GetString("privilegeMethod")
	port := 22
	if rawPort, ok := node.Get("port"); ok {
		if p := parsePositiveInt(rawPort); p > 0 {
			port = p
		}
	}

	effectiveUser := sshUser
	if effectiveUser == "" {
		effectiveUser = "core"
	}
	effectiveCommand := command
	if (privMethod == "run0" || privMethod == "doas") && (strings.HasPrefix(command, "sudo ") || strings.HasPrefix(command, "sudo -n ")) {
		effectiveCommand = cockpit.WrapElevatedCommand(command, cockpit.ElevationMethod(privMethod), effectiveUser)
	}

	isLocal := ip == "127.0.0.1" ||
		ip == "localhost" ||
		ip == "::1"

	if isLocal {
		cmd := exec.CommandContext(ctx, "sh", "-c", effectiveCommand)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return string(out), fmt.Errorf("local command failed (%w): %s", err, strings.TrimSpace(string(out)))
		}
		return string(out), nil
	}

	if r.pool == nil {
		return "", errors.New("ssh client pool is nil")
	}

	targetHost := tailscaleIp
	if targetHost == "" {
		targetHost = ip
	}
	if targetHost == "" {
		targetHost = tailscaleHost
	}
	if targetHost == "" {
		return "", errors.New("no host address available for node")
	}

	cfg := nodeSSHConfig(node, targetHost, port, effectiveUser, vaultSecretID, authMethod, timeout)

	// Tailnet peers are reached over ATC's own tsnet node: the controller has no
	// host-level tailscaled route, so a bare TCP dial to 100.64.0.0/10 times out.
	if isTailnetRoute(targetHost) {
		facts := plugin.HostFacts{NodeID: nodeID, HostRoute: targetHost}
		if d, derr := plugin.ResolveDialer(facts); derr == nil {
			cfg.Dialer = d.Dial
		}
	}

	return r.pool.RunCommand(ctx, cfg, effectiveCommand)
}

// isTailnetRoute reports whether the address is a Tailscale CGNAT IP or a
// MagicDNS name, i.e. something that must be dialed through tsnet.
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

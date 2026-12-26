package onboarding

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/plugin/settingsframework"
	"air-traffic-control/backend/pkg/ssh"
	gossh "golang.org/x/crypto/ssh"
)

// SSHPool is the narrow execution seam satisfied by *pkg/ssh.ClientPool.
type SSHPool interface {
	RunCommand(ctx context.Context, cfg ssh.Config, command string) (string, error)
}

// SSHRunnerOptions configures SSHCommandRunner.
type SSHRunnerOptions struct {
	Timeout               time.Duration
	HostKeyPolicy         string
	KnownHostsFile        string
	ResolveHostKeyPolicy  func() string
	DefaultKnownHostsFile func() string
}

// SSHCommandRunner executes onboarding commands over a pooled SSH transport.
type SSHCommandRunner struct {
	pool                                        SSHPool
	timeout                                     time.Duration
	hostKeyPolicy, knownHostsFile               string
	resolveHostKeyPolicy, defaultKnownHostsFile func() string
}

var _ SSHPool = (*ssh.ClientPool)(nil)
var _ CommandRunner = (*SSHCommandRunner)(nil)

// NewSSHCommandRunner constructs a CommandRunner backed by pool.
func NewSSHCommandRunner(pool SSHPool, opts SSHRunnerOptions) *SSHCommandRunner {
	if opts.Timeout <= 0 {
		opts.Timeout = defaultOperationTimeout
	}
	if opts.ResolveHostKeyPolicy == nil {
		opts.ResolveHostKeyPolicy = defaultHostKeyPolicy
	}
	if opts.DefaultKnownHostsFile == nil {
		opts.DefaultKnownHostsFile = defaultKnownHostsFile
	}
	return &SSHCommandRunner{
		pool: pool, timeout: opts.Timeout,
		hostKeyPolicy: strings.TrimSpace(opts.HostKeyPolicy), knownHostsFile: strings.TrimSpace(opts.KnownHostsFile),
		resolveHostKeyPolicy: opts.ResolveHostKeyPolicy, defaultKnownHostsFile: opts.DefaultKnownHostsFile,
	}
}

// Run executes cmd against target over SSH, translating remote *gossh.ExitError
// statuses into CommandResult.ExitCode so read-only probes observe non-zero exits.
func (r *SSHCommandRunner) Run(ctx context.Context, target Target, cmd string) (CommandResult, error) {
	if r == nil || r.pool == nil {
		return CommandResult{}, fmt.Errorf("%w: ssh client pool is not configured", ErrUnavailable)
	}
	address, user := strings.TrimSpace(target.Address), strings.TrimSpace(target.SSHUser)
	if address == "" || user == "" || strings.TrimSpace(cmd) == "" {
		return CommandResult{}, validationError("address, sshUser, and command are required")
	}
	port, err := normalizeSSHPort(target.Port)
	if err != nil {
		return CommandResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return CommandResult{}, err
	}
	timeout := r.timeout
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining > 0 && remaining < timeout {
			timeout = remaining
		}
	}
	policy, knownHosts := r.hostKeyPolicy, r.knownHostsFile
	if policy == "" {
		policy = r.resolveHostKeyPolicy()
	}
	if knownHosts == "" {
		knownHosts = strings.TrimSpace(r.defaultKnownHostsFile())
	}
	cfg := ssh.Config{
		Host: address, Port: port, User: user, Timeout: timeout,
		HostKeyPolicy: normalizeHostKeyPolicy(policy), KnownHostsFile: knownHosts,
	}
	out, err := r.pool.RunCommand(ctx, cfg, cmd)
	if err == nil {
		return CommandResult{Stdout: out, ExitCode: 0}, nil
	}
	var exitErr *gossh.ExitError
	if errors.As(err, &exitErr) {
		return CommandResult{Stdout: out, ExitCode: exitErr.ExitStatus()}, nil
	}
	return CommandResult{}, err
}

func normalizeSSHPort(port int) (int, error) {
	if port == 0 {
		return DefaultSSHPort, nil
	}
	if port < 0 || port > 65535 {
		return 0, validationError("port must be between 1 and 65535")
	}
	return port, nil
}

func normalizeHostKeyPolicy(policy string) string {
	switch p := strings.TrimSpace(policy); p {
	case ssh.HostKeyPolicyAcceptNew, ssh.HostKeyPolicyStrict, ssh.HostKeyPolicyIgnore:
		return p
	default:
		return ssh.HostKeyPolicyAcceptNew
	}
}

func defaultHostKeyPolicy() string {
	return settingsframework.NewStoreAdapter(nil).StringOrDefault(ssh.SettingsPageID, ssh.SettingHostKeyPolicy, ssh.HostKeyPolicyAcceptNew)
}

func defaultKnownHostsFile() string {
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".ssh", "known_hosts")
	}
	return ""
}

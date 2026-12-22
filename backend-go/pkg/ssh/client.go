package ssh

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"time"

	"air-traffic-control/backend/pkg/types"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// Config represents credentials for SSH connections.
//
// VaultSecretID names an Ansible Vault variable stored in the coordinator's
// vault_variables table. When set, the pooled transport decrypts it at connect
// time (see pkg/secrets) and uses it ahead of ssh-agent. Literal Password and
// PrivateKey remain supported for callers that already hold credentials.
type Config struct {
	Host          string
	Port          int
	User          string
	Password      string
	PrivateKey    []byte
	Passphrase    string
	VaultSecretID string
	AuthMethod    string
	NodeType      types.NodeType
	Timeout       time.Duration
	// HostKeyPolicy selects host key verification: "accept-new", "strict" or
	// "ignore" (see HostKeyCallback). An empty value is the legacy back-compat
	// behavior, ssh.InsecureIgnoreHostKey; the node SSH paths in pkg/nodeapi
	// always set a policy, defaulting to accept-new.
	HostKeyPolicy string
	// KnownHostsFile is the known_hosts file verified against. When empty,
	// strict and accept-new default to ~/.ssh/known_hosts; ignore needs none.
	KnownHostsFile string
	// Dialer optionally transports the underlying TCP connection (for example
	// over ATC's own tsnet node when the host has no local tailscaled route).
	// When nil a direct TCP dial is used.
	Dialer func(ctx context.Context, network, address string) (net.Conn, error)
}

// ClientManager handles pooling and lifecycle of SSH sessions
type ClientManager struct {
	pool *ClientPool
}

// NewClientManager initializes a thread-safe connection pool
func NewClientManager() *ClientManager {
	return &ClientManager{
		pool: NewClientPool(PoolConfig{
			MaxSessionsPerHost: DefaultMaxSessionsPerHost,
			HeartbeatInterval:  DefaultHeartbeatInterval,
		}),
	}
}

// Pool returns the underlying ClientPool.
func (m *ClientManager) Pool() *ClientPool {
	return m.pool
}

func resolveAgentSocketPath() string {
	if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" {
		if _, err := os.Stat(sock); err == nil {
			return sock
		}
	}
	uid := os.Getuid()
	candidates := []string{
		fmt.Sprintf("/run/user/%d/ssh-agent.socket", uid),
		fmt.Sprintf("/run/user/%d/keyring/ssh", uid),
		fmt.Sprintf("/run/user/%d/gnupg/S.gpg-agent.ssh", uid),
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return ""
}

func getSSHAgentAuthMethod() (ssh.AuthMethod, io.Closer) {
	sock := resolveAgentSocketPath()
	if sock == "" {
		return nil, nil
	}
	conn, err := net.Dial("unix", sock)
	if err != nil {
		return nil, nil
	}
	agentClient := agent.NewClient(conn)
	return ssh.PublicKeysCallback(agentClient.Signers), conn
}

// defaultSSHTimeout bounds client setup and command execution when the caller
// did not set Config.Timeout. Without it a caller that never configured a
// timeout would inherit context.Background() and could wait forever.
const defaultSSHTimeout = 60 * time.Second

// boundedContext derives the deadline used for pool operations from the
// config's Timeout, falling back to defaultSSHTimeout. The caller must always
// cancel the returned context.
func boundedContext(cfg Config) (context.Context, context.CancelFunc) {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultSSHTimeout
	}
	return context.WithTimeout(context.Background(), timeout)
}

// GetClient retrieves or dials an SSH client
func (m *ClientManager) GetClient(cfg Config) (*ssh.Client, error) {
	ctx, cancel := boundedContext(cfg)
	defer cancel()
	return m.pool.GetClient(ctx, cfg)
}

// RunCommand executes a command remotely and returns output using channel multiplexing
func (m *ClientManager) RunCommand(cfg Config, command string) (string, error) {
	ctx, cancel := boundedContext(cfg)
	defer cancel()
	return m.pool.RunCommand(ctx, cfg, command)
}

// OpenPTY opens an interactive pseudo-terminal for web sockets / xterm.js
func (m *ClientManager) OpenPTY(cfg Config, termType string, rows, cols int, stdin io.Reader, stdout io.Writer) error {
	client, err := m.GetClient(cfg)
	if err != nil {
		return err
	}

	session, err := client.NewSession()
	if err != nil {
		return err
	}
	defer session.Close()

	modes := ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 14400,
		ssh.TTY_OP_OSPEED: 14400,
	}

	if err := session.RequestPty(termType, rows, cols, modes); err != nil {
		return fmt.Errorf("request for pseudo terminal failed: %w", err)
	}

	session.Stdin = stdin
	session.Stdout = stdout
	session.Stderr = stdout

	// For Linux: bash or cockpit-bridge session
	// For Windows: powershell or cmd
	// For Switch: default shell
	shell := "/bin/bash"
	if cfg.NodeType == types.NodeTypeWindows {
		shell = "powershell.exe"
	} else if cfg.NodeType == types.NodeTypeRouterSwitch {
		shell = "" // default cli shell
	}

	if shell != "" {
		if err := session.Start(shell); err != nil {
			return err
		}
	} else {
		if err := session.Shell(); err != nil {
			return err
		}
	}

	return session.Wait()
}

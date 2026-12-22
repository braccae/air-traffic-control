package ssh

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Host key verification policies for SSH connections. They mirror the
// hostKeyPolicy settings field and the OpenSSH StrictHostKeyChecking values.
const (
	HostKeyPolicyAcceptNew = "accept-new"
	HostKeyPolicyStrict    = "strict"
	HostKeyPolicyIgnore    = "ignore"
)

// Datacenter-wide SSH transport settings page and the host key field read from
// it. The page is declared by the SSH connection plugin; every SSH client
// resolves these names from here so there is no second literal to drift.
const (
	SettingsPageID       = "connection/ssh"
	SettingHostKeyPolicy = "hostKeyPolicy"
)

// Per-host override keys read by the connection layer in addition to the
// datacenter-wide settings page values.
const (
	OverrideHostKeyPolicy  = "hostKeyPolicy"
	OverrideKnownHostsFile = "knownHostsFile"
)

// hostKeyWriteMu serializes known_hosts appends made by HostKeyCallback when
// the caller does not supply its own mutex.
var hostKeyWriteMu sync.Mutex

// HostKeyCallback builds the ssh.HostKeyCallback for the given policy.
//
//   - ignore: accepts any host key. Explicitly insecure; it exists only for
//     hosts where verification is impossible, and it is the only branch that
//     may use ssh.InsecureIgnoreHostKey.
//   - strict: verifies against known_hosts and rejects unknown hosts as well as
//     changed keys.
//   - accept-new: verifies against known_hosts, but an unknown host key is
//     appended to the file and accepted. A changed key is always rejected and
//     nothing is written. If the new key cannot be persisted the connection
//     fails closed instead of silently degrading to ignore (a deliberate
//     deviation from OpenSSH, which only warns).
//   - empty or unknown: treated as accept-new.
//
// @cert-authority lines are honored by knownhosts.New, so a host certificate
// signed by a trusted CA is accepted in strict and accept-new mode alike.
//
// Appends are serialized by mu; a nil mu uses the package-level mutex.
func HostKeyCallback(policy, knownHostsFile string, mu *sync.Mutex) (ssh.HostKeyCallback, error) {
	if mu == nil {
		mu = &hostKeyWriteMu
	}

	switch policy {
	case HostKeyPolicyIgnore:
		// Deliberately insecure: no host key verification.
		return ssh.InsecureIgnoreHostKey(), nil
	case HostKeyPolicyStrict, HostKeyPolicyAcceptNew:
	default:
		policy = HostKeyPolicyAcceptNew
	}

	verify, err := knownhosts.New(knownHostsFile)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("failed to load known_hosts file %s: %w", knownHostsFile, err)
		}
		if policy == HostKeyPolicyStrict {
			return nil, fmt.Errorf(
				"known_hosts file %s does not exist: add the host key (for example with ssh-keyscan) or set hostKeyPolicy=%s",
				knownHostsFile, HostKeyPolicyAcceptNew,
			)
		}
		// accept-new treats a missing file as an empty trust store: the first
		// verified connection creates it.
		return func(hostname string, _ net.Addr, key ssh.PublicKey) error {
			if appendErr := appendKnownHost(knownHostsFile, hostname, key, mu); appendErr != nil {
				return fmt.Errorf("host key for %s is not trusted and could not be saved to %s: %w (refusing to connect)", hostname, knownHostsFile, appendErr)
			}
			return nil
		}, nil
	}

	if policy == HostKeyPolicyStrict {
		return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
			if err := verify(hostname, remote, key); err != nil {
				return fmt.Errorf("host key verification failed for %s against %s: %w", hostname, knownHostsFile, err)
			}
			return nil
		}, nil
	}

	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		err := verify(hostname, remote, key)
		if err == nil {
			return nil
		}

		var keyErr *knownhosts.KeyError
		if errors.As(err, &keyErr) {
			if len(keyErr.Want) > 0 {
				return fmt.Errorf("host key verification failed for %s: the key differs from the one recorded in %s (possible man-in-the-middle); refusing to connect and not updating the file: %w", hostname, knownHostsFile, err)
			}
			if appendErr := appendKnownHost(knownHostsFile, hostname, key, mu); appendErr != nil {
				return fmt.Errorf("host key for %s is not trusted and could not be saved to %s: %w (refusing to connect)", hostname, knownHostsFile, appendErr)
			}
			return nil
		}

		return fmt.Errorf("host key verification failed for %s against %s: %w", hostname, knownHostsFile, err)
	}, nil
}

// hostKeyCallbackForConfig resolves the host key callback for a client Config.
//
// An empty HostKeyPolicy preserves the historical behavior of this package
// (ssh.InsecureIgnoreHostKey) for callers that have not opted into
// verification, and "ignore" selects it explicitly. "strict" and "accept-new"
// verify against KnownHostsFile, defaulting to ~/.ssh/known_hosts. Any other
// non-empty policy is treated as accept-new. A callback construction error is
// returned to the caller: it never silently degrades to ignore.
func hostKeyCallbackForConfig(cfg Config, mu *sync.Mutex) (ssh.HostKeyCallback, error) {
	switch cfg.HostKeyPolicy {
	case "":
		// Legacy back-compat: no policy configured means no verification.
		// Node SSH paths always set a policy (see pkg/nodeapi).
		return ssh.InsecureIgnoreHostKey(), nil
	case HostKeyPolicyIgnore:
		return HostKeyCallback(cfg.HostKeyPolicy, cfg.KnownHostsFile, mu)
	}

	knownHostsFile := cfg.KnownHostsFile
	if knownHostsFile == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("cannot resolve the default known_hosts file (~/.ssh/known_hosts): %w", err)
		}
		knownHostsFile = filepath.Join(home, ".ssh", "known_hosts")
	}
	return HostKeyCallback(cfg.HostKeyPolicy, knownHostsFile, mu)
}

// appendKnownHost records a newly trusted host key in known_hosts. The parent
// directory is created 0700 and the file 0600 (OpenSSH expectations), and
// appends are serialized by mu so concurrent handshakes cannot interleave.
func appendKnownHost(file, hostname string, key ssh.PublicKey, mu *sync.Mutex) error {
	line := knownhosts.Line([]string{knownhosts.Normalize(hostname)}, key)
	dir := filepath.Dir(file)

	mu.Lock()
	defer mu.Unlock()

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create known_hosts directory %s: %w", dir, err)
	}
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open %s: %w", file, err)
	}
	if _, err := io.WriteString(f, line+"\n"); err != nil {
		_ = f.Close()
		return fmt.Errorf("append to %s: %w", file, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", file, err)
	}
	return nil
}

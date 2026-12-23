package sshca

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// certAuthorityPrefix starts every host certificate trust line.
const certAuthorityPrefix = "@cert-authority "

// ErrConflictingAuthority reports a known_hosts @cert-authority line for the
// same host pattern but a different CA key: appending ours would silently
// trust two CAs for that pattern, so the write is refused.
var ErrConflictingAuthority = errors.New("sshca: known_hosts already trusts a different CA for this pattern")

// knownHostsWriteMu serializes EnsureKnownHostsLine appends, like
// hostKeyWriteMu in pkg/ssh serializes the connection layer's writes.
var knownHostsWriteMu sync.Mutex

// EnsureKnownHostsLine appends line to file unless the same CA key is already
// trusted for its host pattern. A trust is identified by (pattern, CA key), so
// an existing line with a trailing comment or extra whitespace is not appended
// again. It returns added=false when the trust already exists and
// ErrConflictingAuthority (wrapped) when a different @cert-authority key is
// trusted for the same pattern; a conflict wins over an existing trust.
// Appends are serialized; the parent directory is created 0700 and the file
// 0600 (OpenSSH expectations).
func EnsureKnownHostsLine(file, line string) (added bool, err error) {
	if strings.TrimSpace(file) == "" {
		return false, errors.New("sshca: known_hosts file is required")
	}
	if !strings.HasPrefix(line, certAuthorityPrefix) || strings.ContainsAny(line, "\n\r") {
		return false, errors.New("sshca: known_hosts line must be a single @cert-authority line")
	}
	pattern := authorityPattern(line)
	if pattern == "" {
		return false, errors.New("sshca: known_hosts line has no host pattern")
	}
	wantKey, ok := authorityKey(strings.Fields(line))
	if !ok {
		return false, errors.New("sshca: known_hosts line has no CA key")
	}

	knownHostsWriteMu.Lock()
	defer knownHostsWriteMu.Unlock()

	existing, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("read known_hosts file %s: %w", file, err)
	}
	conflict, trusted := false, false
	for _, raw := range strings.Split(string(existing), "\n") {
		fields := strings.Fields(strings.TrimSuffix(raw, "\r"))
		if len(fields) < 2 || fields[0] != "@cert-authority" || fields[1] != pattern {
			continue
		}
		if key, ok := authorityKey(fields); ok && key == wantKey {
			trusted = true
			continue
		}
		conflict = true
	}
	if conflict {
		return false, fmt.Errorf("%w: %s", ErrConflictingAuthority, pattern)
	}
	if trusted {
		return false, nil
	}

	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, fmt.Errorf("create known_hosts directory %s: %w", dir, err)
	}
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return false, fmt.Errorf("open known_hosts file %s: %w", file, err)
	}
	payload := line + "\n"
	if len(existing) > 0 && !strings.HasSuffix(string(existing), "\n") {
		payload = "\n" + payload
	}
	if _, err := f.WriteString(payload); err != nil {
		_ = f.Close()
		return false, fmt.Errorf("append to known_hosts file %s: %w", file, err)
	}
	if err := f.Close(); err != nil {
		return false, fmt.Errorf("close known_hosts file %s: %w", file, err)
	}
	return true, nil
}

// authorityPattern returns the host pattern of a @cert-authority line, or "".
func authorityPattern(line string) string {
	fields := strings.Fields(line)
	if len(fields) < 2 || fields[0] != "@cert-authority" {
		return ""
	}
	return fields[1]
}

// authorityKey returns the CA key identity of a @cert-authority line's fields,
// "<key type> <base64 key>". It reports false when the line carries no key.
func authorityKey(fields []string) (string, bool) {
	if len(fields) < 4 {
		return "", false
	}
	return fields[2] + " " + fields[3], true
}

// defaultKnownHostsFile is the file pkg/ssh reads by default.
func defaultKnownHostsFile() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("sshca: resolve home directory: %w", err)
	}
	return filepath.Join(home, ".ssh", "known_hosts"), nil
}

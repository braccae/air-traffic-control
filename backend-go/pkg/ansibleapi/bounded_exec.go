package ansibleapi

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"time"
)

// Subprocess budgets for the Ansible and uv tools this package shells out to.
// Version probes must fail fast, read-only listings may be slow on a loaded
// controller, and installs talk to Galaxy or PyPI over the network.
const (
	shortCommandTimeout  = 15 * time.Second
	mediumCommandTimeout = 60 * time.Second
	longCommandTimeout   = 10 * time.Minute
)

// runBounded builds a command bound to a context deadline and returns that
// context so callers can tell a deadline expiry from a real process failure.
// The caller must always invoke the returned cancel function.
func runBounded(timeout time.Duration, name string, args ...string) (*exec.Cmd, context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	return exec.CommandContext(ctx, name, args...), ctx, cancel
}

// runBoundedCombined runs a bounded command and returns its combined output.
// The returned error names the binary and budget when the deadline expired.
func runBoundedCombined(timeout time.Duration, name string, args ...string) ([]byte, error) {
	cmd, ctx, cancel := runBounded(timeout, name, args...)
	defer cancel()
	out, err := cmd.CombinedOutput()
	return out, boundedCommandError(ctx, name, timeout, err)
}

// boundedCommandError annotates a deadline expiry with the binary and its
// budget. os/exec reports the kill as "signal: killed", so the deadline is
// read from the command's context instead of the returned error.
func boundedCommandError(ctx context.Context, name string, timeout time.Duration, err error) error {
	if err == nil {
		return nil
	}
	if ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%s timed out after %s: %w", filepath.Base(name), timeout, ctx.Err())
	}
	return err
}

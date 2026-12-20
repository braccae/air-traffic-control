package ssh

// Residual coverage for the pool lifecycle arms that the existing offline
// fakes do not reach. Every test below is in-process and loopback only, and
// ordering between goroutines is established by mutex ownership plus a
// goroutine-stack observation helper, never by sleeping.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/types"
)

// waitForStack parks the caller until one goroutine's stack contains every
// marker. It is the no-sleep replacement for "give the goroutine a moment":
// the test only proceeds once the target goroutine is provably blocked at the
// expected point (for example inside sync.Mutex.Lock called from isClosed).
func waitForStack(t *testing.T, markers ...string) {
	t.Helper()
	buf := make([]byte, 4<<20)
	deadline := time.Now().Add(30 * time.Second)
	for {
		n := runtime.Stack(buf, true)
		for _, block := range strings.Split(string(buf[:n]), "\n\n") {
			if containsAllMarkers(block, markers) {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for a goroutine stack containing %q\n%s", markers, buf[:n])
		}
		runtime.Gosched()
	}
}

func containsAllMarkers(block string, markers []string) bool {
	for _, marker := range markers {
		if !strings.Contains(block, marker) {
			return false
		}
	}
	return true
}

// TestClientPoolConnForClosedUnderWriteLock covers pool.go:154.3-155.1, the
// second `if p.closed` check that only runs after connFor has passed the read
// lock and is waiting for the write lock.
func TestClientPoolConnForClosedUnderWriteLock(t *testing.T) {
	ctx := context.Background()
	d := newFakeDialer(t, fakeBehavior{})
	p := newFakePool(t, d)
	cfg := fakeConfig("close-under-lock", d)

	if _, err := p.GetClient(ctx, cfg); err != nil {
		t.Fatalf("GetClient: %v", err)
	}
	p.mu.RLock()
	pc := p.clients[poolKey(cfg, "agent")]
	p.mu.RUnlock()
	if pc == nil {
		t.Fatal("pooled client not found")
	}
	// Mark the pooled client closed while it stays in the map: connFor then
	// has to fall through to the write lock instead of returning at pool.go:147.
	pc.close()

	// Hold the client mutex so connFor parks in isClosed (pool.go:146), i.e.
	// between the read-lock lookup and the write-lock re-check.
	pc.mu.Lock()

	type connResult struct {
		pc  *pooledClient
		err error
	}
	connDone := make(chan connResult, 1)
	go func() {
		got, err := p.connFor(ctx, cfg)
		connDone <- connResult{pc: got, err: err}
	}()
	waitForStack(t, "ClientPool).connFor", "Mutex).Lock")

	closeDone := make(chan error, 1)
	go func() { closeDone <- p.Close() }()
	// Close has set p.closed and is now blocked in pc.close() on the mutex we
	// still hold, so it cannot release p.mu until we let go.
	waitForStack(t, "ClientPool).Close", "Mutex).Lock")

	pc.mu.Unlock()

	if err := <-closeDone; err != nil {
		t.Fatalf("Close: %v", err)
	}
	res := <-connDone
	if res.err == nil || !strings.Contains(res.err.Error(), "pool is closed") {
		t.Fatalf("connFor = (%v, %v), want a closed-pool error", res.pc, res.err)
	}
	if res.pc != nil {
		t.Fatalf("connFor returned a client from a closed pool: %+v", res.pc)
	}
}

// TestClientPoolConnForDoubleCheckAfterMapReplacement covers
// pool.go:159.3-160.1, the success arm of the write-lock double check.
func TestClientPoolConnForDoubleCheckAfterMapReplacement(t *testing.T) {
	ctx := context.Background()
	p := newFakePool(t, newFakeDialer(t))
	cfg := Config{Host: "double-check", Timeout: time.Second}
	key := poolKey(cfg, "agent")

	stale := &pooledClient{key: key, closed: true, semaphore: make(chan struct{}, 1)}
	fresh := &pooledClient{key: key, semaphore: make(chan struct{}, 1)}
	p.mu.Lock()
	p.clients[key] = stale
	p.mu.Unlock()

	// Hold the stale client's mutex so connFor reads it from the map and then
	// parks in isClosed, giving the test a deterministic window to swap it.
	stale.mu.Lock()

	type connResult struct {
		pc  *pooledClient
		err error
	}
	connDone := make(chan connResult, 1)
	go func() {
		got, err := p.connFor(ctx, cfg)
		connDone <- connResult{pc: got, err: err}
	}()
	waitForStack(t, "ClientPool).connFor", "Mutex).Lock")

	p.mu.Lock()
	p.clients[key] = fresh
	p.mu.Unlock()
	stale.mu.Unlock()

	res := <-connDone
	if res.err != nil {
		t.Fatalf("connFor: %v", res.err)
	}
	if res.pc != fresh {
		t.Fatalf("connFor returned %p, want the fresh client %p", res.pc, fresh)
	}
}

// TestReleaseSessionWithoutSlot covers pool.go:313.10, the default arm of
// releaseSession (zero statements, but it removes the block from the profile).
func TestReleaseSessionWithoutSlot(t *testing.T) {
	p := newFakePool(t, newFakeDialer(t))
	pc := &pooledClient{semaphore: make(chan struct{}, 1)}

	p.releaseSession(pc) // nothing acquired: must hit the default arm
	if got := len(pc.semaphore); got != 0 {
		t.Fatalf("semaphore length after empty release = %d, want 0", got)
	}

	if err := p.acquireSession(context.Background(), pc); err != nil {
		t.Fatalf("acquireSession: %v", err)
	}
	if got := len(pc.semaphore); got != 1 {
		t.Fatalf("semaphore length after acquire = %d, want 1", got)
	}
	p.releaseSession(pc)
	if got := len(pc.semaphore); got != 0 {
		t.Fatalf("semaphore length after release = %d, want 0", got)
	}
}

// TestRunCommandWindowsEncodeError covers pool.go:366.4-367.1: a Windows node
// rejects a whitespace-only PowerShell script before the session runs.
func TestRunCommandWindowsEncodeError(t *testing.T) {
	d := newFakeDialer(t, fakeBehavior{})
	p := newFakePool(t, d)
	cfg := fakeConfig("windows-empty", d)
	cfg.NodeType = types.NodeTypeWindows

	_, err := p.RunCommand(context.Background(), cfg, "   ")
	if err == nil || !strings.Contains(err.Error(), "powershell script is empty") {
		t.Fatalf("RunCommand = %v, want the winshell encode error", err)
	}
	if d.Calls() != 1 {
		t.Fatalf("dial calls = %d, want 1", d.Calls())
	}
}

// TestResolveAgentSocketPathFallbackInvariant documents the one remaining
// coverage ceiling while checking the fallback branch that is reachable.
//
// CEILING: client.go:73.4-74.1 (the `return c` inside the candidate loop).
// The guard is `if _, err := os.Stat(c); err == nil` over a hardcoded list
// (/run/user/<uid>/ssh-agent.socket, /run/user/<uid>/keyring/ssh,
// /run/user/<uid>/gnupg/S.gpg-agent.ssh). Reaching it requires SSH_AUTH_SOCK
// to be unset or nonexistent AND a real agent socket to already exist at one
// of those absolute host paths. The list has no injection seam, and creating
// sockets under /run/user is host state shared with other runs, so this line
// is intentionally left uncovered. This test asserts the fallback invariant
// instead: with a missing SSH_AUTH_SOCK the result is either empty or exactly
// one of the documented candidates.
func TestResolveAgentSocketPathFallbackInvariant(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(t.TempDir(), "missing.sock"))

	uid := os.Getuid()
	candidates := []string{
		fmt.Sprintf("/run/user/%d/ssh-agent.socket", uid),
		fmt.Sprintf("/run/user/%d/keyring/ssh", uid),
		fmt.Sprintf("/run/user/%d/gnupg/S.gpg-agent.ssh", uid),
	}

	got := resolveAgentSocketPath()
	if got == "" {
		return
	}
	if !slices.Contains(candidates, got) {
		t.Fatalf("resolveAgentSocketPath = %q, want one of %v", got, candidates)
	}
}

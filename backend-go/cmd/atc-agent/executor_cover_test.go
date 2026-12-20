package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExecutorExecuteCanceledContext covers the context.Canceled arm of
// Execute (distinct from the deadline arm covered by TestExecutorExecute).
func TestExecutorExecuteCanceledContext(t *testing.T) {
	e := &Executor{Shell: "/bin/sh"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	resp := e.Execute(ctx, "sleep 5")
	if !strings.Contains(resp.GetError(), "command canceled") {
		t.Fatalf("canceled response = %+v, want a command canceled error", resp)
	}
	if resp.GetExitCode() != -1 {
		t.Errorf("exit code = %d, want -1", resp.GetExitCode())
	}
}

// TestExecutorExecuteDefaultShell covers the shell default after trimming:
// a whitespace-only Shell falls back to /bin/sh.
func TestExecutorExecuteDefaultShell(t *testing.T) {
	e := &Executor{Shell: "   "}
	resp := e.Execute(context.Background(), "echo default-shell")
	if resp.GetError() != "" || resp.GetExitCode() != 0 {
		t.Fatalf("response = %+v", resp)
	}
	if got := string(resp.GetOutput()); !strings.Contains(got, "default-shell") {
		t.Errorf("output = %q", got)
	}
}

// TestExecutorOutputCapBoundary pins the cap boundary: exactly max bytes is
// not truncated, one byte more is.
func TestExecutorOutputCapBoundary(t *testing.T) {
	const max = 8
	e := &Executor{Shell: "/bin/sh", MaxOutputBytes: max}

	resp := e.Execute(context.Background(), "printf 'aaaaaaaa'")
	if got := string(resp.GetOutput()); got != "aaaaaaaa" {
		t.Errorf("exact-cap output = %q, want 8 bytes", got)
	}
	if resp.GetTruncated() {
		t.Error("output of exactly max bytes must not be truncated")
	}

	resp = e.Execute(context.Background(), "printf 'aaaaaaaaa'")
	if got := len(resp.GetOutput()); got != max {
		t.Errorf("over-cap output length = %d, want %d", got, max)
	}
	if !resp.GetTruncated() {
		t.Error("output over the cap must be truncated")
	}
}

// TestBuildCommand covers the direct-exec empty argv guard and the argv
// splitting of a command with extra spaces.
func TestBuildCommand(t *testing.T) {
	direct := &Executor{DirectExec: true}
	if _, err := direct.buildCommand(context.Background(), "   "); err == nil || !strings.Contains(err.Error(), "command is required") {
		t.Fatalf("blank direct command error = %v", err)
	}

	cmd, err := direct.buildCommand(context.Background(), "  echo   a  b  ")
	if err != nil {
		t.Fatalf("buildCommand: %v", err)
	}
	if got, want := strings.Join(cmd.Args, "|"), "echo|a|b"; got != want {
		t.Errorf("argv = %q, want %q", got, want)
	}
}

// TestCheckCommandAllowed covers the empty-command guard, the blank allowlist
// entry and matching by base name when both the command and the entry carry a
// path.
func TestCheckCommandAllowed(t *testing.T) {
	e := &Executor{AllowedCommands: []string{"echo"}}
	if err := e.checkCommandAllowed("   "); err == nil || !strings.Contains(err.Error(), "command is required") {
		t.Fatalf("blank command error = %v", err)
	}

	e = &Executor{AllowedCommands: []string{"", "/usr/bin/echo"}}
	if err := e.checkCommandAllowed("/bin/echo hi"); err != nil {
		t.Fatalf("base-name allowlist match = %v", err)
	}
	if err := e.checkCommandAllowed("ls"); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("unmatched command error = %v", err)
	}
}

// TestResolvePath covers the blank path guard, the no-root fast path, the root
// itself and a path outside the root.
func TestResolvePath(t *testing.T) {
	free := &Executor{}
	if _, err := free.resolvePath("   "); err == nil || !strings.Contains(err.Error(), "file path is required") {
		t.Fatalf("blank path error = %v", err)
	}

	dir := t.TempDir()
	absFile := filepath.Join(dir, "f")
	if got, err := free.resolvePath(absFile); err != nil || got != absFile {
		t.Errorf("resolvePath without FileRoot = %q, %v; want %q", got, err, absFile)
	}

	jailed := &Executor{FileRoot: dir}
	if got, err := jailed.resolvePath(dir); err != nil || got != dir {
		t.Errorf("resolvePath(root) = %q, %v; want the root itself", got, err)
	}
	if _, err := jailed.resolvePath(filepath.Join(dir, "..", "escape")); err == nil || !strings.Contains(err.Error(), "outside the agent file root") {
		t.Errorf("outside path error = %v", err)
	}
}

// TestResolvePathRelativeCwdGone covers the two filepath.Abs error arms: a
// relative path and a relative FileRoot both need the working directory, so
// resolving them after the cwd was deleted fails deterministically.
func TestResolvePathRelativeCwdGone(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Remove(dir); err != nil {
		t.Fatalf("remove cwd: %v", err)
	}

	e := &Executor{}
	if _, err := e.resolvePath("relative/file"); err == nil || !strings.Contains(err.Error(), "resolve") {
		t.Fatalf("relative path resolve error = %v", err)
	}

	// The path itself is absolute, so only the relative root can fail.
	e = &Executor{FileRoot: "relative-root"}
	if _, err := e.resolvePath(filepath.Join(string(os.PathSeparator), "tmp", "atc-cover-abs")); err == nil || !strings.Contains(err.Error(), "resolve file root") {
		t.Fatalf("relative root resolve error = %v", err)
	}
}

// TestWriteFileErrorArms covers MkdirAll (parent is a regular file),
// CreateTemp (missing parent without createDirs) and Rename (target is a
// directory) failures.
func TestWriteFileErrorArms(t *testing.T) {
	root := t.TempDir()
	e := &Executor{FileRoot: root, AllowFileWrite: true}

	blocker := filepath.Join(root, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if resp := e.WriteFile(filepath.Join(blocker, "sub", "f"), []byte("x"), 0, true); resp.GetError() == "" {
		t.Fatalf("write through a file parent = %+v, want an error", resp)
	}

	if resp := e.WriteFile(filepath.Join(root, "missing", "f"), []byte("x"), 0, false); resp.GetError() == "" {
		t.Fatalf("write into a missing directory = %+v, want an error", resp)
	}

	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if resp := e.WriteFile(target, []byte("x"), 0, false); resp.GetError() == "" {
		t.Fatalf("write over a directory = %+v, want an error", resp)
	}
}

// TestWriteFileDefaultMode covers the mode default (0 becomes 0600) and the
// createDirs success path with a content round-trip.
func TestWriteFileDefaultMode(t *testing.T) {
	root := t.TempDir()
	e := &Executor{FileRoot: root, AllowFileWrite: true}
	path := filepath.Join(root, "nested", "default-mode.txt")
	const payload = "payload"

	resp := e.WriteFile(path, []byte(payload), 0, true)
	if resp.GetError() != "" || resp.GetBytesWritten() != int64(len(payload)) {
		t.Fatalf("WriteFile = %+v", resp)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat written file: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("mode = %o, want 0600", got)
	}
	content, err := os.ReadFile(path)
	if err != nil || string(content) != payload {
		t.Errorf("round trip = %q, %v; want %q", content, err, payload)
	}
}

// TestCappedBufferPastCap covers the arm where a write arrives after the
// buffer already holds max bytes.
func TestCappedBufferPastCap(t *testing.T) {
	b := &cappedBuffer{max: 3}
	if n, err := b.Write([]byte("abc")); n != 3 || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if n, err := b.Write([]byte("d")); n != 1 || err != nil {
		t.Fatalf("Write past cap = %d, %v; want the write fully consumed", n, err)
	}
	if !b.Truncated() {
		t.Error("expected Truncated")
	}
	if got := string(b.Bytes()); got != "abc" {
		t.Errorf("Bytes = %q, want abc", got)
	}
}

// TestCappedBufferBytesCopy asserts Bytes returns a copy, not an alias.
func TestCappedBufferBytesCopy(t *testing.T) {
	b := &cappedBuffer{max: 8}
	if _, err := b.Write([]byte("live")); err != nil {
		t.Fatal(err)
	}
	snapshot := b.Bytes()
	snapshot[0] = 'X'
	if got := string(b.Bytes()); got != "live" {
		t.Errorf("Bytes aliases the buffer: %q", got)
	}
}

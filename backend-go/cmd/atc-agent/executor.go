package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	agentv1 "air-traffic-control/backend/pkg/agent/proto/agentv1"
)

// Executor performs the operations the agent exposes to ATC. It runs with the
// privileges of the service account the agent daemon runs as: it never
// escalates on its own. AllowedCommands, FileRoot and AllowFileWrite are
// defense-in-depth restrictions on top of that account boundary.
type Executor struct {
	// Shell is the shell used for command execution (/bin/sh).
	Shell string
	// DirectExec splits the command into argv and executes it without a
	// shell. Shell metacharacters then have no special meaning, which makes
	// AllowedCommands an actual boundary.
	DirectExec bool
	// AllowedCommands, when non-empty, lists permitted executable names
	// (matched against the base name of the first token).
	AllowedCommands []string
	// AllowFileWrite gates the file write operation.
	AllowFileWrite bool
	// FileRoot, when set, jails file reads and writes to that directory.
	FileRoot string
	// MaxOutputBytes caps captured command output (default 1 MiB).
	MaxOutputBytes int64
}

// Execute runs one command and always returns a response (never nil), with
// transport-level failures in Error and the real exit code in ExitCode.
func (e *Executor) Execute(ctx context.Context, command string) *agentv1.ExecResponse {
	resp := &agentv1.ExecResponse{}
	command = strings.TrimSpace(command)
	if command == "" {
		resp.Error = "command is required"
		return resp
	}
	started := time.Now()
	defer func() { resp.DurationMs = time.Since(started).Milliseconds() }()

	if err := e.checkCommandAllowed(command); err != nil {
		resp.Error = err.Error()
		return resp
	}

	cmd, err := e.buildCommand(ctx, command)
	if err != nil {
		resp.Error = err.Error()
		return resp
	}

	buf := &cappedBuffer{max: e.maxOut()}
	cmd.Stdout = buf
	cmd.Stderr = buf
	// Put the child in its own process group so a timeout kills the whole
	// pipeline, not just the shell (same approach as the main daemon).
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killProcessGroup(cmd) }
	cmd.WaitDelay = 2 * time.Second

	runErr := cmd.Run()
	resp.Output = buf.Bytes()
	resp.Truncated = buf.Truncated()

	if ctxErr := ctx.Err(); ctxErr != nil {
		resp.ExitCode = -1
		if errors.Is(ctxErr, context.DeadlineExceeded) {
			resp.Error = fmt.Sprintf("command timed out: %v", ctxErr)
		} else {
			resp.Error = fmt.Sprintf("command canceled: %v", ctxErr)
		}
		return resp
	}
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			resp.ExitCode = int32(exitErr.ExitCode())
			return resp
		}
		resp.ExitCode = -1
		resp.Error = fmt.Sprintf("failed to run command: %v", runErr)
		return resp
	}
	return resp
}

func (e *Executor) maxOut() int64 {
	if e.MaxOutputBytes > 0 {
		return e.MaxOutputBytes
	}
	return 1 << 20
}

func (e *Executor) buildCommand(ctx context.Context, command string) (*exec.Cmd, error) {
	if e.DirectExec {
		fields := strings.Fields(command)
		if len(fields) == 0 {
			return nil, fmt.Errorf("command is required")
		}
		return exec.CommandContext(ctx, fields[0], fields[1:]...), nil
	}
	shell := strings.TrimSpace(e.Shell)
	if shell == "" {
		shell = "/bin/sh"
	}
	return exec.CommandContext(ctx, shell, "-c", command), nil
}

// checkCommandAllowed enforces the optional executable allowlist. It is a
// real boundary only with DirectExec; in shell mode it is defense in depth.
func (e *Executor) checkCommandAllowed(command string) error {
	if len(e.AllowedCommands) == 0 {
		return nil
	}
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return fmt.Errorf("command is required")
	}
	first := fields[0]
	if i := strings.LastIndex(first, "/"); i >= 0 {
		first = first[i+1:]
	}
	for _, allowed := range e.AllowedCommands {
		allowed = strings.TrimSpace(allowed)
		if allowed == "" {
			continue
		}
		if i := strings.LastIndex(allowed, "/"); i >= 0 {
			allowed = allowed[i+1:]
		}
		if first == allowed {
			return nil
		}
	}
	return fmt.Errorf("command %q is not allowed by this agent's policy", fields[0])
}

// resolvePath jails a file operation to FileRoot when configured.
func (e *Executor) resolvePath(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("file path is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve %q: %w", path, err)
	}
	root := strings.TrimSpace(e.FileRoot)
	if root == "" {
		return abs, nil
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve file root %q: %w", root, err)
	}
	rel, err := filepath.Rel(absRoot, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("path %q is outside the agent file root %q", path, absRoot)
	}
	return abs, nil
}

// ReadFile reads up to maxBytes from path. A larger file is an explicit error
// rather than a silent truncation.
func (e *Executor) ReadFile(path string, maxBytes int64) *agentv1.FileReadResponse {
	resp := &agentv1.FileReadResponse{}
	resolved, err := e.resolvePath(path)
	if err != nil {
		resp.Error = err.Error()
		return resp
	}
	if maxBytes <= 0 {
		maxBytes = e.maxOut()
	}
	file, err := os.Open(resolved)
	if err != nil {
		resp.Error = err.Error()
		return resp
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		resp.Error = err.Error()
		return resp
	}
	if info.IsDir() {
		resp.Error = fmt.Sprintf("%q is a directory", resolved)
		return resp
	}
	if info.Size() > maxBytes {
		resp.Error = fmt.Sprintf("file %q is %d bytes, over the %d byte limit", resolved, info.Size(), maxBytes)
		return resp
	}
	content := make([]byte, info.Size())
	if _, err := io.ReadFull(file, content); err != nil {
		resp.Error = err.Error()
		return resp
	}
	resp.Content = content
	resp.Size = int64(len(content))
	return resp
}

// writeTempFile writes data to a freshly created temporary file. Tests swap
// it to inject write errors without mutating process-wide RLIMIT_FSIZE
// (which breaks Go's -test.testlogfile caching writer).
var writeTempFile = func(f *os.File, data []byte) (int, error) {
	return f.Write(data)
}

// WriteFile atomically writes content to path. The write is only available
// when AllowFileWrite is enabled.
func (e *Executor) WriteFile(path string, content []byte, mode uint32, createDirs bool) *agentv1.FileWriteResponse {
	resp := &agentv1.FileWriteResponse{}
	if !e.AllowFileWrite {
		resp.Error = "file writes are disabled on this agent (start it with --allow-file-write)"
		return resp
	}
	resolved, err := e.resolvePath(path)
	if err != nil {
		resp.Error = err.Error()
		return resp
	}
	perm := os.FileMode(mode) & os.ModePerm
	if perm == 0 {
		perm = 0o600
	}
	dir := filepath.Dir(resolved)
	if createDirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			resp.Error = err.Error()
			return resp
		}
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(resolved)+".tmp-*")
	if err != nil {
		resp.Error = err.Error()
		return resp
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		resp.Error = err.Error()
		return resp
	}
	if _, err := writeTempFile(tmp, content); err != nil {
		tmp.Close()
		resp.Error = err.Error()
		return resp
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		resp.Error = err.Error()
		return resp
	}
	if err := tmp.Close(); err != nil {
		resp.Error = err.Error()
		return resp
	}
	if err := os.Rename(tmpName, resolved); err != nil {
		resp.Error = err.Error()
		return resp
	}
	resp.BytesWritten = int64(len(content))
	return resp
}

// cappedBuffer keeps at most max bytes while reporting every write as fully
// consumed so the child process never blocks on a full pipe.
type cappedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	max       int64
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	remaining := b.max - int64(b.buf.Len())
	if remaining <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if int64(len(p)) > remaining {
		b.buf.Write(p[:remaining])
		b.truncated = true
		return len(p), nil
	}
	b.buf.Write(p)
	return len(p), nil
}

func (b *cappedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf.Bytes()...)
}

func (b *cappedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

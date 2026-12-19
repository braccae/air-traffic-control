package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExecutorExecute(t *testing.T) {
	e := &Executor{Shell: "/bin/sh", MaxOutputBytes: 1 << 20}
	ctx := context.Background()

	resp := e.Execute(ctx, "echo hello")
	if resp.GetError() != "" || resp.GetExitCode() != 0 || !strings.Contains(string(resp.GetOutput()), "hello") {
		t.Fatalf("echo response = %+v", resp)
	}
	if resp.GetTruncated() {
		t.Error("short output must not be truncated")
	}

	resp = e.Execute(ctx, "echo boom; exit 7")
	if resp.GetExitCode() != 7 || !strings.Contains(string(resp.GetOutput()), "boom") || resp.GetError() != "" {
		t.Fatalf("exit response = %+v", resp)
	}

	resp = e.Execute(ctx, "   ")
	if resp.GetError() == "" {
		t.Fatal("expected an error for an empty command")
	}

	timeoutCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	resp = e.Execute(timeoutCtx, "sleep 5")
	if resp.GetError() == "" || !strings.Contains(resp.GetError(), "timed out") {
		t.Fatalf("timeout response = %+v", resp)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Errorf("timed-out command took %s, expected prompt termination", elapsed)
	}

	resp = e.Execute(ctx, "/atc-no-such-binary")
	if resp.GetExitCode() != 127 {
		t.Errorf("missing binary exit code = %d, want 127", resp.GetExitCode())
	}
}

func TestExecutorOutputCap(t *testing.T) {
	e := &Executor{Shell: "/bin/sh", MaxOutputBytes: 8}
	resp := e.Execute(context.Background(), "printf 'abcdefghijklmnop'")
	if got := string(resp.GetOutput()); got != "abcdefgh" {
		t.Errorf("output = %q, want the first 8 bytes", got)
	}
	if !resp.GetTruncated() {
		t.Error("expected truncated=true")
	}
}

func TestExecutorAllowlist(t *testing.T) {
	e := &Executor{Shell: "/bin/sh", AllowedCommands: []string{"/usr/bin/echo"}}
	if resp := e.Execute(context.Background(), "echo ok"); resp.GetError() != "" || resp.GetExitCode() != 0 {
		t.Fatalf("allowed command = %+v", resp)
	}
	resp := e.Execute(context.Background(), "ls /")
	if !strings.Contains(resp.GetError(), "not allowed") {
		t.Fatalf("disallowed command = %+v", resp)
	}
}

func TestExecutorDirectExec(t *testing.T) {
	shell := &Executor{Shell: "/bin/sh"}
	direct := &Executor{DirectExec: true}

	// In shell mode `a;b` is two commands; in direct mode it is one argument.
	shellResp := shell.Execute(context.Background(), "echo a;b")
	directResp := direct.Execute(context.Background(), "echo a;b")
	if !strings.Contains(string(shellResp.GetOutput()), "a") || strings.Contains(string(shellResp.GetOutput()), "a;b") {
		t.Errorf("shell output = %q", shellResp.GetOutput())
	}
	if got := strings.TrimSpace(string(directResp.GetOutput())); got != "a;b" {
		t.Errorf("direct output = %q, want a;b", got)
	}

	resp := direct.Execute(context.Background(), "atc-no-such-binary")
	if resp.GetError() == "" {
		t.Fatal("expected an error for a missing binary in direct mode")
	}
}

func TestExecutorFileOperations(t *testing.T) {
	root := t.TempDir()
	e := &Executor{FileRoot: root, AllowFileWrite: true, MaxOutputBytes: 16}
	ctx := context.Background()
	path := filepath.Join(root, "sub", "file.txt")

	write := e.WriteFile(path, []byte("hello"), 0o640, true)
	if write.GetError() != "" || write.GetBytesWritten() != 5 {
		t.Fatalf("WriteFile = %+v", write)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("written file = %v, %v; want mode 0640", info, err)
	}

	read := e.ReadFile(path, 0)
	if read.GetError() != "" || string(read.GetContent()) != "hello" || read.GetSize() != 5 {
		t.Fatalf("ReadFile = %+v", read)
	}

	// Oversized files are an explicit error, never a silent truncation.
	big := filepath.Join(root, "big.txt")
	if err := os.WriteFile(big, []byte("0123456789abcdef0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	if resp := e.ReadFile(big, 8); !strings.Contains(resp.GetError(), "over the 8 byte limit") {
		t.Fatalf("oversized read = %+v", resp)
	}

	// Directories and missing paths fail loudly.
	if resp := e.ReadFile(root, 0); !strings.Contains(resp.GetError(), "directory") {
		t.Fatalf("directory read = %+v", resp)
	}
	if resp := e.ReadFile(filepath.Join(root, "missing"), 0); resp.GetError() == "" {
		t.Fatal("expected an error for a missing file")
	}

	// Paths outside the jail are refused.
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if resp := e.WriteFile(outside, []byte("x"), 0, false); !strings.Contains(resp.GetError(), "outside the agent file root") {
		t.Fatalf("outside write = %+v", resp)
	}
	if resp := e.ReadFile("/etc/hostname", 0); !strings.Contains(resp.GetError(), "outside the agent file root") {
		t.Fatalf("outside read = %+v", resp)
	}

	_ = ctx
}

func TestExecutorWriteDisabled(t *testing.T) {
	e := &Executor{}
	resp := e.WriteFile(filepath.Join(t.TempDir(), "f"), []byte("x"), 0, false)
	if !strings.Contains(resp.GetError(), "disabled") {
		t.Fatalf("WriteFile = %+v", resp)
	}
}

func TestCappedBuffer(t *testing.T) {
	b := &cappedBuffer{max: 4}
	if n, err := b.Write([]byte("ab")); n != 2 || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if n, err := b.Write([]byte("cdef")); n != 4 || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if got := string(b.Bytes()); got != "abcd" {
		t.Errorf("Bytes = %q, want abcd", got)
	}
	if !b.Truncated() {
		t.Error("expected Truncated")
	}
}

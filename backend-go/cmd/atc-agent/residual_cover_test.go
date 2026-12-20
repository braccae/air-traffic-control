package main

// Residual coverage for cmd/atc-agent: the executor arms the existing suites
// leave untouched.
//
// Documented ceilings in executor.go, deliberately left uncovered:
//
//   - executor.go:61-63 (Execute's buildCommand error): Execute trims the
//     command and returns at executor.go:47-50 when nothing is left, and both
//     strings.TrimSpace and strings.Fields use unicode.IsSpace, so every command
//     that survives the trim has at least one field. buildCommand's own error is
//     covered directly by TestBuildCommand.
//   - executor.go:73-74 (Cancel with a nil Process): the only caller of Cancel
//     is exec's watchCtx goroutine, which starts only after a successful Start;
//     Start sets cmd.Process before it returns, so no ordering reaches it nil.
//   - executor.go:77-78 (Cancel's ESRCH arm): while the process lives the kill
//     succeeds, and once it has exited Wait is already receiving on the result
//     channel, so watchCtx sends the empty result instead of calling Cancel.
//     ESRCH needs the context to win a scheduling race against that receive (or
//     a child that leaves its process group), so no input forces it.
//   - executor.go:206-208 (Stat error on an open descriptor): fstat on the
//     descriptor os.Open just returned cannot fail while it stays open; the
//     deferred Close runs after the read.
//   - executor.go:260-263, 270-273, 275-277 (chmod, sync and close on the fresh
//     temp file): the descriptor comes from os.CreateTemp on a healthy
//     filesystem and there is no seam to break it between calls. The write arm
//     at executor.go:265-268 is covered by TestWriteFileWriteError below.
//
// The ceilings in certs.go, client.go and run.go stay documented next to their
// tests in certs_cover_test.go, client_cover_test.go and run_test.go; they still
// match the source (certs_cover_test.go now points the write arm here).

import (
	"bytes"
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	agentv1 "air-traffic-control/backend/pkg/agent/proto/agentv1"
)

// withFileSizeLimit runs fn with RLIMIT_FSIZE lowered to limit bytes. The limit
// is process-wide, so it is restored (and SIGXFSZ reset) before any assertion
// that can fail. Exceeding the limit raises SIGXFSZ; ignoring it turns the
// oversized write into an ordinary EFBIG error instead of terminating the test.
func withFileSizeLimit(t *testing.T, limit uint64, fn func()) {
	t.Helper()
	signal.Ignore(syscall.SIGXFSZ)

	var original syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &original); err != nil {
		signal.Reset(syscall.SIGXFSZ)
		t.Fatalf("Getrlimit: %v", err)
	}
	limited := original
	limited.Cur = limit
	if limited.Max < limited.Cur {
		limited.Max = limited.Cur
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limited); err != nil {
		signal.Reset(syscall.SIGXFSZ)
		t.Fatalf("Setrlimit: %v", err)
	}
	restored := false
	restore := func() {
		if restored {
			return
		}
		restored = true
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &original); err != nil {
			t.Errorf("restore RLIMIT_FSIZE: %v", err)
		}
		signal.Reset(syscall.SIGXFSZ)
	}
	defer restore()

	fn()
	restore()
}

// TestWriteFileWriteError covers executor.go:265-268, the write error on the
// fresh temp file. RLIMIT_FSIZE makes the write fail with EFBIG while
// CreateTemp and Chmod still succeed.
func TestWriteFileWriteError(t *testing.T) {
	root := t.TempDir()
	e := &Executor{FileRoot: root, AllowFileWrite: true}
	target := filepath.Join(root, "file.txt")

	var resp *agentv1.FileWriteResponse
	withFileSizeLimit(t, 512, func() {
		resp = e.WriteFile(target, bytes.Repeat([]byte("x"), 4096), 0o600, false)
	})

	if got := resp.GetError(); !strings.Contains(got, "file too large") {
		t.Fatalf("WriteFile error = %q, want a file too large write error", got)
	}
	if resp.GetBytesWritten() != 0 {
		t.Errorf("BytesWritten = %d, want 0", resp.GetBytesWritten())
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("target exists after a failed write: %v", err)
	}
	if leftovers, err := os.ReadDir(root); err != nil || len(leftovers) != 0 {
		t.Errorf("temp file not removed: %v, %v", leftovers, err)
	}
}

// TestWriteFileAtomicWriteError covers certs.go:123-125, writeFileAtomic's
// write error, with the same file-size limit fault injection.
func TestWriteFileAtomicWriteError(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "file.txt")

	var err error
	withFileSizeLimit(t, 512, func() {
		err = writeFileAtomic(target, bytes.Repeat([]byte("x"), 4096), 0o600)
	})

	if !errors.Is(err, syscall.EFBIG) {
		t.Fatalf("writeFileAtomic error = %v, want EFBIG", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("target exists after a failed write: %v", err)
	}
	if leftovers, err := os.ReadDir(dir); err != nil || len(leftovers) != 0 {
		t.Errorf("temp file not removed: %v, %v", leftovers, err)
	}
}

// TestReadFileShortRead covers executor.go:219-221, the io.ReadFull error. A
// sysfs attribute advertises a full page in stat but returns only its short
// text, so the read is shorter than the stat size.
func TestReadFileShortRead(t *testing.T) {
	const path = "/sys/devices/system/cpu/online"
	info, err := os.Stat(path)
	if err != nil || info.Size() == 0 {
		t.Skipf("sysfs attribute %s is unavailable (info %v, err %v)", path, info, err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if int64(len(content)) >= info.Size() {
		t.Skipf("%s returns %d of its %d stat bytes; no short read to force", path, len(content), info.Size())
	}

	e := &Executor{}
	resp := e.ReadFile(path, 0)
	if got := resp.GetError(); !strings.Contains(got, "unexpected EOF") {
		t.Fatalf("ReadFile error = %q, want an unexpected EOF", got)
	}
	if len(resp.GetContent()) != 0 || resp.GetSize() != 0 {
		t.Errorf("ReadFile returned content %q, size %d; want neither", resp.GetContent(), resp.GetSize())
	}
}

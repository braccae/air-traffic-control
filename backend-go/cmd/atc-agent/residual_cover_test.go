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
//   - executor.go (chmod, sync and close on the fresh temp file): the
//     descriptor comes from os.CreateTemp on a healthy filesystem and there is
//     no seam to break it between calls. The write arm is covered via the
//     writeTempFile seam in TestWriteFileWriteError below.
//
// The ceilings in certs.go, client.go and run.go stay documented next to their
// tests in certs_cover_test.go, client_cover_test.go and run_test.go; they still
// match the source (writeFileAtomic's write arm is covered via the
// writeTempFile seam in TestWriteFileAtomicWriteError below).

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// withWriteTempFileError replaces writeTempFile for the duration of the test
// so temp-file writes fail with err, restoring the previous function via
// t.Cleanup.
func withWriteTempFileError(t *testing.T, err error) {
	t.Helper()
	prev := writeTempFile
	writeTempFile = func(*os.File, []byte) (int, error) {
		return 0, err
	}
	t.Cleanup(func() {
		writeTempFile = prev
	})
}

// TestWriteFileWriteError covers Executor.WriteFile's write error arm on the
// fresh temp file using the writeTempFile seam while CreateTemp and Chmod
// still succeed.
func TestWriteFileWriteError(t *testing.T) {
	root := t.TempDir()
	e := &Executor{FileRoot: root, AllowFileWrite: true}
	target := filepath.Join(root, "file.txt")
	errSimulatedWrite := errors.New("simulated write failure")

	withWriteTempFileError(t, errSimulatedWrite)
	resp := e.WriteFile(target, []byte("payload"), 0o600, false)

	if got := resp.GetError(); !strings.Contains(got, errSimulatedWrite.Error()) {
		t.Fatalf("WriteFile error = %q, want substring %q", got, errSimulatedWrite.Error())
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

// TestWriteFileAtomicWriteError covers writeFileAtomic's write error arm in
// certs.go using the same writeTempFile seam.
func TestWriteFileAtomicWriteError(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "file.txt")
	errSimulatedWrite := errors.New("simulated write failure")

	withWriteTempFileError(t, errSimulatedWrite)
	err := writeFileAtomic(target, []byte("payload"), 0o600)

	if !errors.Is(err, errSimulatedWrite) {
		t.Fatalf("writeFileAtomic error = %v, want %v", err, errSimulatedWrite)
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

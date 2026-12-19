package ansibleapi

import (
	"errors"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"testing"
)

// TestCheckPlaybookSyntaxTempWriteFailure covers the error return when the
// syntax-check temp file cannot be written. The file-size limit makes the
// write fail with EFBIG while leaving CreateTemp itself working. The limit is
// process-wide, so it is lowered for the shortest possible window and restored
// before any assertion that can fail.
func TestCheckPlaybookSyntaxTempWriteFailure(t *testing.T) {
	repo := t.TempDir()
	playbooksDir := t.TempDir()

	// Exceeding RLIMIT_FSIZE raises SIGXFSZ; ignoring it turns the write into
	// an ordinary EFBIG error instead of terminating the test process.
	signal.Ignore(syscall.SIGXFSZ)

	var original syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &original); err != nil {
		t.Fatalf("Getrlimit: %v", err)
	}
	limited := original
	limited.Cur = 512
	if limited.Max < limited.Cur {
		limited.Max = limited.Cur
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limited); err != nil {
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

	_, err := CheckPlaybookSyntax(repo, playbooksDir, "site.yml", strings.Repeat("x", 4096))
	restore()

	if !errors.Is(err, syscall.EFBIG) {
		t.Fatalf("CheckPlaybookSyntax() error = %v, want a file-too-large write error", err)
	}
	if leftovers, _ := os.ReadDir(playbooksDir); len(leftovers) != 0 {
		t.Fatalf("the unwritable temp file was not removed: %v", leftovers)
	}
}

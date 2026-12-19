package terminal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestOpenLocalPTYZeroSizeUsesDefaults covers the rows/cols defaulting branches.
// SHELL points at /bin/true so the PTY runs a short-lived in-process command
// instead of an interactive shell.
func TestOpenLocalPTYZeroSizeUsesDefaults(t *testing.T) {
	t.Setenv("SHELL", "/bin/true")

	session, err := OpenLocalPTY(0, 0)
	if err != nil {
		t.Fatalf("OpenLocalPTY(0, 0): %v", err)
	}
	defer session.Close()

	// Resizing a real PTY must succeed.
	if err := session.Resize(80, 24); err != nil {
		t.Fatalf("Resize on a real PTY: %v", err)
	}
}

// TestOpenLocalPTYStartFailure covers the pty.StartWithSize error branch: the
// configured SHELL exists and is executable but is not a valid executable
// image, so the fork/exec fails before any shell can run.
func TestOpenLocalPTYStartFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-an-executable")
	if err := os.WriteFile(path, []byte("this is not a program\n"), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	t.Setenv("SHELL", path)

	session, err := OpenLocalPTY(80, 24)
	if err == nil {
		session.Close()
		t.Fatal("expected OpenLocalPTY to fail for an invalid executable")
	}
	if !strings.Contains(err.Error(), "failed to start pty") {
		t.Fatalf("OpenLocalPTY error = %v, want failed to start pty", err)
	}
}

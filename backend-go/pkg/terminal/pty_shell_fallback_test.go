package terminal

import (
	"path/filepath"
	"testing"
)

// TestOpenLocalPTYShellSelection covers the shell-resolution branches in
// OpenLocalPTY: an empty SHELL defaults to /bin/bash, and a SHELL that does not
// resolve on PATH falls back to /bin/sh (with the fallback logged) instead of
// failing the PTY allocation.
func TestOpenLocalPTYShellSelection(t *testing.T) {
	cases := []struct {
		name  string
		shell string
	}{
		{name: "empty SHELL defaults to bash", shell: ""},
		{name: "missing SHELL falls back to sh", shell: filepath.Join(t.TempDir(), "missing-shell")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SHELL", tc.shell)

			session, err := OpenLocalPTY(0, 0)
			if err != nil {
				t.Fatalf("OpenLocalPTY with SHELL=%q: %v", tc.shell, err)
			}
			defer session.Close()

			// The chosen shell runs on a real PTY, so resizing it must succeed.
			if err := session.Resize(90, 30); err != nil {
				t.Fatalf("Resize: %v", err)
			}
		})
	}
}

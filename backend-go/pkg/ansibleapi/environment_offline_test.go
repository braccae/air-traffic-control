package ansibleapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestFindUvPreferenceOrder covers the four lookup tiers: managed data/bin,
// PATH, the per-user fallbacks and the empty result.
func TestFindUvPreferenceOrder(t *testing.T) {
	t.Run("managed binary", func(t *testing.T) {
		repo := t.TempDir()
		local := filepath.Join(repo, "data", "bin", "uv")
		if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(local, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if got := FindUv(repo); got != local {
			t.Errorf("FindUv = %q, want the managed %q", got, local)
		}
	})

	t.Run("path", func(t *testing.T) {
		pathDir := t.TempDir()
		uv := filepath.Join(pathDir, "uv")
		if err := os.WriteFile(uv, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		t.Setenv("PATH", pathDir)
		t.Setenv("HOME", t.TempDir())
		if got := FindUv(t.TempDir()); got != uv {
			t.Errorf("FindUv = %q, want the PATH %q", got, uv)
		}
	})

	t.Run("home candidate", func(t *testing.T) {
		home := t.TempDir()
		candidate := filepath.Join(home, ".local", "bin", "uv")
		if err := os.MkdirAll(filepath.Dir(candidate), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(candidate, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		t.Setenv("PATH", t.TempDir())
		t.Setenv("HOME", home)
		if got := FindUv(t.TempDir()); got != candidate {
			t.Errorf("FindUv = %q, want the home candidate %q", got, candidate)
		}
	})

	t.Run("missing", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		t.Setenv("HOME", t.TempDir())
		if got := FindUv(t.TempDir()); got != "" {
			t.Errorf("FindUv = %q, want empty", got)
		}
	})
}

// TestEnsureAnsibleVenvHealthyShortCircuit covers the working-venv fast path
// and the required-collection reconciliation it triggers.
func TestEnsureAnsibleVenvHealthyShortCircuit(t *testing.T) {
	venv := t.TempDir()
	t.Setenv("ANSIBLE_VENV_PATH", venv)
	writeExecutable(t, venv, "python", "#!/bin/sh\nexit 0\n")
	writeExecutable(t, venv, "ansible", "#!/bin/sh\necho 'ansible [core 2.21.5]'\n")

	galaxyDir := writeFakeGalaxy(t, `if [ "$2" = "list" ]; then
  printf '%s' '{"p":{"community.general":{"version":"13.5.0"}}}'
  exit 0
fi
if [ "$2" = "install" ]; then
  echo "installed $3"
  exit 0
fi
exit 1`)
	t.Setenv("PATH", galaxyDir)

	got, err := EnsureAnsibleVenv(t.TempDir())
	if err != nil || got != venv {
		t.Fatalf("EnsureAnsibleVenv() = %q, %v; want %q", got, err, venv)
	}
}

// TestEnsureAnsibleVenvRebuildPaths covers the unusable-venv rebuild ladder:
// no uv at all, a failing uv venv, a failing uv pip install and success.
func TestEnsureAnsibleVenvRebuildPaths(t *testing.T) {
	t.Run("no uv", func(t *testing.T) {
		t.Setenv("ANSIBLE_VENV_PATH", t.TempDir())
		t.Setenv("PATH", t.TempDir())
		t.Setenv("HOME", t.TempDir())
		if _, err := EnsureAnsibleVenv(t.TempDir()); err == nil || !strings.Contains(err.Error(), "no uv binary") {
			t.Fatalf("EnsureAnsibleVenv() error = %v, want the missing-uv error", err)
		}
	})

	writeUv := func(t *testing.T, repo, script string) {
		t.Helper()
		uv := filepath.Join(repo, "data", "bin", "uv")
		if err := os.MkdirAll(filepath.Dir(uv), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(uv, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatalf("WriteFile uv: %v", err)
		}
	}

	t.Run("uv venv fails", func(t *testing.T) {
		repo := t.TempDir()
		t.Setenv("ANSIBLE_VENV_PATH", t.TempDir())
		t.Setenv("HOME", t.TempDir())
		writeUv(t, repo, "exit 1\n")
		if _, err := EnsureAnsibleVenv(repo); err == nil || !strings.Contains(err.Error(), "uv venv failed") {
			t.Fatalf("EnsureAnsibleVenv() error = %v, want the uv venv error", err)
		}
	})

	t.Run("uv pip fails", func(t *testing.T) {
		repo := t.TempDir()
		t.Setenv("ANSIBLE_VENV_PATH", t.TempDir())
		t.Setenv("HOME", t.TempDir())
		writeUv(t, repo, "if [ \"$1\" = \"venv\" ]; then exit 0; fi\nexit 2\n")
		if _, err := EnsureAnsibleVenv(repo); err == nil || !strings.Contains(err.Error(), "uv pip install failed") {
			t.Fatalf("EnsureAnsibleVenv() error = %v, want the uv pip error", err)
		}
	})

	t.Run("rebuild succeeds", func(t *testing.T) {
		repo := t.TempDir()
		venv := t.TempDir()
		t.Setenv("ANSIBLE_VENV_PATH", venv)
		t.Setenv("HOME", t.TempDir())
		writeUv(t, repo, "exit 0\n")
		galaxyDir := writeFakeGalaxy(t, `if [ "$2" = "list" ]; then
  printf '%s' '{"p":{"community.general":{"version":"13.5.0"},"ansible.posix":{"version":"2.0.0"}}}'
  exit 0
fi
exit 0`)
		t.Setenv("PATH", galaxyDir)

		got, err := EnsureAnsibleVenv(repo)
		if err != nil || got != venv {
			t.Fatalf("EnsureAnsibleVenv() = %q, %v; want %q", got, err, venv)
		}
	})
}

// TestInspectEnvironmentBranches covers the installed-detection ladder and the
// version-probe lookups with a controlled PATH and venv.
func TestInspectEnvironmentBranches(t *testing.T) {
	emptyPath := t.TempDir()

	t.Run("playbook wrapper in venv", func(t *testing.T) {
		venv := t.TempDir()
		t.Setenv("ANSIBLE_VENV_PATH", venv)
		t.Setenv("PATH", emptyPath)
		t.Setenv("HOME", t.TempDir())
		writeExecutable(t, venv, "ansible-playbook", "#!/bin/sh\necho 'ansible-playbook [core 2.21.5]'\n")

		info := InspectEnvironment(t.TempDir())
		if !info.Installed {
			t.Error("Installed = false with a runnable ansible-playbook wrapper")
		}
		if info.AnsibleVersion == "" {
			t.Error("AnsibleVersion was not probed from the venv wrapper")
		}
	})

	t.Run("ansible wrapper in venv", func(t *testing.T) {
		venv := t.TempDir()
		t.Setenv("ANSIBLE_VENV_PATH", venv)
		t.Setenv("PATH", emptyPath)
		t.Setenv("HOME", t.TempDir())
		writeExecutable(t, venv, "ansible", "#!/bin/sh\nexit 0\n")

		info := InspectEnvironment(t.TempDir())
		if !info.Installed {
			t.Error("Installed = false with a runnable ansible wrapper")
		}
	})

	t.Run("playbook on path", func(t *testing.T) {
		pathDir := t.TempDir()
		playbook := filepath.Join(pathDir, "ansible-playbook")
		if err := os.WriteFile(playbook, []byte("#!/bin/sh\necho 'ansible-playbook [core 2.21.5]'\n"), 0o755); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		t.Setenv("ANSIBLE_VENV_PATH", t.TempDir())
		t.Setenv("PATH", pathDir)
		t.Setenv("HOME", t.TempDir())

		info := InspectEnvironment(t.TempDir())
		if !info.Installed || info.PlaybookBinary != playbook {
			t.Errorf("Installed = %v, PlaybookBinary = %q; want true and %q", info.Installed, info.PlaybookBinary, playbook)
		}
	})

	t.Run("nothing available", func(t *testing.T) {
		t.Setenv("ANSIBLE_VENV_PATH", t.TempDir())
		t.Setenv("PATH", emptyPath)
		t.Setenv("HOME", t.TempDir())

		info := InspectEnvironment(t.TempDir())
		if info.Installed {
			t.Error("Installed = true without any ansible-playbook")
		}
		if info.AnsibleVersion != "" {
			t.Errorf("AnsibleVersion = %q without a binary", info.AnsibleVersion)
		}
	})
}

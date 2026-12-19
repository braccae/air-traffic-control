package ansibleapi

import (
	"strings"
	"testing"
)

// TestGetAnsibleModuleSpecErrorPaths covers the two failure returns that the
// happy-path tests miss: no ansible-doc binary at all, and a binary whose
// output cannot be normalized into a module spec.
func TestGetAnsibleModuleSpecErrorPaths(t *testing.T) {
	ClearModuleCaches()
	t.Cleanup(ClearModuleCaches)
	t.Setenv("ANSIBLE_DOC_PATH", "")
	t.Setenv("PATH", t.TempDir())
	t.Setenv("ANSIBLE_VENV_PATH", t.TempDir())

	if _, err := GetAnsibleModuleSpec(t.TempDir(), "ping", true); err == nil || !strings.Contains(err.Error(), "ansible-doc not found") {
		t.Fatalf("GetAnsibleModuleSpec() error = %v, want the missing-binary error", err)
	}

	fakeDocBinary(t, "echo 'not a module document'\n")
	if _, err := GetAnsibleModuleSpec(t.TempDir(), "ping", true); err == nil {
		t.Fatal("GetAnsibleModuleSpec() accepted unparseable ansible-doc output")
	}
}

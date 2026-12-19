package ansiblebin

import (
	"path/filepath"
	"testing"
)

func TestRunnableRejectsShebangWithoutInterpreterFields(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"bare shebang with newline", "#!\n"},
		{"whitespace only interpreter", "#! \t \n"},
		{"bare shebang without newline", "#!"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			script := filepath.Join(t.TempDir(), "ansible-tool")
			writeScript(t, script, tc.content)
			if Runnable(script) {
				t.Fatalf("Runnable(%q) = true, want false", tc.content)
			}
		})
	}
}

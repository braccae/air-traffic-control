package restic_test

import (
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	pkgrestic "air-traffic-control/backend/pkg/restic"
)

// drillTask compiles a restore-drill action and fails the test on error.
func drillTask(t *testing.T, opts map[string]any) plugin.TaskSpec {
	t.Helper()
	task, err := resticPlugin(t).Compile(plugin.HostFacts{NodeID: "node1"}, "restore-drill", opts)
	if err != nil {
		t.Fatalf("Compile(restore-drill) error = %v", err)
	}
	return task
}

// drillScript compiles a restore-drill action and returns its single shell step.
func drillScript(t *testing.T, opts map[string]any) string {
	t.Helper()
	task := drillTask(t, opts)
	if len(task.Steps) != 1 {
		t.Fatalf("len(Steps) = %d, want 1", len(task.Steps))
	}
	script, ok := task.Steps[0].Params["cmd"].(string)
	if !ok {
		t.Fatalf("step cmd has type %T", task.Steps[0].Params["cmd"])
	}
	return script
}

// unquotedShell drops every single-quoted region (and backslash escape) from a
// shell script, so a test can prove a value never left its quotes.
func unquotedShell(script string) string {
	var b strings.Builder
	inQuote := false
	for i := 0; i < len(script); i++ {
		c := script[i]
		if inQuote {
			if c == '\'' {
				inQuote = false
			}
			continue
		}
		switch c {
		case '\'':
			inQuote = true
		case '\\':
			if i+1 < len(script) {
				i++
			}
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func TestCompile_RestoreDrillDefaults(t *testing.T) {
	task := drillTask(t, map[string]any{})
	if task.Name != "Restic restore drill of latest into /var/tmp" {
		t.Errorf("Name = %q, want Restic restore drill of latest into /var/tmp", task.Name)
	}

	step := task.Steps[0]
	if step.Module != "ansible.builtin.shell" {
		t.Errorf("Module = %q, want ansible.builtin.shell", step.Module)
	}
	if step.Become != nil {
		t.Errorf("Become = %v, want nil (the drill only reads the repo and writes its own temp dir)", *step.Become)
	}

	script := drillScript(t, map[string]any{})
	for _, want := range []string{
		"set -eu",
		"mkdir -p '/var/tmp'",
		"tmp=$(mktemp -d '/var/tmp/atc-restic-drill.XXXXXX')",
		`trap 'rm -rf "$tmp"' EXIT INT TERM HUP`,
		`restic -r '/var/backups/restic' restore 'latest' --target "$tmp" --verify`,
		`files=$(find "$tmp" -type f | wc -l)`,
		`kib=$(du -sk "$tmp" | cut -f1)`,
		`echo 'RESTIC_DRILL_OK snapshot=latest files='"$files"' kib='"$kib"`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script missing %q:\n%s", want, script)
		}
	}
	if strings.Contains(script, "RESTIC_PASSWORD") {
		t.Errorf("script must rely on the host environment for RESTIC_PASSWORD:\n%s", script)
	}
	if strings.Contains(script, "rm -rf '/var/tmp'") || strings.Contains(script, "rm -rf /var/tmp") {
		t.Errorf("script must only remove its own mktemp directory:\n%s", script)
	}
}

func TestCompile_RestoreDrillExplicitParams(t *testing.T) {
	opts := map[string]any{
		"repo":         "/srv/repo",
		"snapshot":     "deadbeef",
		"targetParent": "/srv/scratch",
	}
	task := drillTask(t, opts)
	if task.Name != "Restic restore drill of deadbeef into /srv/scratch" {
		t.Errorf("Name = %q", task.Name)
	}

	script := drillScript(t, opts)
	for _, want := range []string{
		"mkdir -p '/srv/scratch'",
		"tmp=$(mktemp -d '/srv/scratch/atc-restic-drill.XXXXXX')",
		`restic -r '/srv/repo' restore 'deadbeef' --target "$tmp" --verify`,
		`echo 'RESTIC_DRILL_OK snapshot=deadbeef files='"$files"' kib='"$kib"`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script missing %q:\n%s", want, script)
		}
	}
	if strings.Contains(script, "/var/backups/restic") || strings.Contains(script, "/var/tmp") {
		t.Errorf("script kept a default next to explicit params:\n%s", script)
	}
}

func TestCompile_RestoreDrillQuotesHostileSnapshot(t *testing.T) {
	snapshot := "latest'; touch /tmp/pwned; '"
	script := drillScript(t, map[string]any{"snapshot": snapshot})

	escaped := pkgrestic.EscapeSingleQuotes(snapshot)
	if !strings.Contains(script, "snapshot="+escaped) {
		t.Errorf("script does not contain the escaped snapshot %q:\n%s", escaped, script)
	}
	unquoted := unquotedShell(script)
	if strings.Contains(unquoted, ";") {
		t.Errorf("script has an unquoted semicolon after removing quoted regions:\n%s", unquoted)
	}
	if strings.Contains(unquoted, "touch /tmp/pwned") {
		t.Errorf("hostile snapshot escaped its quotes:\n%s", unquoted)
	}
}

func TestCompile_RestoreDrillRejectsRelativeTargetParent(t *testing.T) {
	for _, parent := range []string{"relative/dir", "./scratch", "~/.cache", "var/tmp"} {
		t.Run(parent, func(t *testing.T) {
			_, err := resticPlugin(t).Compile(plugin.HostFacts{}, "restore-drill", map[string]any{"targetParent": parent})
			if err == nil || !strings.Contains(err.Error(), "targetParent must be an absolute path") {
				t.Fatalf("Compile(targetParent=%q) error = %v, want absolute path error", parent, err)
			}
		})
	}
}

func TestCompile_RestoreDrillRejectsBlankParams(t *testing.T) {
	tests := map[string]map[string]any{
		"blank repo":         {"repo": "   "},
		"empty repo":         {"repo": ""},
		"blank snapshot":     {"snapshot": "  "},
		"empty snapshot":     {"snapshot": ""},
		"blank targetParent": {"targetParent": "\t"},
		"non-string":         {"snapshot": 42},
	}
	for name, opts := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := resticPlugin(t).Compile(plugin.HostFacts{}, "restore-drill", opts); err == nil || !strings.Contains(err.Error(), "must not be empty") {
				t.Fatalf("Compile(%v) error = %v, want must not be empty", opts, err)
			}
		})
	}
}

func TestValidateAction_RestoreDrill(t *testing.T) {
	p := resticPlugin(t)
	facts := plugin.HostFacts{NodeID: "node1", OSFamily: "linux"}

	if err := p.ValidateAction(facts, "restore-drill", nil); err != nil {
		t.Fatalf("ValidateAction(restore-drill, nil) error = %v", err)
	}
	if err := p.ValidateAction(facts, "restore-drill", map[string]any{
		"repo":         "/srv/repo",
		"snapshot":     "deadbeef",
		"targetParent": "/srv/scratch",
	}); err != nil {
		t.Fatalf("ValidateAction(restore-drill) error = %v", err)
	}
	err := p.ValidateAction(facts, "restore-drill", map[string]any{"bogus": true})
	if err == nil || !strings.Contains(err.Error(), `unknown option "bogus"`) {
		t.Fatalf("ValidateAction(unknown option) error = %v, want unknown option", err)
	}
}

func TestManagementActions_RestoreDrillSpec(t *testing.T) {
	actions := resticPlugin(t).ManagementActions()
	var spec newapi.ManagementActionSpec
	found := false
	for _, a := range actions {
		if a.Name == "restore-drill" {
			spec = a
			found = true
		}
	}
	if !found {
		t.Fatalf("restore-drill not in ManagementActions: %+v", actions)
	}
	if spec.Category != newapi.ActionCategoryDiagnostic {
		t.Errorf("Category = %q, want %q", spec.Category, newapi.ActionCategoryDiagnostic)
	}
	if !spec.Idempotent || spec.Dangerous {
		t.Errorf("Idempotent = %v, Dangerous = %v, want true/false", spec.Idempotent, spec.Dangerous)
	}
	options := map[string]bool{}
	for _, opt := range spec.Options {
		options[opt.Name] = true
	}
	for _, want := range []string{"repo", "snapshot", "targetParent"} {
		if !options[want] {
			t.Errorf("restore-drill options missing %q: %+v", want, spec.Options)
		}
	}
}

func TestCompileTask_RestoreDrillRoutesAction(t *testing.T) {
	task := compileTask(t, newapi.TaskRequest{
		Type: newapi.TaskTypeBackupSnapshot,
		Params: map[string]any{
			"action":   " Restore-Drill ",
			"snapshot": "abc123",
		},
	})
	cmd := taskCommand(t, task)
	if !strings.Contains(cmd, `restore 'abc123' --target "$tmp" --verify`) {
		t.Errorf("cmd = %q, want a restore drill", cmd)
	}
	if task.Steps[0].Module != "ansible.builtin.shell" {
		t.Errorf("Module = %q, want ansible.builtin.shell", task.Steps[0].Module)
	}
}

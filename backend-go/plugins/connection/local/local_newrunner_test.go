package local_test

import (
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	localplugin "air-traffic-control/backend/plugins/connection/local"
)

func TestNewRunner_Overrides(t *testing.T) {
	p := localplugin.New()
	dir := t.TempDir()

	runner, err := p.NewRunner(plugin.HostFacts{Overrides: map[string]string{
		"shell":       "  bash  ",
		"working_dir": " " + dir + " ",
		"unrelated":   "ignored",
	}})
	if err != nil {
		t.Fatalf("NewRunner failed: %v", err)
	}
	r, ok := runner.(*localplugin.Runner)
	if !ok {
		t.Fatalf("expected *localplugin.Runner, got %T", runner)
	}
	if r.Shell != "bash" {
		t.Errorf("Shell = %q, want %q", r.Shell, "bash")
	}
	if r.WorkingDir != dir {
		t.Errorf("WorkingDir = %q, want %q", r.WorkingDir, dir)
	}
}

func TestNewRunner_BlankOverridesKeepDefaults(t *testing.T) {
	p := localplugin.New()
	runner, err := p.NewRunner(plugin.HostFacts{Overrides: map[string]string{
		"shell":       "   ",
		"working_dir": "",
	}})
	if err != nil {
		t.Fatalf("NewRunner failed: %v", err)
	}
	r := runner.(*localplugin.Runner)
	if r.Shell != localplugin.DefaultShell {
		t.Errorf("Shell = %q, want default %q", r.Shell, localplugin.DefaultShell)
	}
	if r.WorkingDir != localplugin.DefaultWorkingDir {
		t.Errorf("WorkingDir = %q, want default %q", r.WorkingDir, localplugin.DefaultWorkingDir)
	}
}

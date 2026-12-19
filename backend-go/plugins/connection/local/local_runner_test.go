package local_test

import (
	"context"
	"strings"
	"testing"
	"time"

	localplugin "air-traffic-control/backend/plugins/connection/local"
)

func TestRunner_RunCommand(t *testing.T) {
	ctx := context.Background()

	// A nil Runner falls back to the default shell instead of panicking.
	var nilRunner *localplugin.Runner
	out, err := nilRunner.RunCommand(ctx, "echo nil-runner")
	if err != nil {
		t.Fatalf("nil Runner RunCommand failed: %v", err)
	}
	if !strings.Contains(out, "nil-runner") {
		t.Errorf("unexpected nil runner output: %q", out)
	}

	// Explicit shell and working directory are applied to the child process.
	dir := t.TempDir()
	r := &localplugin.Runner{Shell: "bash", WorkingDir: " " + dir + " "}
	out, err = r.RunCommand(ctx, "pwd")
	if err != nil {
		t.Fatalf("RunCommand with working directory failed: %v", err)
	}
	if got := strings.TrimSpace(out); got != dir {
		t.Errorf("working directory = %q, want %q", got, dir)
	}

	// A non-zero exit status surfaces both the wrapped error and captured output.
	out, err = r.RunCommand(ctx, "echo boom; exit 7")
	if err == nil {
		t.Fatal("expected error for non-zero exit status")
	}
	if !strings.Contains(out, "boom") {
		t.Errorf("expected captured output %q to contain %q", out, "boom")
	}
	if !strings.Contains(err.Error(), "local execution failed") {
		t.Errorf("expected wrapped execution error, got %v", err)
	}

	// A shell binary that is not installed fails gracefully with an error.
	missing := &localplugin.Runner{Shell: "atc-test-shell-does-not-exist"}
	if _, err := missing.RunCommand(ctx, "true"); err == nil {
		t.Fatal("expected error for missing shell binary")
	} else if !strings.Contains(err.Error(), "local execution failed") {
		t.Errorf("expected wrapped execution error, got %v", err)
	}
}

func TestRunner_RunCommand_ContextCancellation(t *testing.T) {
	r := &localplugin.Runner{Shell: "sh"}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.RunCommand(canceled, "sleep 5"); err == nil {
		t.Fatal("expected error for canceled context")
	}

	timedOut, cancelTimeout := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelTimeout()
	start := time.Now()
	if _, err := r.RunCommand(timedOut, "sleep 5"); err == nil {
		t.Fatal("expected error for timed-out context")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("timed-out command took %v, expected prompt termination", elapsed)
	}
}

package main

import (
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/ssh"
)

// TestLocalExecBudget covers the nil receiver, the zero-value default and an
// explicit short budget.
func TestLocalExecBudget(t *testing.T) {
	var nilRunner *sshWithLocalFallbackRunner
	if got := nilRunner.localExecBudget(); got != defaultLocalExecTimeout {
		t.Fatalf("nil runner budget = %s, want %s", got, defaultLocalExecTimeout)
	}
	if got := (&sshWithLocalFallbackRunner{}).localExecBudget(); got != defaultLocalExecTimeout {
		t.Fatalf("zero budget = %s, want default %s", got, defaultLocalExecTimeout)
	}
	short := 250 * time.Millisecond
	if got := (&sshWithLocalFallbackRunner{localTimeout: short}).localExecBudget(); got != short {
		t.Fatalf("configured budget = %s, want %s", got, short)
	}
}

// TestLocalFallbackRunner_EmptyHostUsesLocalExec proves the empty host is
// treated as the controller itself.
func TestLocalFallbackRunner_EmptyHostUsesLocalExec(t *testing.T) {
	runner := &sshWithLocalFallbackRunner{localTimeout: time.Second}
	out, err := runner.RunCommand(ssh.Config{}, "printf empty-host-ok")
	if err != nil {
		t.Fatalf("empty-host command should run locally, got %v", err)
	}
	if out != "empty-host-ok" {
		t.Fatalf("expected output empty-host-ok, got %q", out)
	}
}

// TestLocalFallbackRunner_NonLocalHostWithoutManagerFails covers the branch
// where neither SSH nor the localhost fallback applies.
func TestLocalFallbackRunner_NonLocalHostWithoutManagerFails(t *testing.T) {
	runner := &sshWithLocalFallbackRunner{}
	_, err := runner.RunCommand(ssh.Config{Host: "192.0.2.10"}, "true")
	if err == nil {
		t.Fatal("expected an error for a non-local host without an SSH manager")
	}
	if !strings.Contains(err.Error(), "ssh and local fallback failed for host 192.0.2.10") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestLocalFallbackRunner_FailingCommandReportsOutput covers the exec error
// branch that is not a deadline: the error names the exit failure and echoes
// the captured output.
func TestLocalFallbackRunner_FailingCommandReportsOutput(t *testing.T) {
	runner := &sshWithLocalFallbackRunner{localTimeout: time.Second}
	out, err := runner.RunCommand(ssh.Config{Host: "127.0.0.1"}, "printf partial; exit 3")
	if err == nil {
		t.Fatal("expected a non-zero exit to fail")
	}
	if out != "partial" {
		t.Fatalf("expected captured output partial, got %q", out)
	}
	if !strings.Contains(err.Error(), "local exec failed") || !strings.Contains(err.Error(), "partial") {
		t.Fatalf("unexpected error: %v", err)
	}
}

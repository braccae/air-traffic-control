package ansibleapi

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const (
	boundedHelperEnv  = "ANSIBLEAPI_TEST_HELPER"
	boundedHelperMode = "ANSIBLEAPI_TEST_MODE"
)

// TestBoundedExecHelperProcess is not a real test. When the bounded command
// tests re-execute this binary it behaves as a fake Ansible tool driven by
// ANSIBLEAPI_TEST_MODE; without the env marker it returns immediately so a
// normal `go test` run is unaffected.
func TestBoundedExecHelperProcess(t *testing.T) {
	if os.Getenv(boundedHelperEnv) != "1" {
		return
	}

	switch os.Getenv(boundedHelperMode) {
	case "success":
		os.Stdout.WriteString("helper ok")
		os.Exit(0)
	case "fail":
		os.Stderr.WriteString("helper failed")
		os.Exit(3)
	case "hang":
		// Block without triggering the runtime deadlock detector; the bounded
		// context is the only thing that can end this process.
		for {
			time.Sleep(time.Hour)
		}
	}
	os.Exit(0)
}

// boundedHelperCommand re-executes the test binary as the fake Ansible tool.
func boundedHelperCommand(timeout time.Duration, mode string) (*exec.Cmd, context.Context, context.CancelFunc) {
	cmd, ctx, cancel := runBounded(timeout, os.Args[0], "-test.run=TestBoundedExecHelperProcess")
	cmd.Env = append(os.Environ(), boundedHelperEnv+"=1", boundedHelperMode+"="+mode)
	return cmd, ctx, cancel
}

func TestRunBoundedCarriesDeadline(t *testing.T) {
	_, ctx, cancel := runBounded(shortCommandTimeout, os.Args[0])
	defer cancel()

	if _, ok := ctx.Deadline(); !ok {
		t.Fatal("runBounded context has no deadline")
	}
}

func TestRunBoundedHelperSuccess(t *testing.T) {
	cmd, _, cancel := boundedHelperCommand(shortCommandTimeout, "success")
	defer cancel()

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("CombinedOutput() error = %v, want nil", err)
	}
	if got := strings.TrimSpace(string(out)); got != "helper ok" {
		t.Errorf("output = %q, want %q", got, "helper ok")
	}
}

func TestRunBoundedHelperNonZeroExit(t *testing.T) {
	cmd, ctx, cancel := boundedHelperCommand(shortCommandTimeout, "fail")
	defer cancel()

	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("CombinedOutput() error = nil, want a non-zero exit error")
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("error = %v, want *exec.ExitError", err)
	}
	if exitErr.ExitCode() != 3 {
		t.Errorf("exit code = %d, want 3", exitErr.ExitCode())
	}
	if !strings.Contains(string(out), "helper failed") {
		t.Errorf("output = %q, want it to contain %q", string(out), "helper failed")
	}
	if annotated := boundedCommandError(ctx, os.Args[0], shortCommandTimeout, err); annotated != err {
		t.Errorf("boundedCommandError() = %v, want the original error %v", annotated, err)
	}
}

func TestRunBoundedHelperIsKilledOnTimeout(t *testing.T) {
	const timeout = 300 * time.Millisecond
	cmd, ctx, cancel := boundedHelperCommand(timeout, "hang")
	defer cancel()

	if err := cmd.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})

	start := time.Now()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		elapsed := time.Since(start)
		if err == nil {
			t.Fatal("Wait() error = nil, want a timeout error")
		}
		boundedErr := boundedCommandError(ctx, os.Args[0], timeout, err)
		if !errors.Is(boundedErr, context.DeadlineExceeded) {
			t.Errorf("error = %v, want it to wrap context.DeadlineExceeded", boundedErr)
		}
		if !strings.Contains(boundedErr.Error(), "timed out after") {
			t.Errorf("error = %v, want it to name the timeout", boundedErr)
		}
		if elapsed > 5*time.Second {
			t.Errorf("hung process took %v to be killed, want well under 5s", elapsed)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("hung helper process was not killed within 5s")
	}
}

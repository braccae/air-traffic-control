package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/agent"
)

// Documented ceilings in main.go: none. The re-exec helper below covers
// main() itself (it calls os.Exit, so it cannot run in-process), and every
// other statement is reached directly.

// The main() entry point can only be exercised end to end by re-executing the
// test binary as a child process with a controlled os.Args. The child runs
// exactly one helper test, is bounded by a context timeout, and touches
// nothing outside its own process.
const (
	mainReexecGuard = "ATC_AGENT_MAIN_REEXEC"
	mainReexecArgs  = "ATC_AGENT_MAIN_ARGS"
)

// TestMainReexecHelper is the subprocess entry point. In an ordinary test run
// the guard is unset and it does nothing; the re-exec tests start the binary
// with the guard set and the main() arguments encoded in the environment.
func TestMainReexecHelper(t *testing.T) {
	if os.Getenv(mainReexecGuard) != "1" {
		return
	}
	var args []string
	if raw := os.Getenv(mainReexecArgs); raw != "" {
		if err := json.Unmarshal([]byte(raw), &args); err != nil {
			t.Fatalf("main reexec helper: invalid arguments: %v", err)
		}
	}
	os.Args = append([]string{"atc-agent"}, args...)
	main()
}

// mainReexecResult is one completed child run: the captured streams and the
// process exit code (0 when the child exited cleanly).
type mainReexecResult struct {
	stdout   string
	stderr   string
	exitCode int
}

// runMainReexec runs main() in a child copy of this test binary with args as
// os.Args[1:]. A child that cannot start or outlives the timeout fails the
// test; a non-zero exit is reported in the result so the caller can assert the
// exact code.
func runMainReexec(t *testing.T, args ...string) mainReexecResult {
	t.Helper()
	rawArgs, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("encode helper args: %v", err)
	}

	cmdArgs := []string{"-test.run=^TestMainReexecHelper$"}
	if coverDir := mainCoverDir(); coverDir != "" {
		// The child writes its counters here at exit (including os.Exit
		// paths); the go tool merges them into the parent's profile.
		cmdArgs = append(cmdArgs, "-test.gocoverdir="+coverDir)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], cmdArgs...)
	cmd.Env = mainReexecEnv(os.Environ(), map[string]string{
		mainReexecGuard: "1",
		mainReexecArgs:  string(rawArgs),
	})
	cmd.WaitDelay = 5 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err = cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("re-executed main did not exit before the timeout\nstderr:\n%s", stderr.String())
	}
	res := mainReexecResult{stdout: stdout.String(), stderr: stderr.String()}
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("run re-executed main: %v", err)
		}
		res.exitCode = exitErr.ExitCode()
	}
	return res
}

// mainReexecEnv returns base with overrides applied, replacing (never
// duplicating) an inherited variable of the same name.
func mainReexecEnv(base []string, overrides map[string]string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		name, _, _ := strings.Cut(entry, "=")
		if _, replaced := overrides[name]; replaced {
			continue
		}
		out = append(out, entry)
	}
	for name, value := range overrides {
		out = append(out, name+"="+value)
	}
	return out
}

// mainCoverDir returns the -test.gocoverdir the go command passed to this test
// binary, or "" when the run has no coverage instrumentation.
func mainCoverDir() string {
	for _, arg := range os.Args {
		if strings.HasPrefix(arg, "-test.gocoverdir=") {
			return strings.TrimPrefix(arg, "-test.gocoverdir=")
		}
	}
	return ""
}

// TestMain_ReexecVersion covers main()'s success path: the signal context setup
// and the run() call returning nil, so the process exits 0 and prints the
// version.
func TestMain_ReexecVersion(t *testing.T) {
	res := runMainReexec(t, "version")
	if res.exitCode != 0 {
		t.Fatalf("main(version) exited %d, want 0\nstderr:\n%s", res.exitCode, res.stderr)
	}
	// The child's testing framework appends its own "PASS" line to stdout, so
	// match the version line instead of the whole stream.
	if got := strings.SplitN(res.stdout, "\n", 2)[0]; got != agentVersion {
		t.Errorf("main(version) first stdout line = %q, want %q (stdout %q)", got, agentVersion, res.stdout)
	}
}

// TestMain_ReexecUnknownSubcommandExitsOne covers main()'s error arm: the error
// is printed as "atc-agent: ..." on stderr and the process exits 1.
func TestMain_ReexecUnknownSubcommandExitsOne(t *testing.T) {
	res := runMainReexec(t, "bogus")
	if res.exitCode != 1 {
		t.Fatalf("main(bogus) exited %d, want 1\nstdout:\n%s\nstderr:\n%s", res.exitCode, res.stdout, res.stderr)
	}
	if !strings.Contains(res.stderr, "atc-agent:") || !strings.Contains(res.stderr, "unknown subcommand") {
		t.Errorf("main(bogus) stderr = %q, want the atc-agent unknown subcommand error", res.stderr)
	}
	if res.stdout != "" {
		t.Errorf("main(bogus) stdout = %q, want empty", res.stdout)
	}
}

// TestRunSubcommandArms covers run()'s run, enroll and help dispatch arms: both
// subcommands reject an unknown flag, and help prints usage with a nil error.
func TestRunSubcommandArms(t *testing.T) {
	ctx := context.Background()
	var out bytes.Buffer

	if err := run(ctx, []string{"run", "--bogus"}, nil, &out); err == nil || !strings.Contains(err.Error(), "run:") {
		t.Errorf("run(run --bogus) = %v, want a run parse error", err)
	}
	if err := run(ctx, []string{"enroll", "--bogus"}, nil, &out); err == nil || !strings.Contains(err.Error(), "enroll:") {
		t.Errorf("run(enroll --bogus) = %v, want an enroll parse error", err)
	}

	out.Reset()
	if err := run(ctx, []string{"help"}, nil, &out); err != nil {
		t.Fatalf("run(help) = %v, want nil", err)
	}
	if !strings.Contains(out.String(), "Usage:") || !strings.Contains(out.String(), "atc-agent run") {
		t.Errorf("run(help) output = %q, want the usage text", out.String())
	}
}

// TestCmdRunParseErrorAndAgentValidation covers cmdRun's two exits: a flag
// parse error is returned as-is, and a valid parse hands off to runAgent, whose
// validate guard rejects the empty server address before any dial.
func TestCmdRunParseErrorAndAgentValidation(t *testing.T) {
	if err := cmdRun(context.Background(), []string{"--bogus"}, nil); err == nil || !strings.Contains(err.Error(), "run:") {
		t.Errorf("cmdRun(--bogus) = %v, want a run parse error", err)
	}
	err := cmdRun(context.Background(), nil, func(string) string { return "" })
	if err == nil || err.Error() != "agent: --server (or ATC_AGENT_SERVER) is required" {
		t.Errorf("cmdRun(no server) = %v, want the --server required error", err)
	}
}

// TestCmdEnrollParseError covers cmdEnroll's flag parse error return.
func TestCmdEnrollParseError(t *testing.T) {
	var out bytes.Buffer
	if err := cmdEnroll(context.Background(), []string{"--bogus"}, nil, &out); err == nil || !strings.Contains(err.Error(), "enroll:") {
		t.Errorf("cmdEnroll(--bogus) = %v, want an enroll parse error", err)
	}
	if out.Len() != 0 {
		t.Errorf("cmdEnroll(--bogus) wrote %q, want nothing", out.String())
	}
}

// TestCmdEnrollEnrollError covers the enroll() error return: the token is
// present but the CA bundle does not exist, so the command fails before dialing.
func TestCmdEnrollEnrollError(t *testing.T) {
	getenv := func(key string) string {
		if key == "ATC_AGENT_ENROLLMENT_TOKEN" {
			return "one-time"
		}
		return ""
	}
	missing := filepath.Join(t.TempDir(), "missing-ca.crt")
	var out bytes.Buffer
	err := cmdEnroll(context.Background(), []string{"--server", "127.0.0.1:1", "--host-id", "node-a", "--ca", missing}, getenv, &out)
	if err == nil || !strings.Contains(err.Error(), "read CA certificate "+missing) {
		t.Fatalf("cmdEnroll(missing CA) = %v, want a read CA certificate error", err)
	}
	if out.Len() != 0 {
		t.Errorf("cmdEnroll(missing CA) wrote %q, want nothing", out.String())
	}
}

// TestCmdEnrollPrintsIssuedCertificate covers cmdEnroll's success path end to
// end over a real loopback TCP listener: the one-time token is exchanged for a
// certificate, the identity is persisted into the state directory and the
// expiry is printed.
func TestCmdEnrollPrintsIssuedCertificate(t *testing.T) {
	srv, addr, caPath := newAgentTCPServer(t)
	stateDir := t.TempDir()
	caPEM, err := os.ReadFile(caPath)
	if err != nil {
		t.Fatalf("read server CA: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, caFileName), caPEM, 0o600); err != nil {
		t.Fatalf("seed state-dir CA: %v", err)
	}
	token, _, err := srv.Enrollment().Create(context.Background(), "node-x", time.Minute)
	if err != nil {
		t.Fatalf("create enrollment token: %v", err)
	}
	getenv := func(key string) string {
		if key == "ATC_AGENT_ENROLLMENT_TOKEN" {
			return token
		}
		return ""
	}

	var out bytes.Buffer
	err = cmdEnroll(context.Background(), []string{"--server", addr, "--host-id", "node-x", "--state-dir", stateDir}, getenv, &out)
	if err != nil {
		t.Fatalf("cmdEnroll: %v", err)
	}
	if !strings.Contains(out.String(), "enrolled node-x:") || !strings.Contains(out.String(), "certificate valid until") {
		t.Errorf("cmdEnroll output = %q, want the enrolled summary", out.String())
	}
	for _, path := range []string{filepath.Join(stateDir, certFileName), filepath.Join(stateDir, keyFileName)} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("enrolled credential %s missing: %v", path, err)
		}
	}
}

// TestParseEnrollFlagsErrors covers parseEnrollFlags' two error returns: an
// unknown flag and a positional argument.
func TestParseEnrollFlagsErrors(t *testing.T) {
	if _, _, err := parseEnrollFlags([]string{"--bogus"}, nil); err == nil || !strings.Contains(err.Error(), "enroll:") {
		t.Errorf("parseEnrollFlags(--bogus) = %v, want an enroll parse error", err)
	}
	getenv := func(string) string { return "" }
	if _, _, err := parseEnrollFlags([]string{"extra"}, getenv); err == nil || !strings.Contains(err.Error(), "unexpected arguments") {
		t.Errorf("parseEnrollFlags(extra) = %v, want an unexpected arguments error", err)
	}
}

// newAgentTCPServer starts an in-process agent server on a real loopback TCP
// listener (cmdEnroll owns no dialer seam, so the enroll command must dial a
// real address) and returns it with its address and CA bundle path.
func newAgentTCPServer(t *testing.T) (*agent.Server, string, string) {
	t.Helper()
	dir := t.TempDir()
	srv, err := agent.NewServer(agent.Config{
		Listen:             "127.0.0.1:0",
		CADir:              filepath.Join(dir, "ca"),
		AuditLogPath:       filepath.Join(dir, "audit.jsonl"),
		ServerName:         "atc-agent",
		CertificateTTL:     time.Minute,
		EnrollmentTokenTTL: time.Minute,
	})
	if err != nil {
		t.Fatalf("agent.NewServer: %v", err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen loopback: %v", err)
	}
	if err := srv.ServeListener(lis); err != nil {
		_ = lis.Close()
		t.Fatalf("ServeListener: %v", err)
	}
	t.Cleanup(srv.Stop)
	return srv, lis.Addr().String(), filepath.Join(dir, "ca", "ca.crt")
}

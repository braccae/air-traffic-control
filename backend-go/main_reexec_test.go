package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"air-traffic-control/backend/pkg/plugin"
)

// The main() entry point can only be exercised end to end by re-executing the
// test binary as a subprocess: the helper below runs main() with a controlled
// os.Args, an isolated HOME/XDG tree, an empty PATH and an ephemeral loopback
// port. Nothing outside the temp tree is touched, and no host binary, network
// peer or tailscale node is ever started for real.
const (
	mainReexecGuard = "ATC_TEST_MAIN_REEXEC"
	mainReexecArgs  = "ATC_TEST_MAIN_ARGS"
)

// offlineMainDialer refuses every connection. The connection/tailscale plugin
// is pinned to it so a code path that resolves the tailnet transport can never
// bring up tsnet in the helper process.
type offlineMainDialer struct{}

func (offlineMainDialer) Dial(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("main reexec test: network access disabled")
}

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
			fmt.Fprintf(os.Stderr, "main reexec helper: invalid arguments: %v\n", err)
			os.Exit(2)
		}
	}
	pinOfflineTailscaleDialer(t)
	os.Args = append([]string{"air-traffic-control-daemon"}, args...)
	main()
}

// pinOfflineTailscaleDialer replaces the tailscale connection plugin's dialer
// for this process. Unlike pinTailscaleDialer it registers no cleanup: main()
// may call os.Exit, and the helper process is short-lived anyway.
func pinOfflineTailscaleDialer(t *testing.T) {
	t.Helper()
	p, ok := plugin.Get("connection/tailscale")
	if !ok {
		t.Fatal("connection/tailscale plugin is not registered; cannot make the re-exec hermetic")
	}
	setter, ok := p.(interface{ SetDialer(plugin.Dialer) })
	if !ok {
		t.Fatal("connection/tailscale plugin does not expose SetDialer; cannot make the re-exec hermetic")
	}
	setter.SetDialer(offlineMainDialer{})
}

// mainHelperEnv builds the isolated environment for a re-executed daemon: a
// private HOME/XDG tree, a private Ansible venv path (so the checkout's data
// directory is never touched), and an empty PATH directory so every host
// binary probe fails instead of running something real.
func mainHelperEnv(t *testing.T) map[string]string {
	t.Helper()
	home := t.TempDir()
	dirs := map[string]string{
		"HOME":              home,
		"XDG_CONFIG_HOME":   filepath.Join(home, "config"),
		"XDG_DATA_HOME":     filepath.Join(home, "data"),
		"XDG_CACHE_HOME":    filepath.Join(home, "cache"),
		"XDG_RUNTIME_DIR":   filepath.Join(home, "run"),
		"ANSIBLE_VENV_PATH": filepath.Join(home, "ansible-venv"),
		"PATH":              filepath.Join(home, "empty-path"),
	}
	for name, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", name, err)
		}
	}
	env := dirs
	// Never let the inherited environment turn on a real tailscale, restic or
	// vault credential path in the child.
	env["TS_AUTHKEY"] = ""
	env["TAILSCALE_AUTHKEY"] = ""
	env["RESTIC_PASSWORD"] = ""
	env["ANSIBLE_VAULT_PASSWORD"] = ""
	return env
}

// mergeEnv returns base with the overrides applied (replacing, never
// duplicating, an inherited variable of the same name).
func mergeEnv(base []string, overrides map[string]string) []string {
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

// installFakeAnsibleVenv writes a healthy-looking managed Ansible venv into the
// environment's ANSIBLE_VENV_PATH. The binaries are tiny shell stubs: ansible
// --version succeeds, ansible-galaxy lists nothing and "installs" successfully.
// That lets main() take the venv-ready path and lets the collections catalog
// pass report installed entries without any real ansible, galaxy or network.
func installFakeAnsibleVenv(t *testing.T, env map[string]string) {
	t.Helper()
	binDir := filepath.Join(env["ANSIBLE_VENV_PATH"], "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir fake venv: %v", err)
	}
	stubs := map[string]string{
		"python":         "#!/bin/sh\nexit 0\n",
		"ansible":        "#!/bin/sh\nexit 0\n",
		"ansible-galaxy": "#!/bin/sh\ncase \"$*\" in *\"collection list\"*) echo '{}' ;; esac\nexit 0\n",
	}
	for name, script := range stubs {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(script), 0o755); err != nil {
			t.Fatalf("write fake %s: %v", name, err)
		}
	}
}

// syncBuffer is a goroutine-safe log sink: the child process writes to it from
// an os/exec copy goroutine while the test polls it for expected log lines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// mainHelper is one re-executed daemon process.
type mainHelper struct {
	cmd    *exec.Cmd
	stdout syncBuffer
	stderr syncBuffer
	done   chan error
	waited bool
}

// startMainHelper launches the test binary as a daemon with args as main()'s
// os.Args[1:]. The child runs in dir so every repo-relative store resolves
// inside a temp directory. Its coverage counters go to the same directory as
// this test process, so main() coverage is merged into the parent profile.
func startMainHelper(t *testing.T, env map[string]string, dir string, args ...string) *mainHelper {
	t.Helper()

	rawArgs, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("encode helper args: %v", err)
	}
	env[mainReexecGuard] = "1"
	env[mainReexecArgs] = string(rawArgs)

	cmdArgs := []string{"-test.run=^TestMainReexecHelper$"}
	if coverDir := testCoverDir(); coverDir != "" {
		// The child writes its counters here at exit (including os.Exit
		// paths); the parent's profile generation merges them later.
		cmdArgs = append(cmdArgs, "-test.gocoverdir="+coverDir)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	cmd := exec.CommandContext(ctx, os.Args[0], cmdArgs...)
	cmd.Dir = dir
	cmd.Env = mergeEnv(os.Environ(), env)
	cmd.WaitDelay = 5 * time.Second

	h := &mainHelper{cmd: cmd, done: make(chan error, 1)}
	cmd.Stdout = &h.stdout
	cmd.Stderr = &h.stderr
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start daemon helper: %v", err)
	}
	go func() { h.done <- cmd.Wait() }()

	t.Cleanup(func() {
		cancel()
		if h.waited {
			return
		}
		if h.cmd.Process != nil {
			_ = h.cmd.Process.Kill()
		}
		select {
		case <-h.done:
			h.waited = true
		case <-time.After(10 * time.Second):
			t.Errorf("re-executed daemon did not exit after kill")
		}
	})
	return h
}

// wait blocks until the daemon exits, killing it (with a bounded wait) when
// timeout expires so a wedged child can never be leaked.
func (h *mainHelper) wait(t *testing.T, timeout time.Duration) error {
	t.Helper()
	select {
	case err := <-h.done:
		h.waited = true
		return err
	case <-time.After(timeout):
	}
	if h.cmd.Process != nil {
		_ = h.cmd.Process.Kill()
	}
	select {
	case <-h.done:
		h.waited = true
	case <-time.After(10 * time.Second):
		t.Fatalf("daemon did not exit after kill")
	}
	t.Fatalf("daemon did not exit within %s\nstderr:\n%s", timeout, h.stderr.String())
	return nil
}

// testCoverDir returns the -test.gocoverdir the go command passed to this test
// binary, or "" when the run has no coverage instrumentation.
func testCoverDir() string {
	for _, arg := range os.Args {
		if strings.HasPrefix(arg, "-test.gocoverdir=") {
			return strings.TrimPrefix(arg, "-test.gocoverdir=")
		}
	}
	return ""
}

// reserveLoopbackPort returns a currently free loopback TCP port. The small
// window between closing the probe listener and the daemon binding it is the
// standard trade-off for letting a black-box process pick its own port.
func reserveLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve loopback port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatalf("release loopback port: %v", err)
	}
	return port
}

// waitForHealth polls /api/health until the daemon answers healthy or the
// deadline expires. It is a bounded poll, never a fixed sleep race.
func waitForHealth(t *testing.T, baseURL string, timeout time.Duration) {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(timeout)
	last := "no response yet"
	for time.Now().Before(deadline) {
		resp, err := client.Get(baseURL + "/api/health")
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			var payload map[string]any
			if resp.StatusCode == http.StatusOK && json.Unmarshal(body, &payload) == nil && payload["status"] == "healthy" {
				return
			}
			last = fmt.Sprintf("status %d: %s", resp.StatusCode, body)
		} else {
			last = err.Error()
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("daemon never answered /api/health: %s", last)
}

// waitForTelemetryTick reads the hub websocket until the 2s telemetry ticker
// broadcasts a tick. Waiting for the real broadcast (instead of sleeping past
// the interval) also proves the load-average ticker runs while serving.
func waitForTelemetryTick(t *testing.T, wsURL string, timeout time.Duration) {
	t.Helper()
	conn, resp, err := gws.DefaultDialer.Dial(wsURL, nil)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatalf("dial daemon websocket: %v", err)
	}
	defer conn.Close()

	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	for {
		var msg struct {
			Type string `json:"type"`
		}
		if err := conn.ReadJSON(&msg); err != nil {
			t.Fatalf("read telemetry tick from daemon websocket: %v", err)
		}
		if msg.Type == "telemetry_tick" {
			return
		}
	}
}

// waitForLog polls the daemon's stderr until it contains want. It is a bounded
// poll, so a slow machine only delays the check instead of racing it.
func waitForLog(t *testing.T, logs *syncBuffer, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if strings.Contains(logs.String(), want) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("daemon log never contained %q:\n%s", want, logs.String())
}

// TestMain_LifecycleServesHealthAndShutsDownOnSIGTERM drives main() through a
// complete daemon lifecycle: flags, host cache, a ready Ansible venv, plugin
// APIs and their services, the HTTP listener, a telemetry tick, then SIGTERM
// for the graceful shutdown.
func TestMain_LifecycleServesHealthAndShutsDownOnSIGTERM(t *testing.T) {
	port := reserveLoopbackPort(t)
	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	env := mainHelperEnv(t)
	installFakeAnsibleVenv(t, env)
	h := startMainHelper(t, env, t.TempDir(),
		"-port", strconv.Itoa(port),
		"-db", dbPath,
	)

	baseURL := "http://127.0.0.1:" + strconv.Itoa(port)
	waitForHealth(t, baseURL, 60*time.Second)
	waitForTelemetryTick(t, "ws://127.0.0.1:"+strconv.Itoa(port)+"/ws", 15*time.Second)
	// Wait for the async startup work instead of assuming it finished: the
	// venv-ready log comes from main() and the catalog log from its goroutine.
	waitForLog(t, &h.stderr, "ansible environment ready at", 15*time.Second)
	waitForLog(t, &h.stderr, "ansible collections: installed baseline catalog entries", 15*time.Second)

	if err := h.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM: %v", err)
	}
	if err := h.wait(t, 60*time.Second); err != nil {
		t.Fatalf("daemon exited with %v after SIGTERM, want a clean 0\nstderr:\n%s", err, h.stderr.String())
	}

	logs := h.stderr.String()
	if !strings.Contains(logs, "Starting Air Traffic Control Go Core Daemon on port") {
		t.Errorf("startup log missing from daemon stderr:\n%s", logs)
	}
	if !strings.Contains(logs, "Air Traffic Control backend listening on") {
		t.Errorf("listen log missing from daemon stderr:\n%s", logs)
	}
}

// TestMain_EarlyExitPaths covers main()'s short-lived exits with short
// timeouts: a bad flag (flag package exit 2), an unopenable host cache
// (log.Fatalf exit 1), and the proxy subcommand usage error (exit 1).
func TestMain_EarlyExitPaths(t *testing.T) {
	env := mainHelperEnv(t)
	dir := t.TempDir()

	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("write blocker file: %v", err)
	}

	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStderr string
	}{
		{
			name:       "bad flag",
			args:       []string{"-definitely-not-a-flag"},
			wantCode:   2,
			wantStderr: "flag provided but not defined",
		},
		{
			name:       "unopenable host cache",
			args:       []string{"-db", filepath.Join(blocker, "hosts-cache.sqlite")},
			wantCode:   1,
			wantStderr: "Failed to open host cache",
		},
		{
			name:       "proxy usage error",
			args:       []string{"proxy"},
			wantCode:   1,
			wantStderr: "proxy error: usage: proxy <host> <port>",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := startMainHelper(t, env, dir, tc.args...)
			err := h.wait(t, 60*time.Second)
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("daemon exit = %v, want an ExitError with code %d", err, tc.wantCode)
			}
			if code := exitErr.ExitCode(); code != tc.wantCode {
				t.Fatalf("daemon exit code = %d, want %d\nstderr:\n%s", code, tc.wantCode, h.stderr.String())
			}
			if !strings.Contains(h.stderr.String(), tc.wantStderr) {
				t.Fatalf("stderr does not contain %q:\n%s", tc.wantStderr, h.stderr.String())
			}
		})
	}
}

// TestMain_ServerBindFailureExitsNonZero covers the serve error branch: when
// the port is already taken, serveAndShutdown reports the listener error and
// main() exits through log.Fatalf instead of pretending the daemon started.
func TestMain_ServerBindFailureExitsNonZero(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("occupy loopback port: %v", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	h := startMainHelper(t, mainHelperEnv(t), t.TempDir(),
		"-port", strconv.Itoa(port),
		"-db", filepath.Join(t.TempDir(), "hosts-cache.sqlite"),
	)
	err = h.wait(t, 60*time.Second)
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("daemon exit = %v, want an ExitError", err)
	}
	if code := exitErr.ExitCode(); code != 1 {
		t.Fatalf("daemon exit code = %d, want 1\nstderr:\n%s", code, h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "Server stopped") {
		t.Fatalf("stderr does not report the serve failure:\n%s", h.stderr.String())
	}
}

// TestMain_ProxySubcommandSucceeds covers the proxy branch's success return:
// the ssh connection plugin's Dialer is a plain TCP dial, so pointing it at a
// loopback listener (with stdin at EOF) makes ForwardStreams return nil and
// main() exit cleanly.
func TestMain_ProxySubcommandSucceeds(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen loopback: %v", err)
	}
	defer ln.Close()

	accepted := make(chan struct{})
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			close(accepted)
			return
		}
		defer conn.Close()
		_, _ = io.Copy(io.Discard, conn)
		close(accepted)
	}()

	port := ln.Addr().(*net.TCPAddr).Port
	h := startMainHelper(t, mainHelperEnv(t), t.TempDir(), "proxy", "127.0.0.1", strconv.Itoa(port))
	if err := h.wait(t, 60*time.Second); err != nil {
		t.Fatalf("proxy subcommand exited with %v, want 0\nstderr:\n%s", err, h.stderr.String())
	}

	select {
	case <-accepted:
	case <-time.After(10 * time.Second):
		t.Fatal("proxy listener never saw the daemon connection close")
	}
}

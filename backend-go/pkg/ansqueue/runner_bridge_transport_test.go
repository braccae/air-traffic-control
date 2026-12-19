package ansqueue

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"air-traffic-control/backend/pkg/plugin"
)

// bridgeStubID is the plugin ID ResolveDialer selects for a tailnet route.
const bridgeStubID = "connection/tailscale"

// bridgeStubPlugin is a transport plugin that satisfies plugin.Dialer with an
// in-process dialer, so the loopback bridge starts without tsnet or a host.
type bridgeStubPlugin struct{ dial plugin.Dialer }

func (p *bridgeStubPlugin) Meta() plugin.Meta {
	return plugin.Meta{ID: bridgeStubID, Kind: plugin.KindConnection, Name: "tailscale-bridge-stub"}
}

func (p *bridgeStubPlugin) Compatible(plugin.HostFacts) bool { return true }

func (p *bridgeStubPlugin) Requirements() plugin.Requirements { return plugin.Requirements{} }

func (p *bridgeStubPlugin) Probe(context.Context, plugin.Runner, plugin.HostFacts) (plugin.Detection, error) {
	return plugin.Detection{}, nil
}

func (p *bridgeStubPlugin) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	return p.dial.Dial(ctx, network, address)
}

// swapRegisteredPlugin replaces the process-wide plugin registered under id
// for the duration of the test and restores the original with t.Cleanup. The
// plugin package exposes no removal API, so this reaches its registry map
// directly while holding the registry's own lock (the same approach
// pkg/rcloneapi's tests use). A nil replacement removes the entry.
func swapRegisteredPlugin(t *testing.T, id string, replacement plugin.Plugin) {
	t.Helper()
	reg := reflect.ValueOf(plugin.DefaultRegistry()).Elem()
	muField := reg.FieldByName("mu")
	pluginsField := reg.FieldByName("plugins")
	if !muField.IsValid() || !pluginsField.IsValid() {
		t.Fatalf("plugin registry layout changed: mu valid=%v, plugins valid=%v", muField.IsValid(), pluginsField.IsValid())
	}
	mu := (*sync.RWMutex)(unsafe.Pointer(muField.UnsafeAddr()))
	plugins := (*map[string]plugin.Plugin)(unsafe.Pointer(pluginsField.UnsafeAddr()))

	apply := func(p plugin.Plugin, present bool) {
		if present {
			(*plugins)[id] = p
		} else {
			delete(*plugins, id)
		}
	}

	mu.Lock()
	original, had := (*plugins)[id]
	apply(replacement, replacement != nil)
	mu.Unlock()

	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		apply(original, had)
	})
}

// withExhaustedFileDescriptors runs fn while the process cannot allocate a new
// file descriptor: the soft RLIMIT_NOFILE is lowered and /dev/null is opened
// until the kernel answers EMFILE, then everything is restored. This produces a
// real net.Listen failure without mocking the net package.
func withExhaustedFileDescriptors(t *testing.T, fn func()) {
	t.Helper()

	var original syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &original); err != nil {
		t.Fatalf("getrlimit(RLIMIT_NOFILE): %v", err)
	}
	lowered := original
	lowered.Cur = 64
	if original.Cur < lowered.Cur {
		lowered.Cur = original.Cur
	}
	if lowered.Max < lowered.Cur {
		lowered.Cur = lowered.Max
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lowered); err != nil {
		t.Fatalf("setrlimit(RLIMIT_NOFILE): %v", err)
	}

	var held []*os.File
	defer func() {
		for _, f := range held {
			_ = f.Close()
		}
		if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &original); err != nil {
			t.Errorf("restore RLIMIT_NOFILE: %v", err)
		}
	}()
	for {
		f, err := os.Open(os.DevNull)
		if err != nil {
			break
		}
		held = append(held, f)
	}

	fn()
}

func dialLoopback(port int) (net.Conn, error) {
	return net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), time.Second)
}

func assertForwarderReachable(t *testing.T, port int) {
	t.Helper()
	conn, err := dialLoopback(port)
	if err != nil {
		t.Fatalf("forwarder on 127.0.0.1:%d is not accepting: %v", port, err)
	}
	_ = conn.Close()
}

func assertForwarderClosed(t *testing.T, port int) {
	t.Helper()
	conn, err := dialLoopback(port)
	if err == nil {
		_ = conn.Close()
		t.Fatalf("forwarder on 127.0.0.1:%d still accepts after stop", port)
	}
}

// bridgeTask is a single-host tailnet mutation with an explicit proxy command,
// so the bridge has something to clear and its port has somewhere to differ.
func bridgeTask() Task {
	return Task{
		ID:              "task-bridge",
		Title:           "Bridge me",
		TargetNodeID:    "node-a",
		TargetNodeName:  "a",
		TargetHostRoute: "100.64.0.1",
		TargetSSHUser:   "core",
		TargetSSHPort:   2222,
		Connection: &Connection{
			Plugin:       "connection/tailscale",
			Host:         "100.64.0.1",
			Port:         2222,
			User:         "core",
			ProxyCommand: "ssh -W %h:%p bastion",
		},
		Steps: []Step{{Name: "Ping", Module: "ansible.builtin.ping", Parameters: map[string]any{}}},
	}
}

// installBridgeStub registers the transport stub for one test and restores the
// registry afterwards.
func installBridgeStub(t *testing.T) {
	t.Helper()
	dialer := dialerFunc(func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("stub transport: no upstream")
	})
	swapRegisteredPlugin(t, bridgeStubID, &bridgeStubPlugin{dial: dialer})
}

// TestLoopbackBridgeRewritesTailnetTask covers the successful bridge: the task
// is rewritten to the forwarder's loopback port and the forwarder is closed by
// the caller (and by ExecuteTaskOneByOne's deferred stop).
func TestLoopbackBridgeRewritesTailnetTask(t *testing.T) {
	installBridgeStub(t)
	task := bridgeTask()

	rewritten, stop, err := bridgeTaskToLoopback(task)
	if err != nil {
		t.Fatalf("bridgeTaskToLoopback: %v", err)
	}
	if stop == nil {
		t.Fatal("a tailnet task must be bridged")
	}
	t.Cleanup(stop)

	conn := rewritten.Connection
	if conn == nil {
		t.Fatal("rewritten task lost its connection block")
	}
	if conn.Host != "127.0.0.1" {
		t.Fatalf("connection host = %q, want 127.0.0.1", conn.Host)
	}
	if conn.Port == 0 || conn.Port == task.Connection.Port {
		t.Fatalf("connection port = %d, want the ephemeral forwarder port", conn.Port)
	}
	if conn.ProxyCommand != "" {
		t.Fatalf("proxy command was not cleared: %q", conn.ProxyCommand)
	}
	if rewritten.TargetHostRoute != "127.0.0.1" {
		t.Fatalf("target host route = %q, want 127.0.0.1", rewritten.TargetHostRoute)
	}

	assertForwarderReachable(t, conn.Port)
	stop()
	assertForwarderClosed(t, conn.Port)
}

// TestExecuteTaskOneByOneStopsBridge covers the deferred stopForward in
// ExecuteTaskOneByOne: while ansible runs the forwarder accepts, and once the
// run returns it is closed.
func TestExecuteTaskOneByOneStopsBridge(t *testing.T) {
	installBridgeStub(t)
	task := bridgeTask()
	var forwarderPort int

	res, err := ExecuteTaskOneByOne(context.Background(), task, Options{
		WorkDir: t.TempDir(),
		Exec: func(_ context.Context, _ string, args []string, _ ExecOptions) (ExecResult, error) {
			data, err := os.ReadFile(args[1])
			if err != nil {
				t.Fatalf("read inventory: %v", err)
			}
			var inv struct {
				All struct {
					Hosts map[string]struct {
						AnsibleHost string `json:"ansible_host"`
						AnsibleUser string `json:"ansible_user"`
						AnsiblePort int    `json:"ansible_port"`
					} `json:"hosts"`
				} `json:"all"`
			}
			if err := json.Unmarshal(data, &inv); err != nil {
				t.Fatalf("decode inventory %s: %v", data, err)
			}
			host, ok := inv.All.Hosts["a"]
			if !ok {
				t.Fatalf("inventory does not name the task host: %s", data)
			}
			if host.AnsibleHost != "127.0.0.1" || host.AnsibleUser != "core" {
				t.Fatalf("inventory host vars = %+v, want the loopback rewrite", host)
			}
			if host.AnsiblePort == 0 || host.AnsiblePort == task.Connection.Port {
				t.Fatalf("inventory port = %d, want the forwarder port", host.AnsiblePort)
			}
			forwarderPort = host.AnsiblePort

			playbook, err := os.ReadFile(args[len(args)-1])
			if err != nil {
				t.Fatalf("read playbook: %v", err)
			}
			if !strings.Contains(string(playbook), `ansible_host: "127.0.0.1"`) {
				t.Fatalf("playbook did not target loopback:\n%s", playbook)
			}

			// The deferred stop must not have run before ansible does.
			assertForwarderReachable(t, forwarderPort)
			return ExecResult{Stdout: okPayload, ExitCode: 0}, nil
		},
	})
	if err != nil {
		t.Fatalf("ExecuteTaskOneByOne: %v", err)
	}
	if !res.Success || res.Failed {
		t.Fatalf("result = %+v", res)
	}
	if forwarderPort == 0 {
		t.Fatal("exec never saw the bridged inventory")
	}
	assertForwarderClosed(t, forwarderPort)
}

// TestLoopbackBridgeListenFailure covers the listen-error branches of the
// forwarder, the bridge and ExecuteTaskOneByOne by really running out of file
// descriptors.
func TestLoopbackBridgeListenFailure(t *testing.T) {
	installBridgeStub(t)
	task := bridgeTask()
	workdir := t.TempDir()

	withExhaustedFileDescriptors(t, func() {
		if _, err := startLoopbackForwarder(dialerFunc(func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("unused")
		}), "100.64.0.1:22"); err == nil {
			t.Fatal("startLoopbackForwarder succeeded with no file descriptors left")
		}
		if _, stop, err := bridgeTaskToLoopback(task); err == nil || stop != nil {
			t.Fatalf("bridgeTaskToLoopback = (stop %v, err %v), want a listen error", stop != nil, err)
		}
		if _, err := ExecuteTaskOneByOne(context.Background(), task, Options{WorkDir: workdir, Exec: successExec()}); err == nil {
			t.Fatal("ExecuteTaskOneByOne must report the bridge listen failure")
		}
	})
}

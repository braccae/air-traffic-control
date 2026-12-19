package cockpit

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/ssh"
)

func TestHasCockpitBridge_RunnerError(t *testing.T) {
	runner := &mockSSHRunner{err: errors.New("ssh: connection refused")}
	session := NewBridgeSession(runner, ssh.Config{Host: "192.0.2.10", Port: 22, User: "core"})
	if session.HasCockpitBridge() {
		t.Fatal("expected HasCockpitBridge to be false when the runner fails")
	}
}

func TestHasCockpitBridge_EmptyOutput(t *testing.T) {
	runner := &mockSSHRunner{output: "   \n"}
	session := NewBridgeSession(runner, ssh.Config{Host: "192.0.2.10", Port: 22, User: "core"})
	if session.HasCockpitBridge() {
		t.Fatal("expected HasCockpitBridge to be false for blank output")
	}
}

func TestFetchRecentLogs_RunnerErrorIsWrapped(t *testing.T) {
	sentinel := errors.New("ssh: handshake failed")
	runner := &mockSSHRunner{err: sentinel}
	session := NewBridgeSession(runner, ssh.Config{Host: "192.0.2.10", Port: 22, User: "core"})

	logs, err := session.FetchRecentLogs(10, "")
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected wrapped sentinel error, got %v", err)
	}
	if !strings.Contains(err.Error(), "failed to read journal logs") {
		t.Errorf("expected context in error, got %q", err.Error())
	}
	if logs != nil {
		t.Errorf("expected nil logs on error, got %+v", logs)
	}
}

func TestFetchRecentLogs_SkipsMalformedAndEmptyLines(t *testing.T) {
	runner := &mockSSHRunner{
		output: "\n" +
			`not json` + "\n" +
			`{"MESSAGE":"ok","_SYSTEMD_UNIT":"nginx.service","__REALTIME_TIMESTAMP":"1"}` + "\n" +
			"\n" +
			`{"MESSAGE":42,"_SYSTEMD_UNIT":["x"],"__REALTIME_TIMESTAMP":false}`,
	}
	session := NewBridgeSession(runner, ssh.Config{Host: "192.0.2.10", Port: 22, User: "core"})

	logs, err := session.FetchRecentLogs(20, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []LogEntry{
		{Timestamp: "1", Service: "nginx.service", Message: "ok", Priority: "info"},
		{Priority: "info"},
	}
	if !reflect.DeepEqual(logs, want) {
		t.Errorf("expected %+v, got %+v", want, logs)
	}
}

func TestFetchRecentLogs_EmptyOutput(t *testing.T) {
	runner := &mockSSHRunner{output: ""}
	session := NewBridgeSession(runner, ssh.Config{Host: "192.0.2.10", Port: 22, User: "core"})

	logs, err := session.FetchRecentLogs(5, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(logs) != 0 {
		t.Errorf("expected no logs, got %+v", logs)
	}
}

func TestFetchRecentLogs_CommandConstruction(t *testing.T) {
	runner := &mockSSHRunner{}
	session := NewBridgeSession(runner, ssh.Config{Host: "192.0.2.10", Port: 22, User: "core"})

	if _, err := session.FetchRecentLogs(50, "podman.service"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := "journalctl -n 50 --output=json -u podman.service"; runner.lastCmd != want {
		t.Errorf("expected %q, got %q", want, runner.lastCmd)
	}

	if _, err := session.FetchRecentLogs(5, ""); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := "journalctl -n 5 --output=json"; runner.lastCmd != want {
		t.Errorf("expected %q, got %q", want, runner.lastCmd)
	}
}

func TestControlService_PropagatesRunnerError(t *testing.T) {
	sentinel := errors.New("ssh: permission denied")
	runner := &mockSSHRunner{err: sentinel}
	session := NewBridgeSession(runner, ssh.Config{Host: "192.0.2.10", Port: 22, User: "core"})

	err := session.ControlService("nginx.service", "restart")
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel error, got %v", err)
	}
	if want := "systemctl restart nginx.service"; runner.lastCmd != want {
		t.Errorf("expected %q, got %q", want, runner.lastCmd)
	}
}

func TestSplitLines(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"empty", "", nil},
		{"single line", "single", []string{"single"}},
		{"no trailing newline", "a\nb", []string{"a", "b"}},
		{"trailing newline dropped", "a\n", []string{"a"}},
		{"blank line preserved", "a\n\nb\n", []string{"a", "", "b"}},
		{"only newline", "\n", []string{""}},
		{"carriage return kept", "a\r\nb", []string{"a\r", "b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := splitLines(tt.in); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("splitLines(%q) = %#v, want %#v", tt.in, got, tt.want)
			}
		})
	}
}

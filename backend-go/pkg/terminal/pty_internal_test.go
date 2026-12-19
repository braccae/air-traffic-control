package terminal

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/nodeapi"
	sshclient "air-traffic-control/backend/pkg/ssh"
)

type recordingWriteCloser struct {
	buf    bytes.Buffer
	closed bool
}

func (w *recordingWriteCloser) Write(p []byte) (int, error) { return w.buf.Write(p) }

func (w *recordingWriteCloser) Close() error {
	w.closed = true
	return nil
}

func TestLocalPTYSessionMethodsOnPipe(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	session := &localPTYSession{ptmx: w}

	if _, err := session.Write([]byte("ping")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	reader := &localPTYSession{ptmx: r}
	got := make([]byte, 4)
	if _, err := reader.Read(got); err != nil {
		t.Fatalf("Read from pipe: %v", err)
	}
	if string(got) != "ping" {
		t.Fatalf("read %q, want %q", got, "ping")
	}

	// A pipe is not a terminal, so the ioctl-backed Resize must fail cleanly.
	if err := session.Resize(100, 30); err == nil {
		t.Fatal("expected Resize to fail on a non-tty pipe")
	}
	if err := session.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Close is idempotent via sync.Once.
	if err := session.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	_ = r.Close()
}

func TestLocalPTYSessionNilFields(t *testing.T) {
	session := &localPTYSession{}
	if err := session.Resize(80, 24); err == nil || !strings.Contains(err.Error(), "ptmx is nil") {
		t.Fatalf("Resize on empty session = %v, want ptmx is nil", err)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("Close on empty session: %v", err)
	}
}

func TestSSHPTYSessionMethods(t *testing.T) {
	stdin := &recordingWriteCloser{}
	session := &sshPTYSession{
		stdin:  stdin,
		stdout: strings.NewReader("ssh-output"),
	}

	buf := make([]byte, len("ssh-output"))
	if _, err := session.Read(buf); err != nil {
		t.Fatalf("Read: %v", err)
	}
	if string(buf) != "ssh-output" {
		t.Fatalf("read %q, want %q", buf, "ssh-output")
	}

	if _, err := session.Write([]byte("ls\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if stdin.buf.String() != "ls\n" {
		t.Fatalf("stdin received %q, want %q", stdin.buf.String(), "ls\n")
	}

	// No *ssh.Session is attached, so Resize must report the missing session.
	if err := session.Resize(100, 30); err == nil || !strings.Contains(err.Error(), "ssh session is nil") {
		t.Fatalf("Resize without session = %v, want ssh session is nil", err)
	}

	if err := session.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !stdin.closed {
		t.Fatal("Close did not close stdin")
	}
	// Close is idempotent via sync.Once.
	if err := session.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestIsLocalNode(t *testing.T) {
	mk := func(key, value string) *nodeapi.Object {
		node := nodeapi.NewObject()
		node.SetString(key, value)
		return node
	}

	cases := []struct {
		name string
		node *nodeapi.Object
		want bool
	}{
		{name: "nil", node: nil, want: false},
		{name: "loopback ip", node: mk("ip", "127.0.0.1"), want: true},
		{name: "localhost ip", node: mk("ip", "localhost"), want: true},
		{name: "ipv6 loopback", node: mk("ip", "::1"), want: true},
		{name: "short name", node: mk("shortName", "localhost"), want: true},
		{name: "name", node: mk("name", "localhost"), want: true},
		{name: "remote", node: mk("ip", "100.64.0.9"), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isLocalNode(tc.node); got != tc.want {
				t.Fatalf("isLocalNode(%v) = %v, want %v", tc.node, got, tc.want)
			}
		})
	}
}

func TestOpenSSHPTYRequiresNode(t *testing.T) {
	if _, err := OpenSSHPTY(context.Background(), nil, nil, 80, 24); err == nil || !strings.Contains(err.Error(), "node is nil") {
		t.Fatalf("OpenSSHPTY(nil node) = %v, want node is nil", err)
	}
}

func TestOpenSSHPTYWithoutHostAddress(t *testing.T) {
	// A zero-value pool is enough: no host address short-circuits before any
	// client is requested, so nothing dials out.
	pool := &sshclient.ClientPool{}

	cases := []struct {
		name string
		port any
	}{
		{name: "no port"},
		{name: "integer port", port: 2222},
		{name: "string port", port: "2222"},
		{name: "invalid string port", port: "not-a-port"},
		{name: "non-positive port", port: 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := nodeapi.NewObject()
			node.SetString("shortName", "cold-war")
			if tc.port != nil {
				if err := node.SetJSON("port", tc.port); err != nil {
					t.Fatalf("SetJSON port: %v", err)
				}
			}
			_, err := OpenSSHPTY(context.Background(), pool, node, 80, 24)
			if err == nil || !strings.Contains(err.Error(), "no host address available") {
				t.Fatalf("OpenSSHPTY = %v, want no host address available", err)
			}
		})
	}
}

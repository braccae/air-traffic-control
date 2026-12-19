package tailscale

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// meshHelperEnv marks a re-executed test binary as the fake tailscale CLI.
const meshHelperEnv = "MESH_TEST_HELPER"

// TestMeshHelperProcess is not a real test. When the test binary is re-executed
// by the fake status command it behaves as `tailscale status --json`, driven by
// MESH_TEST_MODE. Without the env marker it returns immediately so a normal
// `go test` run is unaffected.
func TestMeshHelperProcess(t *testing.T) {
	if os.Getenv(meshHelperEnv) != "1" {
		return
	}

	switch os.Getenv("MESH_TEST_MODE") {
	case "success":
		os.Stdout.WriteString(`{
			"BackendState": "Running",
			"Self": {
				"ID": "self-id",
				"HostName": "self-host",
				"DNSName": "self.example.ts.net.",
				"TailscaleIPs": ["100.64.0.1"],
				"Online": true
			},
			"Peer": {
				"peer-id": {
					"ID": "peer-id",
					"HostName": "peer-host",
					"DNSName": "peer.example.ts.net.",
					"TailscaleIPs": ["100.64.0.2"],
					"Online": true,
					"Active": true,
					"OS": "linux",
					"Relay": "fra",
					"RxBytes": 123,
					"TxBytes": 456
				}
			}
		}`)
	case "full":
		os.Stdout.WriteString(`{
			"BackendState": "Running",
			"Self": {
				"ID": "self-id",
				"PublicKey": "nodekey:abc",
				"HostName": "self-host",
				"DNSName": "self.example.ts.net.",
				"TailscaleIPs": ["100.64.0.1", "fd7a:115c:a1e0::1"],
				"Addrs": ["192.168.1.10:41641"],
				"Tags": ["tag:host"],
				"OS": "linux",
				"Online": true,
				"ExitNode": true
			},
			"Peer": {
				"peer-id": {
					"ID": "peer-id",
					"HostName": "peer-host",
					"DNSName": "peer.example.ts.net.",
					"TailscaleIPs": ["100.64.0.2"],
					"Addrs": ["192.168.1.11:41641"],
					"Tags": ["tag:worker"],
					"OS": "linux",
					"Online": true,
					"Active": true,
					"Relay": "fra",
					"RxBytes": 123,
					"TxBytes": 456
				}
			}
		}`)
	case "empty":
		os.Stdout.WriteString(`{}`)
	case "malformed":
		os.Stdout.WriteString(`{"BackendState": "Running", "Peer":`)
	case "fail":
		os.Stderr.WriteString("tailscale: tailscaled is not running")
		os.Exit(1)
	case "block":
		// Block until the context-aware exec kills this helper process.
		// Sleep on a timer rather than select{}: with no runnable goroutines
		// and no pending timers the runtime's deadlock detector would exit
		// this helper with status 2 almost immediately, before the caller's
		// context deadline fires.
		time.Sleep(time.Minute)
	}
	os.Exit(0)
}

// fakeStatusCommand returns an injectable status command that re-executes this
// test binary as the fake tailscale CLI in the requested mode.
func fakeStatusCommand(mode string) func(context.Context) *exec.Cmd {
	return func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=TestMeshHelperProcess")
		cmd.Env = append(os.Environ(), meshHelperEnv+"=1", "MESH_TEST_MODE="+mode)
		return cmd
	}
}

func useFakeStatusCommand(t *testing.T, mode string) {
	t.Helper()
	original := statusCommand
	statusCommand = fakeStatusCommand(mode)
	t.Cleanup(func() { statusCommand = original })
}

func TestGetLocalStatusContext_Success(t *testing.T) {
	useFakeStatusCommand(t, "success")

	status, err := GetLocalStatusContext(context.Background())
	if err != nil {
		t.Fatalf("GetLocalStatusContext() error = %v, want nil", err)
	}
	if status.BackendState != "Running" {
		t.Errorf("BackendState = %q, want %q", status.BackendState, "Running")
	}
	if status.Self.ID != "self-id" || status.Self.HostName != "self-host" {
		t.Errorf("Self = %+v, want ID self-id and HostName self-host", status.Self)
	}
	peer, ok := status.Peer["peer-id"]
	if !ok {
		t.Fatalf("Peer[peer-id] missing, got %+v", status.Peer)
	}
	if peer.HostName != "peer-host" || !peer.Online || !peer.Active {
		t.Errorf("Peer[peer-id] = %+v, want HostName peer-host, Online and Active", peer)
	}
	if peer.RxBytes != 123 || peer.TxBytes != 456 {
		t.Errorf("Peer[peer-id] bytes = (%d, %d), want (123, 456)", peer.RxBytes, peer.TxBytes)
	}
}

func TestGetLocalStatusContext_CommandFailure(t *testing.T) {
	useFakeStatusCommand(t, "fail")

	status, err := GetLocalStatusContext(context.Background())
	if err == nil {
		t.Fatalf("GetLocalStatusContext() error = nil, want non-nil (status = %+v)", status)
	}
	if status != nil {
		t.Errorf("GetLocalStatusContext() status = %+v, want nil on error", status)
	}
	if !strings.Contains(err.Error(), "failed to execute tailscale status") {
		t.Errorf("error = %v, want it to mention %q", err, "failed to execute tailscale status")
	}
	if strings.Contains(err.Error(), "timed out") {
		t.Errorf("error = %v, want a subprocess error, not a timeout error", err)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Errorf("error = %v, want it to wrap *exec.ExitError", err)
	}
}

func TestGetLocalStatusContext_CanceledContext(t *testing.T) {
	useFakeStatusCommand(t, "block")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	status, err := GetLocalStatusContext(ctx)
	if err == nil {
		t.Fatalf("GetLocalStatusContext() error = nil, want non-nil (status = %+v)", status)
	}
	if status != nil {
		t.Errorf("GetLocalStatusContext() status = %+v, want nil on error", status)
	}
	if !strings.Contains(err.Error(), "tailscale status timed out") {
		t.Errorf("error = %v, want it to mention %q", err, "tailscale status timed out")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want it to wrap context.Canceled", err)
	}
}

func TestGetLocalStatusContext_MalformedJSON(t *testing.T) {
	useFakeStatusCommand(t, "malformed")

	status, err := GetLocalStatusContext(context.Background())
	if err == nil {
		t.Fatalf("GetLocalStatusContext() error = nil, want non-nil (status = %+v)", status)
	}
	if status != nil {
		t.Errorf("GetLocalStatusContext() status = %+v, want nil on error", status)
	}
	if !strings.Contains(err.Error(), "failed to decode tailscale json") {
		t.Errorf("error = %v, want it to mention %q", err, "failed to decode tailscale json")
	}
	var syntaxErr *json.SyntaxError
	if !errors.As(err, &syntaxErr) {
		t.Errorf("error = %v, want it to wrap *json.SyntaxError", err)
	}
}

func TestGetLocalStatusContext_FullPayloadRoundTrip(t *testing.T) {
	useFakeStatusCommand(t, "full")

	status, err := GetLocalStatusContext(context.Background())
	if err != nil {
		t.Fatalf("GetLocalStatusContext() error = %v, want nil", err)
	}

	self := status.Self
	if self.ID != "self-id" || self.PublicKey != "nodekey:abc" || self.HostName != "self-host" || self.DNSName != "self.example.ts.net." || self.OS != "linux" {
		t.Errorf("Self scalar fields = %+v, want the full payload values", self)
	}
	if want := []string{"100.64.0.1", "fd7a:115c:a1e0::1"}; !equalStrings(self.TailscaleIPs, want) {
		t.Errorf("Self.TailscaleIPs = %v, want %v", self.TailscaleIPs, want)
	}
	if want := []string{"192.168.1.10:41641"}; !equalStrings(self.Addrs, want) {
		t.Errorf("Self.Addrs = %v, want %v", self.Addrs, want)
	}
	if want := []string{"tag:host"}; !equalStrings(self.Tags, want) {
		t.Errorf("Self.Tags = %v, want %v", self.Tags, want)
	}
	if !self.Online || !self.ExitNode {
		t.Errorf("Self booleans = (Online %t, ExitNode %t), want both true", self.Online, self.ExitNode)
	}

	peer, ok := status.Peer["peer-id"]
	if !ok {
		t.Fatalf("Peer[peer-id] missing, got %+v", status.Peer)
	}
	if peer.ID != "peer-id" || peer.HostName != "peer-host" || peer.DNSName != "peer.example.ts.net." || peer.OS != "linux" || peer.Relay != "fra" {
		t.Errorf("Peer scalar fields = %+v, want the full payload values", peer)
	}
	if want := []string{"100.64.0.2"}; !equalStrings(peer.TailscaleIPs, want) {
		t.Errorf("Peer.TailscaleIPs = %v, want %v", peer.TailscaleIPs, want)
	}
	if want := []string{"192.168.1.11:41641"}; !equalStrings(peer.Addrs, want) {
		t.Errorf("Peer.Addrs = %v, want %v", peer.Addrs, want)
	}
	if want := []string{"tag:worker"}; !equalStrings(peer.Tags, want) {
		t.Errorf("Peer.Tags = %v, want %v", peer.Tags, want)
	}
	if !peer.Online || !peer.Active {
		t.Errorf("Peer booleans = (Online %t, Active %t), want both true", peer.Online, peer.Active)
	}
	if peer.RxBytes != 123 || peer.TxBytes != 456 {
		t.Errorf("Peer bytes = (%d, %d), want (123, 456)", peer.RxBytes, peer.TxBytes)
	}
}

func TestGetLocalStatusContext_EmptyObject(t *testing.T) {
	useFakeStatusCommand(t, "empty")

	status, err := GetLocalStatusContext(context.Background())
	if err != nil {
		t.Fatalf("GetLocalStatusContext() error = %v, want nil", err)
	}
	if status == nil {
		t.Fatal("GetLocalStatusContext() status = nil, want non-nil for valid JSON")
	}
	if status.BackendState != "" || status.Self.ID != "" || status.Self.Online || status.Self.ExitNode || status.Peer != nil {
		t.Errorf("status = %+v, want zero values for an empty object", status)
	}
}

// TestStatusCommand_Default covers the production statusCommand closure, which
// the other tests replace with fakes. It only builds the command, so it works
// on a host without the tailscale binary installed.
func TestStatusCommand_Default(t *testing.T) {
	original := statusCommand
	t.Cleanup(func() { statusCommand = original })

	cmd := statusCommand(context.Background())
	if cmd == nil {
		t.Fatal("statusCommand() = nil, want an exec.Cmd")
	}
	want := []string{"tailscale", "status", "--json"}
	if !equalStrings(cmd.Args, want) {
		t.Errorf("statusCommand() args = %v, want %v", cmd.Args, want)
	}
}

func equalStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestGetLocalStatusContext_Timeout(t *testing.T) {
	useFakeStatusCommand(t, "block")

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	status, err := GetLocalStatusContext(ctx)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatalf("GetLocalStatusContext() error = nil, want timeout error (status = %+v)", status)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want it to wrap context.DeadlineExceeded", err)
	}
	if elapsed >= time.Second {
		t.Errorf("GetLocalStatusContext() took %v, want well under a second", elapsed)
	}
}

func TestGetLocalStatus_UsesTimeout(t *testing.T) {
	// GetLocalStatus must delegate through the injectable command and return
	// promptly for a fast fake.
	useFakeStatusCommand(t, "success")

	status, err := GetLocalStatus()
	if err != nil {
		t.Fatalf("GetLocalStatus() error = %v, want nil", err)
	}
	if status.BackendState != "Running" {
		t.Errorf("BackendState = %q, want %q", status.BackendState, "Running")
	}
}

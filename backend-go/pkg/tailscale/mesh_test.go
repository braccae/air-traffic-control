package tailscale

import (
	"context"
	"errors"
	"os"
	"os/exec"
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
}

func TestGetLocalStatusContext_MalformedJSON(t *testing.T) {
	useFakeStatusCommand(t, "malformed")

	status, err := GetLocalStatusContext(context.Background())
	if err == nil {
		t.Fatalf("GetLocalStatusContext() error = nil, want non-nil (status = %+v)", status)
	}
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

package cloudflaremesh

import (
	"errors"
	"testing"
)

func TestParseWarpCLIOutput(t *testing.T) {
	cases := []struct {
		name      string
		out       string
		installed bool
		connected bool
		status    string
		version   string
		errText   bool
	}{
		{
			name:      "connected",
			out:       "Status update: Connected\nwarp-cli 2026.9.1.0\n",
			installed: true,
			connected: true,
			status:    "Connected",
			version:   "2026.9.1.0",
		},
		{
			name:      "disconnected",
			out:       "Status update: Disconnected\nwarp-cli 2026.9.1.0\n",
			installed: true,
			status:    "Disconnected",
			version:   "2026.9.1.0",
		},
		{
			name:      "connecting is not connected",
			out:       "Status update: Connecting\n",
			installed: true,
			status:    "Connecting",
		},
		{
			name:      "legacy status line",
			out:       "Status: Connected\n",
			installed: true,
			connected: true,
			status:    "Connected",
		},
		{
			name:      "status is case insensitive",
			out:       "status update: connected\n",
			installed: true,
			connected: true,
			status:    "connected",
		},
		{
			name:    "version only is not an active client",
			out:     "warp-cli 2025.1.0.0\n",
			version: "2025.1.0.0",
			errText: true,
		},
		{
			name:    "daemon failure in the status line",
			out:     "Status update: Unable to connect to CloudflareWARP daemon.\n",
			errText: true,
		},
		{
			name:    "missing binary",
			out:     "warp-cli: command not found",
			errText: true,
		},
		{
			name:    "daemon unreachable",
			out:     "Unable to connect to CloudflareWARP daemon. Please try again later.",
			errText: true,
		},
		{
			name: "empty output",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseWarpCLIOutput(tc.out)
			if got.Installed != tc.installed {
				t.Fatalf("Installed = %v, want %v (raw %q)", got.Installed, tc.installed, got.Raw)
			}
			if got.Connected != tc.connected {
				t.Fatalf("Connected = %v, want %v", got.Connected, tc.connected)
			}
			if got.Status != tc.status {
				t.Fatalf("Status = %q, want %q", got.Status, tc.status)
			}
			if got.Version != tc.version {
				t.Fatalf("Version = %q, want %q", got.Version, tc.version)
			}
			if tc.errText && got.Error == "" {
				t.Fatalf("Error is empty, want the real output")
			}
			if !tc.errText && got.Error != "" {
				t.Fatalf("Error = %q, want empty", got.Error)
			}
		})
	}
}

func TestWarpStatusFromCommandResultForcesDisconnectedOnError(t *testing.T) {
	got := warpStatusFromCommandResult("Status update: Connected\nwarp-cli 2026.9.1.0\n", errors.New("ssh command execution failed"))
	if got.Connected {
		t.Fatalf("Connected must be false when the command failed")
	}
	if got.Error == "" {
		t.Fatalf("Error must carry the real failure")
	}
	if !got.Installed {
		t.Fatalf("Installed should stay true when the client answered")
	}
}

func TestWarpStatusFromCommandResultKeepsClientError(t *testing.T) {
	got := warpStatusFromCommandResult("warp-cli: command not found", errors.New("exit status 127"))
	if got.Installed {
		t.Fatalf("Installed = true for a missing binary")
	}
	if got.Error == "" || got.Error == "exit status 127" {
		t.Fatalf("Error = %q, want the client output preserved", got.Error)
	}
}

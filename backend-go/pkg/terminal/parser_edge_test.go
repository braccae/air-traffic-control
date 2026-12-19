package terminal_test

import (
	"encoding/json"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/nodeapi"
	"air-traffic-control/backend/pkg/terminal"
)

// TestParseTerminalCommandEdgeInputs covers malformed, empty and truncated
// command lines and node payloads that the happy-path table does not reach.
func TestParseTerminalCommandEdgeInputs(t *testing.T) {
	emptyFields := nodeapi.NewObject()
	emptyFields.SetString("name", "")
	emptyFields.SetString("uptime", "")
	emptyFields.SetString("tailscaleIp", "")
	emptyFields.SetString("tailscaleHost", "")
	if err := emptyFields.SetJSON("specs", map[string]any{"cpu": ""}); err != nil {
		t.Fatalf("SetJSON specs: %v", err)
	}

	stringSpecs := nodeapi.NewObject()
	stringSpecs.Set("specs", json.RawMessage(`"just-a-string"`))

	cases := []struct {
		name     string
		cmd      string
		node     *nodeapi.Object
		wantCode int
		contains []string
	}{
		{name: "empty", cmd: "", wantCode: 0},
		{name: "whitespace only", cmd: " \n\t  ", wantCode: 0},
		{name: "uppercase binary", cmd: "HELP", wantCode: 0, contains: []string{"Supported commands:"}},
		{name: "padded uname", cmd: "  uname   -a  ", wantCode: 0, contains: []string{"Linux dev-pc "}},
		{name: "tailscale status with trailing args", cmd: "tailscale status --json", wantCode: 0, contains: []string{"Tailscale SSH"}},
		{name: "podman pod truncated", cmd: "podman pod", wantCode: 1, contains: []string{"Usage: podman"}},
		{name: "podman ps with flags", cmd: "podman ps --all", wantCode: 0, contains: []string{"CONTAINER ID"}},
		{name: "restic truncated", cmd: "restic", wantCode: 1, contains: []string{"Usage: restic"}},
		{name: "glances with flag", cmd: "glances --help", wantCode: 0, contains: []string{"GLANCES v3.4.0.5"}},
		{
			name:     "empty node fields keep defaults",
			cmd:      "glances",
			node:     emptyFields,
			wantCode: 0,
			contains: []string{"CPU: AMD Ryzen 5 5600X"},
		},
		{
			name:     "specs that are not an object",
			cmd:      "glances",
			node:     stringSpecs,
			wantCode: 0,
			contains: []string{"CPU: AMD Ryzen 5 5600X"},
		},
		{
			name:     "uppercase unknown binary is lowercased",
			cmd:      "FROBNICATE --now",
			wantCode: 127,
			contains: []string{"frobnicate: command not found"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, code := terminal.ParseTerminalCommand(tc.cmd, tc.node)
			if code != tc.wantCode {
				t.Fatalf("ParseTerminalCommand(%q) code = %d, want %d", tc.cmd, code, tc.wantCode)
			}
			for _, want := range tc.contains {
				if !strings.Contains(out, want) {
					t.Errorf("ParseTerminalCommand(%q) output %q does not contain %q", tc.cmd, out, want)
				}
			}
		})
	}
}

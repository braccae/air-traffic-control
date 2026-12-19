package terminal_test

import (
	"encoding/json"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/nodeapi"
	"air-traffic-control/backend/pkg/terminal"
)

// parseNode builds a node carrying every field ParseTerminalCommand reads.
func parseNode(t *testing.T) *nodeapi.Object {
	t.Helper()
	node := nodeapi.NewObject()
	node.SetString("name", "cold-war")
	node.SetString("uptime", "3d 4h")
	node.SetString("tailscaleIp", "100.64.0.9")
	node.SetString("tailscaleHost", "cold-war.example.ts.net")
	if err := node.SetJSON("specs", map[string]any{"cpu": "AMD EPYC 7002"}); err != nil {
		t.Fatalf("SetJSON specs: %v", err)
	}
	return node
}

func TestParseTerminalCommand(t *testing.T) {
	node := parseNode(t)

	cases := []struct {
		name     string
		cmd      string
		node     *nodeapi.Object
		wantCode int
		contains []string
	}{
		{name: "empty", cmd: "   ", wantCode: 0, contains: nil},
		{name: "help", cmd: "help", wantCode: 0, contains: []string{"Supported commands:", "cockpit-bridge"}},
		{
			name:     "uname sanitizes node name",
			cmd:      "uname -a",
			node:     nodeWithName(t, "dev@pc! 01"),
			wantCode: 0,
			contains: []string{"Linux devpc01 ", "x86_64 GNU/Linux"},
		},
		{
			name:     "uname without node",
			cmd:      "uname -a",
			wantCode: 0,
			contains: []string{"Linux dev-pc "},
		},
		{
			name:     "uptime uses node uptime",
			cmd:      "uptime",
			node:     node,
			wantCode: 0,
			contains: []string{"up 3d 4h", "load average"},
		},
		{name: "uptime without node", cmd: "uptime", wantCode: 0, contains: []string{"up 1d 22h"}},
		{
			name:     "tailscale status uses node addresses",
			cmd:      "tailscale status",
			node:     node,
			wantCode: 0,
			contains: []string{"100.64.0.9  cold-war.example.ts.net", "Tailscale SSH"},
		},
		{name: "tailscale without subcommand", cmd: "tailscale", wantCode: 1, contains: []string{"Usage: tailscale"}},
		{name: "podman ps", cmd: "podman ps", wantCode: 0, contains: []string{"CONTAINER ID", "jellyfin-media-server"}},
		{name: "podman pod ps", cmd: "podman pod ps", wantCode: 0, contains: []string{"POD ID", "media-stack"}},
		{name: "podman probe", cmd: "podman probe", wantCode: 0, contains: []string{"ROOTLESS PODMAN USER PROBE", "restic-svc"}},
		{name: "podman usage", cmd: "podman logs", wantCode: 1, contains: []string{"Usage: podman"}},
		{name: "cockpit-bridge", cmd: "cockpit-bridge", wantCode: 0, contains: []string{"version 312.1", "Ready for multiplexed"}},
		{name: "restic snapshots", cmd: "restic snapshots", wantCode: 0, contains: []string{"snapshots (100% deduplicated", "the-freezer"}},
		{name: "restic usage", cmd: "restic check", wantCode: 1, contains: []string{"Usage: restic"}},
		{
			name:     "glances uses specs cpu",
			cmd:      "glances",
			node:     node,
			wantCode: 0,
			contains: []string{"CPU: AMD EPYC 7002", "ZFS POOL tank0"},
		},
		{
			name:     "glances falls back when specs are unparsable",
			cmd:      "glances",
			node:     nodeWithRawSpecs(t, json.RawMessage("not-json")),
			wantCode: 0,
			contains: []string{"CPU: AMD Ryzen 5 5600X"},
		},
		{
			name:     "glances falls back without specs",
			cmd:      "glances",
			node:     nodeapi.NewObject(),
			wantCode: 0,
			contains: []string{"CPU: AMD Ryzen 5 5600X"},
		},
		{name: "unknown binary", cmd: "frobnicate --now", wantCode: 127, contains: []string{"frobnicate: command not found"}},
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

func nodeWithName(t *testing.T, name string) *nodeapi.Object {
	t.Helper()
	node := nodeapi.NewObject()
	node.SetString("name", name)
	return node
}

func nodeWithRawSpecs(t *testing.T, raw json.RawMessage) *nodeapi.Object {
	t.Helper()
	node := nodeapi.NewObject()
	node.Set("specs", raw)
	return node
}

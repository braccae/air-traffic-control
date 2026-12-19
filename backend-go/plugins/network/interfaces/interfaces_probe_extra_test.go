package interfaces_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/network/interfaces"
)

// stubRunner is an in-process scripted runner: these tests never touch a real
// host and never open a network connection.
type stubRunner func(ctx context.Context, cmd string) (string, error)

func (s stubRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	return s(ctx, cmd)
}

func TestInterfacesPlugin_ProbeMissingIPTool(t *testing.T) {
	p := interfaces.New()
	ctx := context.Background()
	facts := plugin.HostFacts{OSFamily: "linux"}

	cases := []struct {
		name string
		run  stubRunner
	}{
		{
			name: "command returns error",
			run: func(context.Context, string) (string, error) {
				return "", errors.New("exec: \"ip\": executable file not found in $PATH")
			},
		},
		{
			name: "command returns empty output",
			run: func(context.Context, string) (string, error) {
				return "   \n", nil
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			det, err := p.Probe(ctx, tc.run, facts)
			if err != nil {
				t.Fatalf("Probe returned error: %v", err)
			}
			if det.Detected {
				t.Errorf("Detected = true, want false: %+v", det)
			}
			if det.Status != "UNAVAILABLE" {
				t.Errorf("Status = %q, want UNAVAILABLE", det.Status)
			}
			if det.Error != "ip command not found" {
				t.Errorf("Error = %q, want %q", det.Error, "ip command not found")
			}
		})
	}
}

func TestInterfacesPlugin_ProbeLinkCountFallbacks(t *testing.T) {
	p := interfaces.New()
	ctx := context.Background()
	facts := plugin.HostFacts{OSFamily: "linux"}

	cases := []struct {
		name    string
		linkOut string
		linkErr error
		want    string
	}{
		{name: "valid link list", linkOut: `[{"ifname":"lo"},{"ifname":"eth0"},{"ifname":"wg0"}]`, want: "3 interface(s)"},
		{name: "empty link list", linkOut: "", want: "0 interface(s)"},
		{name: "malformed link json", linkOut: "not-json", want: "0 interface(s)"},
		{name: "link command error", linkErr: errors.New("ip link failed"), want: "0 interface(s)"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := stubRunner(func(_ context.Context, cmd string) (string, error) {
				if strings.Contains(cmd, "command -v ip") {
					return "/usr/sbin/ip\n", nil
				}
				return tc.linkOut, tc.linkErr
			})

			det, err := p.Probe(ctx, runner, facts)
			if err != nil {
				t.Fatalf("Probe returned error: %v", err)
			}
			if !det.Detected {
				t.Errorf("Detected = false, want true: %+v", det)
			}
			if det.Status != tc.want {
				t.Errorf("Status = %q, want %q", det.Status, tc.want)
			}
			if det.Details != "iproute2 tools active" {
				t.Errorf("Details = %q, want %q", det.Details, "iproute2 tools active")
			}
		})
	}
}

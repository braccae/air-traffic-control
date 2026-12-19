package podman

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/types"
)

// runnerRule is one ordered fake response. The first rule whose match string is
// contained in the command wins; unmatched commands succeed with empty output.
type runnerRule struct {
	match string
	out   string
	err   error
}

type scriptedRunner struct {
	rules []runnerRule
	calls []string
}

func (r *scriptedRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	r.calls = append(r.calls, cmd)
	for _, rule := range r.rules {
		if strings.Contains(cmd, rule.match) {
			return rule.out, rule.err
		}
	}
	return "", nil
}

const containersSocketMatch = `--unix-socket /run/podman/podman.sock "http://d/v4.0.0/libpod/containers/json?all=true"`

func TestProbeNilRunnerReportsOffline(t *testing.T) {
	det, err := New().Probe(context.Background(), nil, plugin.HostFacts{})
	if err != nil {
		t.Fatalf("Probe returned error: %v", err)
	}
	if det.Detected || det.Status != "OFFLINE" || !strings.Contains(det.Error, "runner is nil") {
		t.Errorf("unexpected detection for nil runner: %+v", det)
	}
}

func TestProbeMissingPodmanBinary(t *testing.T) {
	cases := map[string]*scriptedRunner{
		"command fails": {rules: []runnerRule{{match: "command -v podman", err: errors.New("exit status 1")}}},
		"empty output":  {rules: []runnerRule{{match: "command -v podman", out: "  \n"}}},
	}
	for name, runner := range cases {
		t.Run(name, func(t *testing.T) {
			det, err := New().Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
			if err != nil {
				t.Fatalf("Probe returned error: %v", err)
			}
			if det.Detected || det.Status != "UNAVAILABLE" || !strings.Contains(det.Error, "podman command not found") {
				t.Errorf("unexpected detection: %+v", det)
			}
		})
	}
}

func TestProbeCountsCLIContainers(t *testing.T) {
	cases := []struct {
		name  string
		psOut string
		want  string
	}{
		{"two containers", "c1\nc2\n", "2 container(s)"},
		{"no containers", "", "0 container(s)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &scriptedRunner{rules: []runnerRule{
				{match: "command -v podman", out: "podman"},
				{match: "podman ps -q", out: tc.psOut},
			}}
			det, err := New().Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
			if err != nil {
				t.Fatalf("Probe returned error: %v", err)
			}
			if !det.Detected || det.Status != tc.want {
				t.Errorf("unexpected detection: %+v (want status %q)", det, tc.want)
			}
		})
	}
}

func TestProbeCountsContainersFromSocketJSON(t *testing.T) {
	runner := &scriptedRunner{rules: []runnerRule{
		{match: containersSocketMatch, out: `[{"Id":"abc","Names":["caddy"],"Image":"caddy:latest","State":"running","Status":"Up","IsInfra":false}]`},
		{match: "command -v podman", out: "podman"},
	}}
	det, err := New().Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe returned error: %v", err)
	}
	if !det.Detected || det.Status != "1 container(s)" {
		t.Errorf("unexpected detection: %+v", det)
	}
}

func TestProbeSocketJSONListingErrorStillDetectsEngine(t *testing.T) {
	runner := &scriptedRunner{rules: []runnerRule{
		// The manager's rootful CLI listing fails, while the probe's own
		// socket query returns JSON that needs the manager to parse it.
		{match: "podman ps --all --format json", err: errors.New("daemon unavailable")},
		{match: containersSocketMatch, out: "["},
		{match: "ps -eo uid", err: errors.New("process table unavailable")},
		{match: "command -v podman", out: "podman"},
	}}
	det, err := New().Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe returned error: %v", err)
	}
	if !det.Detected || det.Status != "0 container(s)" {
		t.Errorf("unexpected detection: %+v", det)
	}
}

func TestReadRejectsNilRunner(t *testing.T) {
	raw, err := New().Read(context.Background(), nil, plugin.HostFacts{})
	if err == nil || !strings.Contains(err.Error(), "runner is nil") {
		t.Fatalf("expected runner is nil error, got %v (raw %v)", err, raw)
	}
}

func TestReadReturnsEmptyPayloadWhenListingFails(t *testing.T) {
	runner := &scriptedRunner{rules: []runnerRule{
		{match: "podman ps --all --format json", err: errors.New("daemon unavailable")},
		{match: "ps -eo uid", err: errors.New("process table unavailable")},
	}}
	raw, err := New().Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read returned error: %v", err)
	}
	data, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any, got %T", raw)
	}
	if containers, _ := data["containers"].([]types.PodmanContainer); len(containers) != 0 {
		t.Errorf("expected no containers on listing failure, got %v", containers)
	}
	for _, key := range []string{"rootContainers", "pods", "rootPods", "probedUsers"} {
		if _, ok := data[key]; !ok {
			t.Errorf("expected key %q in Read output", key)
		}
	}
}

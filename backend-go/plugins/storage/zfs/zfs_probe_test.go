package zfs_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/storage/zfs"
)

// probeRunner is a scripted, offline plugin.Runner used to exercise probe
// branches deterministically. Rules are evaluated in order.
type probeRunner struct {
	rules []probeRule
}

type probeRule struct {
	match string
	out   string
	err   error
}

func (r *probeRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	for _, rule := range r.rules {
		if strings.Contains(cmd, rule.match) {
			return rule.out, rule.err
		}
	}
	return "", nil
}

func newZFSPlugin(t *testing.T) *zfs.Plugin {
	t.Helper()
	p, ok := plugin.Get(zfs.PluginID)
	if !ok {
		t.Fatalf("%s plugin not registered", zfs.PluginID)
	}
	return p.(*zfs.Plugin)
}

func TestZFSPlugin_ProbeNilRunner(t *testing.T) {
	p := newZFSPlugin(t)

	det, err := p.Probe(context.Background(), nil, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("probe returned error: %v", err)
	}
	if det.Detected {
		t.Error("expected detected=false for nil runner")
	}
	if det.Status != "OFFLINE" || det.Error != "runner is nil" {
		t.Errorf("unexpected detection for nil runner: %+v", det)
	}
}

func TestZFSPlugin_ProbeBinaryProbeError(t *testing.T) {
	p := newZFSPlugin(t)

	runner := &probeRunner{rules: []probeRule{
		{match: "command -v zfs", err: errors.New("ssh: connection refused")},
	}}
	det, err := p.Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("probe returned error: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" {
		t.Errorf("expected UNAVAILABLE on command error, got %+v", det)
	}
	if det.Error != "zfs or zpool command not found" {
		t.Errorf("unexpected error string: %q", det.Error)
	}
}

func TestZFSPlugin_ProbeBinaryProbeEmptyOutput(t *testing.T) {
	p := newZFSPlugin(t)

	runner := &probeRunner{rules: []probeRule{
		{match: "command -v zfs", out: "  \n\t"},
	}}
	det, err := p.Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("probe returned error: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" {
		t.Errorf("expected UNAVAILABLE on empty output, got %+v", det)
	}
}

func TestZFSPlugin_ProbePoolListError(t *testing.T) {
	p := newZFSPlugin(t)

	runner := &probeRunner{rules: []probeRule{
		{match: "command -v zfs", out: "/usr/sbin/zfs\n/usr/sbin/zpool"},
		{match: "zpool list", err: errors.New("cannot open /dev/zfs")},
	}}
	det, err := p.Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("probe returned error: %v", err)
	}
	if det.Detected || det.Status != "NO_POOLS" {
		t.Errorf("expected NO_POOLS when zpool list fails, got %+v", det)
	}
	if det.Details == "" {
		t.Error("expected details explaining binaries present but no pools")
	}
}

func TestZFSPlugin_ProbePoolListEmpty(t *testing.T) {
	p := newZFSPlugin(t)

	runner := &probeRunner{rules: []probeRule{
		{match: "command -v zfs", out: "/usr/sbin/zfs\n/usr/sbin/zpool"},
		{match: "zpool list", out: "\n"},
	}}
	det, err := p.Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("probe returned error: %v", err)
	}
	if det.Detected || det.Status != "NO_POOLS" {
		t.Errorf("expected NO_POOLS on empty zpool list, got %+v", det)
	}
}

func TestZFSPlugin_ProbePoolDetails(t *testing.T) {
	p := newZFSPlugin(t)

	cases := []struct {
		name       string
		pools      string
		wantStatus string
		wantDetail string
	}{
		{"single pool", "tank\n", "1 pool(s)", "Pools: tank"},
		{"multiple pools", "tank\nrpool\nbackup\n", "3 pool(s)", "Pools: tank, rpool, backup"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &probeRunner{rules: []probeRule{
				{match: "command -v zfs", out: "/usr/sbin/zfs\n/usr/sbin/zpool"},
				{match: "zpool list", out: tc.pools},
			}}
			det, err := p.Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
			if err != nil {
				t.Fatalf("probe returned error: %v", err)
			}
			if !det.Detected || det.Status != tc.wantStatus {
				t.Errorf("unexpected detection: %+v", det)
			}
			if det.Details != tc.wantDetail {
				t.Errorf("details = %q, want %q", det.Details, tc.wantDetail)
			}
		})
	}
}

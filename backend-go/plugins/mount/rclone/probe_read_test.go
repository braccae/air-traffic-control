package rclone_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// scriptedRunner is an ordered, in-process plugin.Runner used to exercise
// probe/read branches deterministically. The first rule whose match substring
// occurs in the command wins; unmatched commands succeed with empty output.
// Nothing is ever executed on a host and no rclone binary is required.
type scriptedRunner struct {
	rules []runnerRule
}

type runnerRule struct {
	match string
	out   string
	err   error
}

func (r *scriptedRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	for _, rule := range r.rules {
		if strings.Contains(cmd, rule.match) {
			return rule.out, rule.err
		}
	}
	return "", nil
}

func registeredRclone(t *testing.T) plugin.Plugin {
	t.Helper()
	p, ok := plugin.Get("mount/rclone")
	if !ok {
		t.Fatal("mount/rclone plugin not registered")
	}
	return p
}

func TestRcloneProbe_NilRunner(t *testing.T) {
	det, err := registeredRclone(t).Probe(context.Background(), nil, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("probe returned error: %v", err)
	}
	if det.Detected || det.Status != "OFFLINE" || det.Error != "runner is nil" {
		t.Errorf("unexpected detection for nil runner: %+v", det)
	}
}

func TestRcloneProbe_BinaryAbsent(t *testing.T) {
	tests := []struct {
		name   string
		runner *scriptedRunner
	}{
		{name: "empty output", runner: &scriptedRunner{}},
		{name: "whitespace output", runner: &scriptedRunner{rules: []runnerRule{
			{match: "command -v rclone", out: "  \n"},
		}}},
		{name: "command error", runner: &scriptedRunner{rules: []runnerRule{
			{match: "command -v rclone", err: errors.New("rclone: not found")},
		}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			det, err := registeredRclone(t).Probe(context.Background(), tt.runner, plugin.HostFacts{OSFamily: "linux"})
			if err != nil {
				t.Fatalf("probe returned error: %v", err)
			}
			if det.Detected || det.Status != "UNAVAILABLE" || det.Error != "rclone binary not found" {
				t.Errorf("unexpected detection: %+v", det)
			}
		})
	}
}

func TestRcloneProbe_MountCountBranches(t *testing.T) {
	tests := []struct {
		name       string
		mountOut   string
		mountErr   error
		wantStatus string
	}{
		{name: "mount probe error", mountErr: errors.New("mount failed"), wantStatus: "ONLINE"},
		{name: "zero mounts", mountOut: "0\n", wantStatus: "ONLINE"},
		{name: "blank count", mountOut: " \n", wantStatus: "ONLINE"},
		{name: "non numeric count", mountOut: "n/a\n", wantStatus: "ONLINE"},
		{name: "two mounts", mountOut: "2\n", wantStatus: "2 mount(s)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := &scriptedRunner{rules: []runnerRule{
				{match: "command -v rclone", out: "/usr/bin/rclone\n"},
				{match: "grep -c 'fuse.rclone'", out: tt.mountOut, err: tt.mountErr},
			}}
			det, err := registeredRclone(t).Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
			if err != nil {
				t.Fatalf("probe returned error: %v", err)
			}
			if !det.Detected || det.Status != tt.wantStatus {
				t.Errorf("unexpected detection: %+v", det)
			}
			if det.Details != "rclone at /usr/bin/rclone" {
				t.Errorf("unexpected details: %q", det.Details)
			}
		})
	}
}

func TestRcloneRead_NilRunner(t *testing.T) {
	reader, ok := registeredRclone(t).(plugin.Reader)
	if !ok {
		t.Fatal("mount/rclone does not implement plugin.Reader")
	}
	if _, err := reader.Read(context.Background(), nil, plugin.HostFacts{}); err == nil {
		t.Fatal("expected error for nil runner")
	}
}

func TestRcloneRead_FailingCommandsYieldEmptyCollections(t *testing.T) {
	reader := registeredRclone(t).(plugin.Reader)
	runner := &scriptedRunner{rules: []runnerRule{
		{match: "rclone listremotes", err: errors.New("rclone missing")},
		{match: "grep 'fuse.rclone'", err: errors.New("mount missing")},
	}}
	data, err := reader.Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("read returned error: %v", err)
	}
	m := data.(map[string]any)
	if got := m["remotes"].([]string); len(got) != 0 {
		t.Errorf("expected no remotes, got %v", got)
	}
	if got := m["mounts"].([]string); len(got) != 0 {
		t.Errorf("expected no mounts, got %v", got)
	}
}

func TestRcloneRead_TrimsAndNormalizesLines(t *testing.T) {
	reader := registeredRclone(t).(plugin.Reader)
	runner := &scriptedRunner{rules: []runnerRule{
		{match: "rclone listremotes", out: "  hetzner:  \n\nbackup:\n"},
		{match: "grep 'fuse.rclone'", out: "  /dev/fuse on /mnt/a type fuse.rclone  \n\n"},
	}}
	data, err := reader.Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("read returned error: %v", err)
	}
	m := data.(map[string]any)
	remotes := m["remotes"].([]string)
	if len(remotes) != 2 || remotes[0] != "hetzner" || remotes[1] != "backup" {
		t.Errorf("unexpected remotes: %v", remotes)
	}
	mounts := m["mounts"].([]string)
	if len(mounts) != 1 || mounts[0] != "/dev/fuse on /mnt/a type fuse.rclone" {
		t.Errorf("unexpected mounts: %v", mounts)
	}
}

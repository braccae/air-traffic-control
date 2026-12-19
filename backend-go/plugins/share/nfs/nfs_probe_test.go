package nfs_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

type runnerReply struct {
	contains string
	output   string
	err      error
}

// scriptedRunner replies to the first matching command fragment in order and
// records every command it receives.
type scriptedRunner struct {
	replies []runnerReply
	cmds    []string
}

func (s *scriptedRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	s.cmds = append(s.cmds, cmd)
	for _, r := range s.replies {
		if strings.Contains(cmd, r.contains) {
			return r.output, r.err
		}
	}
	return "", nil
}

func TestProbe_IgnoresExportOutputWhenCommandFails(t *testing.T) {
	runner := &scriptedRunner{replies: []runnerReply{
		{contains: "cat /var/lib/nfs/etab", output: "/export/data *(rw,sync)", err: errors.New("cat: permission denied")},
		{contains: "systemctl is-active nfs-server", output: "active"},
	}}

	det, err := registeredPlugin(t).Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe() error = %v", err)
	}
	if !det.Detected || det.Status != "ONLINE" {
		t.Errorf("Probe() = %+v, want ONLINE from the service check despite export output on error", det)
	}
}

func TestProbe_CommentOnlyExportsFallThroughToService(t *testing.T) {
	runner := &scriptedRunner{replies: []runnerReply{
		{contains: "cat /var/lib/nfs/etab", output: "# /export/data *(rw,sync)\n\n   \n# another comment"},
		{contains: "systemctl is-active nfs-server", output: "active\n"},
	}}

	det, err := registeredPlugin(t).Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe() error = %v", err)
	}
	if !det.Detected || det.Status != "ONLINE" {
		t.Errorf("Probe() = %+v, want ONLINE when exports contain only comments", det)
	}
}

func TestProbe_CountsOnlyNonCommentExportLines(t *testing.T) {
	runner := &scriptedRunner{replies: []runnerReply{
		{contains: "cat /var/lib/nfs/etab", output: "  # comment\n/export/a *(rw)\n\n /export/b 10.0.0.0/8(ro)\n"},
	}}

	det, err := registeredPlugin(t).Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe() error = %v", err)
	}
	if !det.Detected || det.Status != "2 export(s)" {
		t.Errorf("Probe() = %+v, want 2 export(s) ignoring comments and blank lines", det)
	}
}

func TestProbe_UnavailableWhenServiceInactiveOrCheckFails(t *testing.T) {
	cases := map[string]runnerReply{
		"inactive":  {contains: "systemctl is-active nfs-server", output: "inactive"},
		"cmd error": {contains: "systemctl is-active nfs-server", err: errors.New("systemctl: command not found")},
	}
	for name, reply := range cases {
		t.Run(name, func(t *testing.T) {
			runner := &scriptedRunner{replies: []runnerReply{
				{contains: "cat /var/lib/nfs/etab", output: ""},
				reply,
			}}

			det, err := registeredPlugin(t).Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
			if err != nil {
				t.Fatalf("Probe() error = %v", err)
			}
			if det.Detected || det.Status != "UNAVAILABLE" {
				t.Errorf("Probe() = %+v, want UNAVAILABLE", det)
			}
			if det.Error == "" {
				t.Error("Probe() Error is empty, want a diagnostic message")
			}
		})
	}
}

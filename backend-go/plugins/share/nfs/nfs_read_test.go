package nfs_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

type stubRunner struct {
	output string
	err    error
	cmd    string
}

func (s *stubRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	s.cmd = cmd
	return s.output, s.err
}

func TestRead_SurfacesRunnerError(t *testing.T) {
	runner := &stubRunner{err: errors.New("ssh: connect to host node1 port 22: connection refused")}

	data, err := registeredPlugin(t).Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err == nil {
		t.Fatal("Read() error = nil, want the runner failure")
	}
	if !strings.Contains(err.Error(), "connection refused") {
		t.Errorf("Read() error = %v, want it to wrap the runner failure", err)
	}
	if data != nil {
		t.Errorf("Read() data = %+v, want nil when the runner fails", data)
	}
}

func TestRead_TrimsOutputAndQueriesExportSources(t *testing.T) {
	runner := &stubRunner{output: "\n  /export/media *(rw,sync)  \n"}

	data, err := registeredPlugin(t).Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	m, ok := data.(map[string]any)
	if !ok {
		t.Fatalf("Read() data has type %T, want map[string]any", data)
	}
	if got, want := m["nfs"], "/export/media *(rw,sync)"; got != want {
		t.Errorf("nfs payload = %q, want trimmed %q", got, want)
	}
	for _, source := range []string{"/var/lib/nfs/etab", "/etc/exports"} {
		if !strings.Contains(runner.cmd, source) {
			t.Errorf("Read() command %q does not query %s", runner.cmd, source)
		}
	}
}

func TestRead_EmptyOutputYieldsEmptyPayload(t *testing.T) {
	data, err := registeredPlugin(t).Read(context.Background(), &stubRunner{output: " \n\t"}, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	if got := data.(map[string]any)["nfs"]; got != "" {
		t.Errorf("nfs payload = %q, want empty string for blank output", got)
	}
}

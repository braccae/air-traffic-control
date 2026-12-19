package lxc_test

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/vm/lxc"
)

// TestLXCPlugin_ContainerStateMapping exercises every normalizeState arm through
// the public Read path (normalizeState itself is unexported).
func TestLXCPlugin_ContainerStateMapping(t *testing.T) {
	p, ok := plugin.Get("vm/lxc")
	if !ok {
		t.Fatalf("vm/lxc not registered")
	}
	reader := p.(plugin.Reader)

	list := " Id   Name      State\n" +
		"----------------------------\n" +
		" 1    run-01    running\n" +
		" -    stop-01   shut off\n" +
		" 2    pause-01  paused\n" +
		" 3    susp-01   suspended\n" +
		" 4    crash-01  crashed\n" +
		" 5    odd-01    shutting down\n"

	r := scriptedRunner{run: func(_ context.Context, cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "command -v virsh"):
			return "/usr/bin/virsh", nil
		case strings.Contains(cmd, "list --all"):
			return list, nil
		default:
			return "", nil
		}
	}}

	data, err := reader.Read(context.Background(), r, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read returned error: %v", err)
	}
	res := data.(lxc.ReadResult)

	want := map[string]string{
		"run-01":   "RUNNING",
		"stop-01":  "STOPPED",
		"pause-01": "SUSPENDED",
		"susp-01":  "SUSPENDED",
		"crash-01": "CRASHED",
		"odd-01":   "UNKNOWN",
	}
	if len(res.Containers) != len(want) {
		t.Fatalf("expected %d containers, got %d: %+v", len(want), len(res.Containers), res.Containers)
	}
	for _, c := range res.Containers {
		wantStatus, known := want[c.Name]
		if !known {
			t.Errorf("unexpected container %q", c.Name)
			continue
		}
		if c.Status != wantStatus {
			t.Errorf("%s: Status = %q, want %q", c.Name, c.Status, wantStatus)
		}
	}
}

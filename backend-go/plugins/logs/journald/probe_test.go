package journald_test

import (
	"context"
	"errors"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestJournaldProbe_RunnerErrorIsUnavailable(t *testing.T) {
	p := journaldPlugin(t)
	det, err := p.Probe(context.Background(), &mockRunner{err: errors.New("ssh: connect: no route to host")}, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe must report detection instead of an error: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" || det.Error != "journalctl command not found" {
		t.Errorf("detection = %+v, want UNAVAILABLE with the missing-command error", det)
	}
}

func TestJournaldProbe_WhitespaceOnlyOutputIsUnavailable(t *testing.T) {
	p := journaldPlugin(t)
	runner := &mockRunner{responses: map[string]string{"command -v journalctl": "  \n\t "}}
	det, err := p.Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" {
		t.Errorf("detection = %+v, want UNAVAILABLE for whitespace-only journalctl path", det)
	}
}

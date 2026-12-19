package lvm

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// scriptedResponse maps a command substring to the output a fake host would
// return for it. Responses are matched in order.
type scriptedResponse struct {
	match string
	out   string
	err   error
}

// scriptedRunner is a plugin.Runner backed by canned per-command responses so
// Probe and Read can be exercised without a real host or LVM tooling.
type scriptedRunner struct {
	responses []scriptedResponse
}

func (r *scriptedRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	for _, resp := range r.responses {
		if strings.Contains(cmd, resp.match) {
			return resp.out, resp.err
		}
	}
	return "", nil
}

func TestProbe_NilRunnerReportsOffline(t *testing.T) {
	det, err := New().Probe(context.Background(), nil, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("probe returned error: %v", err)
	}
	if det.Detected || det.Status != "OFFLINE" || det.Error == "" {
		t.Errorf("expected OFFLINE detection with an error, got %+v", det)
	}
}

func TestProbe_MissingToolsReportsUnavailable(t *testing.T) {
	cases := map[string]*scriptedRunner{
		"command fails": {responses: []scriptedResponse{
			{match: "command -v lvs", err: errors.New("exit status 1")},
		}},
		"empty output": {responses: []scriptedResponse{
			{match: "command -v lvs", out: " \n\t"},
		}},
	}
	for name, runner := range cases {
		t.Run(name, func(t *testing.T) {
			det, err := New().Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
			if err != nil {
				t.Fatalf("probe returned error: %v", err)
			}
			if det.Detected || det.Status != "UNAVAILABLE" {
				t.Errorf("expected UNAVAILABLE detection, got %+v", det)
			}
		})
	}
}

// A failing vgs report command must surface the transport error rather than
// claiming LVM is absent.
func TestProbe_ReportCommandErrorSurfacesError(t *testing.T) {
	runner := &scriptedRunner{responses: []scriptedResponse{
		{match: "command -v lvs", out: "lvs\nvgs"},
		{match: "vgs --reportformat json", err: errors.New("ssh: connection refused")},
	}}

	det, err := New().Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("probe returned error: %v", err)
	}
	if det.Detected || det.Status != "ERROR" {
		t.Errorf("expected ERROR detection, got %+v", det)
	}
	if !strings.Contains(det.Error, "connection refused") {
		t.Errorf("expected underlying error in detection, got %q", det.Error)
	}
}

func TestProbe_SentinelReportReportsNoVGs(t *testing.T) {
	runner := &scriptedRunner{responses: []scriptedResponse{
		{match: "command -v lvs", out: "lvs\nvgs"},
		{match: "vgs --reportformat json", out: "  NO_VGS  \n"},
	}}

	det, err := New().Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("probe returned error: %v", err)
	}
	if det.Detected || det.Status != "NO_VGS" {
		t.Errorf("expected NO_VGS detection, got %+v", det)
	}
}

// An unparseable report is a read failure, not evidence that LVM is missing.
func TestProbe_UnparseableReportReportsUnreadable(t *testing.T) {
	runner := &scriptedRunner{responses: []scriptedResponse{
		{match: "command -v lvs", out: "lvs\nvgs"},
		{match: "vgs --reportformat json", out: "not a json report"},
	}}

	det, err := New().Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("probe returned error: %v", err)
	}
	if det.Detected || det.Status != "UNREADABLE" {
		t.Errorf("expected UNREADABLE detection, got %+v", det)
	}
	if !strings.Contains(det.Error, "unparseable LVM report") {
		t.Errorf("expected parse error surfaced, got %q", det.Error)
	}
	if det.Details == "" {
		t.Errorf("expected details explaining the unreadable metadata, got %+v", det)
	}
}

package smb_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/share/smb"
)

// runnerResponse is one scripted command result. The first handler whose match
// substring occurs in the command wins.
type runnerResponse struct {
	match string
	out   string
	err   error
}

// scriptedRunner is an in-process plugin.Runner that never touches a real host.
type scriptedRunner struct {
	responses []runnerResponse
	commands  []string
}

func (r *scriptedRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	r.commands = append(r.commands, cmd)
	for _, resp := range r.responses {
		if strings.Contains(cmd, resp.match) {
			return resp.out, resp.err
		}
	}
	return "", nil
}

var errScripted = errors.New("scripted command failure")

func TestProbe_NoSharesAndNoActiveService(t *testing.T) {
	runner := &scriptedRunner{responses: []runnerResponse{
		{match: "testparm", out: "[global]\nworkgroup = SAMBA\n"},
		{match: "systemctl is-active", out: "inactive\nfailed\n"},
	}}

	det, err := smb.New().Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe returned error: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" {
		t.Fatalf("expected UNAVAILABLE detection, got %+v", det)
	}
	if det.Error == "" {
		t.Error("expected an explanatory error on unavailable detection")
	}
}

func TestProbe_ShareCommandErrorFallsBackToService(t *testing.T) {
	runner := &scriptedRunner{responses: []runnerResponse{
		{match: "testparm", err: errScripted},
		{match: "systemctl is-active", out: "  active  \n"},
	}}

	det, err := smb.New().Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe returned error: %v", err)
	}
	if !det.Detected || det.Status != "ONLINE" || det.Details != "smbd service active" {
		t.Fatalf("expected ONLINE via smbd service, got %+v", det)
	}
}

func TestProbe_ServiceCommandErrorIsUnavailable(t *testing.T) {
	runner := &scriptedRunner{responses: []runnerResponse{
		{match: "testparm", out: "NO_SAMBA"},
		{match: "systemctl is-active", err: errScripted},
	}}

	det, err := smb.New().Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe returned error: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" {
		t.Fatalf("expected UNAVAILABLE when service probe errors, got %+v", det)
	}
}

func TestProbe_IgnoresReservedAndMalformedSections(t *testing.T) {
	runner := &scriptedRunner{responses: []runnerResponse{
		{
			match: "testparm",
			out:   "[global]\n[homes]\n[printers]\n[print$]\n[]\n   \n[unterminated\nnot a section\n",
		},
		{match: "systemctl is-active", out: "inactive\n"},
	}}

	det, err := smb.New().Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe returned error: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" {
		t.Fatalf("expected reserved sections to be ignored, got %+v", det)
	}
}

func TestProbe_DetectsCustomSectionCaseInsensitively(t *testing.T) {
	runner := &scriptedRunner{responses: []runnerResponse{
		{match: "testparm", out: "[Global]\n  [Media]  \n"},
	}}

	det, err := smb.New().Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe returned error: %v", err)
	}
	if !det.Detected || det.Status != "ONLINE" || det.Details != "Samba shares configured" {
		t.Fatalf("expected ONLINE for a custom share section, got %+v", det)
	}
}

func TestProbe_WhitespaceOnlyOutputFallsBack(t *testing.T) {
	runner := &scriptedRunner{responses: []runnerResponse{
		{match: "testparm", out: " \n\t "},
		{match: "systemctl is-active", out: "active\n"},
	}}

	det, err := smb.New().Probe(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe returned error: %v", err)
	}
	if !det.Detected || det.Details != "smbd service active" {
		t.Fatalf("expected service fallback for blank config output, got %+v", det)
	}
}

func TestRead_NilRunner(t *testing.T) {
	if _, err := smb.New().Read(context.Background(), nil, plugin.HostFacts{}); err == nil {
		t.Fatal("expected error for nil runner")
	}
}

func TestRead_RunnerErrorPropagates(t *testing.T) {
	runner := &scriptedRunner{responses: []runnerResponse{
		{match: "testparm", err: errScripted},
	}}

	_, err := smb.New().Read(context.Background(), runner, plugin.HostFacts{})
	if !errors.Is(err, errScripted) {
		t.Fatalf("expected scripted error, got %v", err)
	}
}

func TestRead_NoNetConfSeparator(t *testing.T) {
	runner := &scriptedRunner{responses: []runnerResponse{
		{match: "testparm", out: "  [media]\npath = /srv/media  \n"},
	}}

	res, err := smb.New().Read(context.Background(), runner, plugin.HostFacts{})
	if err != nil {
		t.Fatalf("Read returned error: %v", err)
	}
	m := res.(map[string]any)
	if m["samba"] != "[media]\npath = /srv/media" {
		t.Errorf("unexpected samba payload: %q", m["samba"])
	}
	if m["netConf"] != "" {
		t.Errorf("expected empty netConf without separator, got %q", m["netConf"])
	}
}

func TestRead_SplitsOnFirstSeparatorAndTrims(t *testing.T) {
	runner := &scriptedRunner{responses: []runnerResponse{
		{match: "testparm", out: "  samba body  \n===NET_CONF===\n  net body  \n===NET_CONF===\nignored"},
	}}

	res, err := smb.New().Read(context.Background(), runner, plugin.HostFacts{})
	if err != nil {
		t.Fatalf("Read returned error: %v", err)
	}
	m := res.(map[string]any)
	if m["samba"] != "samba body" {
		t.Errorf("unexpected samba payload: %q", m["samba"])
	}
	if m["netConf"] != "net body" {
		t.Errorf("expected only the first net conf segment, got %q", m["netConf"])
	}
}

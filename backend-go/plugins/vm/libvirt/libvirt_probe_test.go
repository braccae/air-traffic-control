package libvirt_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// scriptedRunner adapts a function to plugin.Runner so tests can react to the
// exact command a plugin executes.
type scriptedRunner struct {
	run func(ctx context.Context, cmd string) (string, error)
}

func (r scriptedRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	return r.run(ctx, cmd)
}

func TestLibvirtPlugin_Probe(t *testing.T) {
	p, ok := plugin.Get("vm/libvirt")
	if !ok {
		t.Fatalf("vm/libvirt not registered")
	}
	ctx := context.Background()
	facts := plugin.HostFacts{OSFamily: "linux"}

	whichFails := scriptedRunner{run: func(context.Context, string) (string, error) {
		return "", errors.New("ssh: connection refused")
	}}
	noVirsh := scriptedRunner{run: func(_ context.Context, cmd string) (string, error) {
		if strings.Contains(cmd, "which virsh") {
			return "virsh: command not found", nil
		}
		return "", nil
	}}
	listFails := scriptedRunner{run: func(_ context.Context, cmd string) (string, error) {
		if strings.Contains(cmd, "which virsh") {
			return "/usr/bin/virsh", nil
		}
		return "", errors.New("virsh: failed to connect to hypervisor")
	}}
	withVMs := scriptedRunner{run: func(_ context.Context, cmd string) (string, error) {
		if strings.Contains(cmd, "which virsh") {
			return "/usr/bin/virsh", nil
		}
		return " Id   Name       State\n------------------------\n 1    win11      running\n 2    ubuntu-vm  shut off\n", nil
	}}
	emptyList := scriptedRunner{run: func(_ context.Context, cmd string) (string, error) {
		if strings.Contains(cmd, "which virsh") {
			return "/usr/bin/virsh", nil
		}
		return " Id   Name   State\n-------------------\n", nil
	}}

	cases := []struct {
		name         string
		runner       plugin.Runner
		wantDetected bool
		wantStatus   string
	}{
		{name: "nil runner", runner: nil, wantDetected: false, wantStatus: "OFFLINE"},
		{name: "which fails", runner: whichFails, wantDetected: false, wantStatus: "UNAVAILABLE"},
		{name: "virsh missing", runner: noVirsh, wantDetected: false, wantStatus: "UNAVAILABLE"},
		{name: "list fails", runner: listFails, wantDetected: true, wantStatus: "0 VM(s)"},
		{name: "empty list", runner: emptyList, wantDetected: true, wantStatus: "0 VM(s)"},
		{name: "two guests", runner: withVMs, wantDetected: true, wantStatus: "2 VM(s)"},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			det, err := p.Probe(ctx, tt.runner, facts)
			if err != nil {
				t.Fatalf("Probe returned error: %v", err)
			}
			if det.Detected != tt.wantDetected {
				t.Errorf("Detected = %v, want %v (detection: %+v)", det.Detected, tt.wantDetected, det)
			}
			if det.Status != tt.wantStatus {
				t.Errorf("Status = %q, want %q", det.Status, tt.wantStatus)
			}
		})
	}
}

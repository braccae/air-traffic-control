package ups

import (
	"context"
	"errors"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// cancellingRunner wraps fakeRunner and cancels the read context as soon as a
// chosen command has run, so the cancellation checks after each command are
// exercised deterministically.
type cancellingRunner struct {
	*fakeRunner
	cancelOn string
	cancel   context.CancelFunc
}

func (c *cancellingRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	out, err := c.fakeRunner.RunCommand(ctx, cmd)
	if cmd == c.cancelOn {
		c.cancel()
	}
	return out, err
}

func TestReadCancelledAfterListDevices(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := &cancellingRunner{
		fakeRunner: newFakeRunner(map[string]fakeResult{
			"upsc -l 2>/dev/null":  {out: "ups\n"},
			"upsc ups 2>/dev/null": {out: "ups\n"},
		}),
		cancelOn: "upsc -l 2>/dev/null",
		cancel:   cancel,
	}

	data, err := New().Read(ctx, r, plugin.HostFacts{OSFamily: "linux"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if data != nil {
		t.Fatalf("payload = %v, want nil on cancellation", data)
	}
}

func TestReadCancelledDuringDeviceQuery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := &cancellingRunner{
		fakeRunner: newFakeRunner(map[string]fakeResult{
			"upsc -l 2>/dev/null":  {out: "ups\n"},
			"upsc ups 2>/dev/null": {out: "ups.status: OL\n"},
		}),
		cancelOn: "upsc ups 2>/dev/null",
		cancel:   cancel,
	}

	data, err := New().Read(ctx, r, plugin.HostFacts{OSFamily: "linux"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if data != nil {
		t.Fatalf("payload = %v, want nil on cancellation", data)
	}
}

func TestReadDeviceQueryFailureWarns(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"upsc -l 2>/dev/null":  {out: "ups\n"},
		"upsc ups 2>/dev/null": {err: errors.New("driver not running")},
	})

	state := readState(t, r)
	if len(state.Devices) != 0 {
		t.Fatalf("devices = %+v, want none", state.Devices)
	}
	if !hasWarningContaining(state.Warnings, "upsc ups failed") ||
		!hasWarningContaining(state.Warnings, "driver not running") {
		t.Errorf("warnings = %v, want the device-query failure recorded", state.Warnings)
	}
}

func TestReadDeduplicatesDeviceNames(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"upsc -l 2>/dev/null":       {out: "ups\nups\n"},
		"upsc ups 2>/dev/null":      {out: "ups.status: OL\n"},
		"upscmd -l ups 2>/dev/null": {},
	})

	state := readState(t, r)
	if len(state.Devices) != 1 {
		t.Fatalf("devices = %+v, want one", state.Devices)
	}
	queries := 0
	for _, call := range r.callList() {
		if call == "upsc ups 2>/dev/null" {
			queries++
		}
	}
	if queries != 1 {
		t.Errorf("device queried %d times, want exactly once", queries)
	}
}

func TestReadNonNumericRuntime(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"upsc -l 2>/dev/null":       {out: "ups\n"},
		"upsc ups 2>/dev/null":      {out: "battery.runtime: fast\n"},
		"upscmd -l ups 2>/dev/null": {},
	})

	state := readState(t, r)
	if len(state.Devices) != 1 {
		t.Fatalf("devices = %+v", state.Devices)
	}
	if state.Devices[0].BatteryRuntime != 0 {
		t.Errorf("batteryRuntime = %d, want 0 for a non-numeric value", state.Devices[0].BatteryRuntime)
	}
	if !hasWarningContaining(state.Warnings, "ignoring non-numeric battery.runtime") {
		t.Errorf("warnings = %v, want the parseIntValue warning", state.Warnings)
	}
}

package ups

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestReadInstantCommandsParsesHeaderDescriptionsAndBareNames(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"upsc -l 2>/dev/null":  {out: "ups\n"},
		"upsc ups 2>/dev/null": {out: "ups.status: OL\n"},
		"upscmd -l ups 2>/dev/null": {out: strings.Join([]string{
			"Instant commands supported on UPS [ups]:",
			"",
			"  load.off   -   Turn off the load immediately  ",
			"beeper.enable",
			"shutdown.return - Return after shutdown",
			"load.off - duplicate with another description",
			"bad name - invalid",
		}, "\n")},
	})

	state := readState(t, r)
	if len(state.Devices) != 1 {
		t.Fatalf("devices = %+v, want one", state.Devices)
	}
	commands := state.Devices[0].Commands
	want := []Command{
		{Name: "beeper.enable"},
		{Name: "load.off", Description: "Turn off the load immediately"},
		{Name: "shutdown.return", Description: "Return after shutdown"},
	}
	if len(commands) != len(want) {
		t.Fatalf("commands = %+v, want %+v", commands, want)
	}
	for i := range want {
		if commands[i] != want[i] {
			t.Errorf("commands[%d] = %+v, want %+v", i, commands[i], want[i])
		}
	}
	if !hasWarningContaining(state.Warnings, "bad name") {
		t.Errorf("warnings = %v, want the rejected command name recorded", state.Warnings)
	}
	if !r.hasCall("upscmd -l ups 2>/dev/null") {
		t.Errorf("calls = %v, want the local upscmd -l query", r.callList())
	}
}

func TestReadInstantCommandsCapped(t *testing.T) {
	lines := []string{"Instant commands supported on UPS [ups]:"}
	for i := 0; i <= maxCommands; i++ {
		lines = append(lines, fmt.Sprintf("command.%02d - Command %d", i, i))
	}
	r := newFakeRunner(map[string]fakeResult{
		"upsc -l 2>/dev/null":       {out: "ups\n"},
		"upsc ups 2>/dev/null":      {out: "ups.status: OL\n"},
		"upscmd -l ups 2>/dev/null": {out: strings.Join(lines, "\n")},
	})

	state := readState(t, r)
	commands := state.Devices[0].Commands
	if len(commands) != maxCommands {
		t.Fatalf("commands = %d, want the %d-command cap", len(commands), maxCommands)
	}
	if commands[0].Name != "command.00" || commands[maxCommands-1].Name != fmt.Sprintf("command.%02d", maxCommands-1) {
		t.Errorf("commands not sorted and capped: first %q last %q", commands[0].Name, commands[maxCommands-1].Name)
	}
	if !hasWarningContaining(state.Warnings, "truncated") {
		t.Errorf("warnings = %v, want a truncation note", state.Warnings)
	}
}

func TestReadInstantCommandsUsesNutServerTarget(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"upsc -l nut.local:3493 2>/dev/null":       {out: "ups\n"},
		"upsc ups@nut.local:3493 2>/dev/null":      {out: "ups.status: OL\n"},
		"upscmd -l ups@nut.local:3493 2>/dev/null": {out: "load.off - Off\n"},
	})

	state := readStateWithOverrides(t, r, map[string]string{"nut_host": "nut.local", "nut_port": "3493"})
	if len(state.Devices) != 1 || len(state.Devices[0].Commands) != 1 {
		t.Fatalf("devices = %+v, want one device with one command", state.Devices)
	}
	if !r.hasCall("upscmd -l ups@nut.local:3493 2>/dev/null") {
		t.Errorf("calls = %v, want the positional NUT target", r.callList())
	}
	for _, call := range r.callList() {
		if strings.HasPrefix(call, "upscmd") && !strings.HasPrefix(call, "upscmd -l ") {
			t.Errorf("call %q is an upscmd form without -l; instant commands must never execute", call)
		}
	}
}

func TestReadInstantCommandsFailureWarnsAndKeepsDevice(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"upsc -l 2>/dev/null":       {out: "ups\n"},
		"upsc ups 2>/dev/null":      {out: "battery.charge: 77\n"},
		"upscmd -l ups 2>/dev/null": {err: errors.New("upscmd: command not found")},
	})

	state := readState(t, r)
	if len(state.Devices) != 1 || state.Devices[0].BatteryCharge != 77 {
		t.Fatalf("devices = %+v, want the device despite the upscmd failure", state.Devices)
	}
	if len(state.Devices[0].Commands) != 0 {
		t.Errorf("commands = %+v, want none", state.Devices[0].Commands)
	}
	if !hasWarningContaining(state.Warnings, "upscmd -l ups failed") ||
		!hasWarningContaining(state.Warnings, "command not found") {
		t.Errorf("warnings = %v, want the upscmd failure recorded", state.Warnings)
	}
}

func TestReadCancelledDuringCommandList(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := &cancellingRunner{
		fakeRunner: newFakeRunner(map[string]fakeResult{
			"upsc -l 2>/dev/null":       {out: "ups\n"},
			"upsc ups 2>/dev/null":      {out: "ups.status: OL\n"},
			"upscmd -l ups 2>/dev/null": {out: "load.off - Off\n"},
		}),
		cancelOn: "upscmd -l ups 2>/dev/null",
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

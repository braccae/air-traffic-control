package ups

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

type fakeResult struct {
	out string
	err error
}

type fakeRunner struct {
	mu      sync.Mutex
	results map[string]fakeResult
	calls   []string
}

func newFakeRunner(results map[string]fakeResult) *fakeRunner {
	return &fakeRunner{results: results}
}

func (f *fakeRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, cmd)
	if res, ok := f.results[cmd]; ok {
		return res.out, res.err
	}
	return "", fmt.Errorf("unexpected command: %s", cmd)
}

func (f *fakeRunner) callList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeRunner) hasCall(cmd string) bool {
	for _, call := range f.callList() {
		if call == cmd {
			return true
		}
	}
	return false
}

func readState(t *testing.T, r *fakeRunner) State {
	t.Helper()
	data, err := New().Read(context.Background(), r, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	state, ok := data.(State)
	if !ok {
		t.Fatalf("unexpected payload type %T", data)
	}
	return state
}

func hasWarningContaining(warnings []string, substr string) bool {
	for _, warning := range warnings {
		if strings.Contains(warning, substr) {
			return true
		}
	}
	return false
}

func TestMeta(t *testing.T) {
	p := New()
	meta := p.Meta()
	if meta.ID != "system/ups" || meta.Kind != plugin.KindSystem || meta.Name != "ups" ||
		meta.Label != "UPS & Power" || meta.Icon != "battery" || meta.Order != 30 {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if meta.Description != "NUT UPS status, battery charge, runtime and load" {
		t.Errorf("unexpected description: %q", meta.Description)
	}
	if p.Compatible(plugin.HostFacts{OSFamily: "windows"}) {
		t.Error("windows hosts should be incompatible")
	}
	for _, family := range []string{"linux", "", "freebsd"} {
		if !p.Compatible(plugin.HostFacts{OSFamily: family}) {
			t.Errorf("os family %q should be compatible", family)
		}
	}
}

func TestRequirements(t *testing.T) {
	req := New().Requirements()
	want := map[string]string{"apt": "nut-client", "dnf": "nut-client", "apk": "nut"}
	for manager, pkg := range want {
		got := req.HostPackages[manager]
		if len(got) != 1 || got[0] != pkg {
			t.Errorf("%s packages = %v, want [%s]", manager, got, pkg)
		}
	}
	if len(req.ControllerCollections) != 0 {
		t.Errorf("controller collections = %v, want none", req.ControllerCollections)
	}
}

func TestCollectionContract(t *testing.T) {
	p := New()
	if got, want := p.CollectionSchedule(), newapi.DefaultScheduleForKind(plugin.KindSystem); got != want {
		t.Errorf("schedule = %+v, want %+v", got, want)
	}
	schema := p.CollectionSchema()
	if schema.RootKey != "ups" || schema.Version != "v2" {
		t.Errorf("schema = %+v, want rootKey ups and version v2", schema)
	}
}

func TestProbe(t *testing.T) {
	ctx := context.Background()
	h := plugin.HostFacts{OSFamily: "linux"}
	p := New()

	t.Run("nil runner", func(t *testing.T) {
		det, err := p.Probe(ctx, nil, h)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if det.Detected || det.Status != "OFFLINE" || det.Error != "runner is nil" {
			t.Fatalf("unexpected detection: %+v", det)
		}
	})

	t.Run("upsc online", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{
			"command -v upsc": {out: " /usr/bin/upsc\n"},
		})
		det, err := p.Probe(ctx, r, h)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !det.Detected || det.Status != "ONLINE" || det.Details != "/usr/bin/upsc" {
			t.Fatalf("unexpected detection: %+v", det)
		}
	})

	t.Run("upsc missing", func(t *testing.T) {
		det, err := p.Probe(ctx, newFakeRunner(nil), h)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if det.Detected || det.Status != "UNAVAILABLE" {
			t.Fatalf("unexpected detection: %+v", det)
		}
		if !strings.Contains(det.Error, "upsc") {
			t.Fatalf("error should name the missing command: %q", det.Error)
		}
	})

	t.Run("empty path output", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{
			"command -v upsc": {out: "  \n"},
		})
		det, err := p.Probe(ctx, r, h)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if det.Detected || det.Status != "UNAVAILABLE" {
			t.Fatalf("unexpected detection: %+v", det)
		}
	})
}

func TestReadTwoDevices(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"upsc -l 2>/dev/null": {out: "zeta\nalpha\n"},
		"upsc alpha 2>/dev/null": {out: strings.Join([]string{
			"device.mfr: APC",
			"device.model: Back-UPS 650",
			"device.serial: AS1234",
			"ups.status: OL CHRG",
			"battery.charge: 100",
			"battery.runtime: 1800",
			"ups.load: 23.5",
			"input.voltage: 230.1",
			"output.voltage: 229.9",
			"battery.voltage: 13.6",
			"ups.temperature: 31.5",
			"driver.name: usbhid-ups",
			"not a pair",
		}, "\n")},
		"upsc zeta 2>/dev/null": {out: "ups.status: OB\nbattery.charge: 42\n"},
		"upscmd -l alpha 2>/dev/null": {out: strings.Join([]string{
			"Instant commands supported on UPS [alpha]:",
			"",
			"beeper.disable - Disable the UPS beeper",
			"shutdown.return - Turn off the load and return when power is back",
		}, "\n")},
		"upscmd -l zeta 2>/dev/null": {out: "Instant commands supported on UPS [zeta]:\n\nload.off - Turn off the load immediately\n"},
	})

	state := readState(t, r)
	if state.Source != "upsc" {
		t.Errorf("source = %q, want upsc", state.Source)
	}
	if len(state.Warnings) != 0 {
		t.Errorf("unexpected warnings: %v", state.Warnings)
	}
	if len(state.Devices) != 2 {
		t.Fatalf("devices = %+v, want 2", state.Devices)
	}
	if state.Devices[0].Name != "alpha" || state.Devices[1].Name != "zeta" {
		t.Fatalf("devices not sorted: %q, %q", state.Devices[0].Name, state.Devices[1].Name)
	}

	alpha := state.Devices[0]
	if alpha.Manufacturer != "APC" || alpha.Model != "Back-UPS 650" || alpha.Serial != "AS1234" {
		t.Errorf("identity fields = %+v", alpha)
	}
	if got := strings.Join(alpha.Status, ","); got != "OL,CHRG" {
		t.Errorf("status = %q, want OL,CHRG", got)
	}
	if alpha.OnBattery || alpha.LowBattery || alpha.Overloaded {
		t.Errorf("unexpected boolean flags: %+v", alpha)
	}
	if alpha.BatteryCharge != 100 || alpha.BatteryRuntime != 1800 || alpha.Load != 23.5 {
		t.Errorf("battery/load fields = %+v", alpha)
	}
	if alpha.InputVoltage != 230.1 || alpha.OutputVoltage != 229.9 || alpha.BatteryVoltage != 13.6 || alpha.TemperatureC != 31.5 {
		t.Errorf("voltage/temperature fields = %+v", alpha)
	}

	if len(alpha.Commands) != 2 || alpha.Commands[0].Name != "beeper.disable" ||
		alpha.Commands[1].Name != "shutdown.return" ||
		alpha.Commands[1].Description != "Turn off the load and return when power is back" {
		t.Errorf("alpha commands = %+v", alpha.Commands)
	}

	zeta := state.Devices[1]
	if !zeta.OnBattery || zeta.BatteryCharge != 42 {
		t.Errorf("zeta = %+v", zeta)
	}
	if len(zeta.Commands) != 1 || zeta.Commands[0].Name != "load.off" {
		t.Errorf("zeta commands = %+v", zeta.Commands)
	}

	calls := r.callList()
	wantCalls := []string{
		"upsc -l 2>/dev/null",
		"upsc alpha 2>/dev/null",
		"upscmd -l alpha 2>/dev/null",
		"upsc zeta 2>/dev/null",
		"upscmd -l zeta 2>/dev/null",
	}
	if strings.Join(calls, "|") != strings.Join(wantCalls, "|") {
		t.Errorf("calls = %v, want %v", calls, wantCalls)
	}
}

func TestReadStatusWordMapping(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"upsc -l 2>/dev/null": {out: "ups\n"},
		"upsc ups 2>/dev/null": {
			out: "ups.status: OL OB LB OVER CHRG\n",
		},
		"upscmd -l ups 2>/dev/null": {},
	})

	state := readState(t, r)
	if len(state.Devices) != 1 {
		t.Fatalf("devices = %+v", state.Devices)
	}
	device := state.Devices[0]
	if !device.OnBattery {
		t.Error("OB should set OnBattery")
	}
	if !device.LowBattery {
		t.Error("LB should set LowBattery")
	}
	if !device.Overloaded {
		t.Error("OVER should set Overloaded")
	}
	if len(device.Status) != 5 {
		t.Errorf("status words = %v, want all five preserved", device.Status)
	}
}

func TestReadMalformedNumeric(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"upsc -l 2>/dev/null": {out: "ups\n"},
		"upsc ups 2>/dev/null": {
			out: "battery.charge: not-a-number\nbattery.runtime: 600\nups.load: 12.5\n",
		},
		"upscmd -l ups 2>/dev/null": {},
	})

	state := readState(t, r)
	if len(state.Devices) != 1 {
		t.Fatalf("devices = %+v", state.Devices)
	}
	device := state.Devices[0]
	if device.BatteryCharge != 0 {
		t.Errorf("batteryCharge = %v, want malformed value skipped", device.BatteryCharge)
	}
	if device.BatteryRuntime != 600 || device.Load != 12.5 {
		t.Errorf("valid fields lost: %+v", device)
	}
	if len(state.Warnings) != 1 {
		t.Fatalf("warnings = %v, want exactly one", state.Warnings)
	}
	if !strings.Contains(state.Warnings[0], "ups") || !strings.Contains(state.Warnings[0], "battery.charge") {
		t.Errorf("warning should name device and variable: %q", state.Warnings[0])
	}
}

func TestReadFallbackToDefaultDevice(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"upsc -l 2>/dev/null":       {err: errors.New("upsd unavailable")},
		"upsc ups 2>/dev/null":      {out: "battery.charge: 50\n"},
		"upscmd -l ups 2>/dev/null": {},
	})

	state := readState(t, r)
	if len(state.Devices) != 1 {
		t.Fatalf("devices = %+v, want the default device", state.Devices)
	}
	if state.Devices[0].Name != "ups" || state.Devices[0].BatteryCharge != 50 {
		t.Errorf("device = %+v", state.Devices[0])
	}
	if !hasWarningContaining(state.Warnings, "upsc -l failed") {
		t.Errorf("warnings = %v, want the upsc -l failure recorded", state.Warnings)
	}
}

func TestReadInvalidDeviceName(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"upsc -l 2>/dev/null":        {out: "good\nbad;rm -rf /\n"},
		"upsc good 2>/dev/null":      {out: "ups.status: OL\n"},
		"upscmd -l good 2>/dev/null": {},
	})

	state := readState(t, r)
	if len(state.Devices) != 1 || state.Devices[0].Name != "good" {
		t.Fatalf("devices = %+v, want only the valid name", state.Devices)
	}
	if !hasWarningContaining(state.Warnings, "bad;rm -rf /") {
		t.Errorf("warnings = %v, want the rejected name recorded", state.Warnings)
	}
	if r.hasCall("upsc bad;rm -rf / 2>/dev/null") {
		t.Error("an unvalidated device name was interpolated into a command")
	}
}

func TestReadAllCommandsFail(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"upsc -l 2>/dev/null":  {err: errors.New("no upsd")},
		"upsc ups 2>/dev/null": {err: errors.New("no upsd")},
	})

	state := readState(t, r)
	if len(state.Devices) != 0 {
		t.Fatalf("devices = %+v, want none", state.Devices)
	}
	if len(state.Warnings) == 0 {
		t.Fatal("expected a warning when every command fails")
	}
}

func TestReadEmptyDeviceOutput(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"upsc -l 2>/dev/null":       {out: "ups\n"},
		"upsc ups 2>/dev/null":      {out: ""},
		"upscmd -l ups 2>/dev/null": {},
	})

	state := readState(t, r)
	if len(state.Devices) != 1 || state.Devices[0].Name != "ups" {
		t.Fatalf("devices = %+v, want one bare device", state.Devices)
	}
	if state.Devices[0].Status == nil {
		t.Error("status should be an empty slice, not nil, for stable JSON")
	}
}

func TestReadCapsDeviceList(t *testing.T) {
	results := map[string]fakeResult{
		"upsc -l 2>/dev/null": {},
	}
	listed := make([]string, 0, 10)
	for i := 9; i >= 0; i-- {
		name := fmt.Sprintf("dev%02d", i)
		listed = append(listed, name)
		results["upsc "+name+" 2>/dev/null"] = fakeResult{out: "ups.status: OL\n"}
		results["upscmd -l "+name+" 2>/dev/null"] = fakeResult{}
	}
	results["upsc -l 2>/dev/null"] = fakeResult{out: strings.Join(listed, "\n") + "\n\n"}

	state := readState(t, newFakeRunner(results))
	if len(state.Devices) != 8 {
		t.Fatalf("devices = %d, want the 8-device cap", len(state.Devices))
	}
	for i, device := range state.Devices {
		if want := fmt.Sprintf("dev%02d", i); device.Name != want {
			t.Errorf("device[%d] = %q, want %q", i, device.Name, want)
		}
	}
	if !hasWarningContaining(state.Warnings, "truncated") {
		t.Errorf("warnings = %v, want a truncation note", state.Warnings)
	}
}

func TestReadCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := New().Read(ctx, newFakeRunner(nil), plugin.HostFacts{OSFamily: "linux"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestReadNilRunner(t *testing.T) {
	data, err := New().Read(context.Background(), nil, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	state, ok := data.(State)
	if !ok {
		t.Fatalf("unexpected payload type %T", data)
	}
	if len(state.Devices) != 0 || len(state.Warnings) == 0 {
		t.Fatalf("state = %+v, want no devices and a warning", state)
	}
}

package sensors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// Exact command strings, duplicated from the package on purpose: a typo in a
// constant must fail the tests, not be hidden by sharing the constant.
const (
	wantProbe = "test -d /sys/class/hwmon"
	wantRead  = `find -L /sys/class/hwmon -maxdepth 2 -type f \( -name 'name' -o -name 'temp*' -o -name 'fan*' -o -name 'in*' -o -name 'power*' -o -name 'curr*' \) 2>/dev/null | sort | while IFS= read -r f; do printf '%s\t%s\n' "$f" "$(cat "$f" 2>/dev/null)"; done`
)

type fakeResult struct {
	out string
	err error
}

type fakeRunner struct {
	mu      sync.Mutex
	results map[string]fakeResult
	calls   []string
	hook    func()
}

func newFakeRunner(results map[string]fakeResult) *fakeRunner {
	return &fakeRunner{results: results}
}

func (f *fakeRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, cmd)
	if f.hook != nil {
		f.hook()
	}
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

func assertCalls(t *testing.T, r *fakeRunner, want ...string) {
	t.Helper()
	if got := r.callList(); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
}

func hasWarningContaining(warnings []string, substr string) bool {
	for _, warning := range warnings {
		if strings.Contains(warning, substr) {
			return true
		}
	}
	return false
}

func flatten(chips []Chip) []Sensor {
	rows := make([]Sensor, 0)
	for _, chip := range chips {
		rows = append(rows, chip.Sensors...)
	}
	return rows
}

// attr renders one hwmon line as readCommand prints it.
func attr(path, value string) string {
	return path + "\t" + value
}

func TestMeta(t *testing.T) {
	p := New()
	meta := p.Meta()
	if meta.ID != PluginID || meta.Kind != plugin.KindSystem || meta.Name != "sensors" ||
		meta.Label != "Sensors" || meta.Icon != "device_thermostat" || meta.Order != 27 {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if meta.Description != "Hardware sensors from hwmon: temperatures, fans, voltages, power and current" {
		t.Errorf("unexpected description: %q", meta.Description)
	}
	for _, family := range []string{"windows", "router_switch"} {
		if p.Compatible(plugin.HostFacts{OSFamily: family}) {
			t.Errorf("os family %q should be incompatible", family)
		}
	}
	for _, family := range []string{"linux", "", "freebsd"} {
		if !p.Compatible(plugin.HostFacts{OSFamily: family}) {
			t.Errorf("os family %q should be compatible", family)
		}
	}
}

func TestReadCommandFollowsChipSymlinks(t *testing.T) {
	// /sys/class/hwmon/hwmonN is a symlink to ../../devices/.../hwmon/hwmonN.
	// find does not follow symlinks by default, so without -L it never
	// descends into a chip directory and the read prints nothing on real
	// hardware. The fake runner cannot catch that because it is fed the
	// expected lines directly, so pin the fixed command here.
	if !strings.Contains(readCommand, "find -L /sys/class/hwmon") {
		t.Fatalf("readCommand must follow the hwmon chip symlinks with find -L, got %q", readCommand)
	}
	if strings.Contains(readCommand, "find /sys/class/hwmon") {
		t.Fatalf("readCommand must not run find without -L, got %q", readCommand)
	}
}

func TestRequirementsAndCollectionContract(t *testing.T) {
	req := New().Requirements()
	if len(req.HostPackages) != 0 || len(req.ControllerCollections) != 0 {
		t.Errorf("requirements = %+v, want none", req)
	}

	p := New()
	if got, want := p.CollectionSchedule(), newapi.DefaultScheduleForKind(plugin.KindSystem); got != want {
		t.Errorf("schedule = %+v, want %+v", got, want)
	}
	schema := p.CollectionSchema()
	if schema.RootKey != "sensors" || schema.Version != "v2" || schema.Description != p.Meta().Description {
		t.Errorf("schema = %+v, want rootKey sensors, version v2 and the plugin description", schema)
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

	t.Run("hwmon present", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{wantProbe: {}})
		det, err := p.Probe(ctx, r, h)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !det.Detected || det.Status != "ONLINE" || !strings.Contains(det.Details, "hwmon") {
			t.Fatalf("unexpected detection: %+v", det)
		}
		assertCalls(t, r, wantProbe)
	})

	t.Run("hwmon absent", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{
			wantProbe: {err: errors.New("exit status 1")},
		})
		det, err := p.Probe(ctx, r, h)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if det.Detected || det.Status != "UNAVAILABLE" {
			t.Fatalf("unexpected detection: %+v", det)
		}
		if !strings.Contains(det.Error, "exit status 1") || !strings.Contains(det.Error, "hwmon") {
			t.Fatalf("error should carry hwmon and the command failure: %q", det.Error)
		}
	})
}

func TestReadChipAndTemperature(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		wantRead: {out: strings.Join([]string{
			attr("/sys/class/hwmon/hwmon0/name", "coretemp"),
			attr("/sys/class/hwmon/hwmon0/temp1_input", "45000"),
		}, "\n")},
	})
	state := readState(t, r)
	assertCalls(t, r, wantRead)

	if state.Source != "hwmon" {
		t.Errorf("source = %q, want hwmon", state.Source)
	}
	if len(state.Warnings) != 0 {
		t.Errorf("warnings = %v, want none", state.Warnings)
	}
	if len(state.Chips) != 1 {
		t.Fatalf("chips = %+v, want one", state.Chips)
	}
	chip := state.Chips[0]
	if chip.Name != "coretemp" || chip.Path != "/sys/class/hwmon/hwmon0" {
		t.Errorf("chip = %+v", chip)
	}
	if len(chip.Sensors) != 1 {
		t.Fatalf("sensors = %+v, want one", chip.Sensors)
	}
	sensor := chip.Sensors[0]
	want := Sensor{
		Kind:   kindTemperature,
		Value:  45,
		Unit:   "°C",
		Status: statusOK,
		Path:   "/sys/class/hwmon/hwmon0/temp1_input",
	}
	if !reflect.DeepEqual(sensor, want) {
		t.Errorf("sensor = %+v, want %+v", sensor, want)
	}
	wantSummary := Summary{
		Chips:          1,
		Sensors:        1,
		Temperatures:   1,
		MaxTemperature: 45,
		HottestSensor:  "/sys/class/hwmon/hwmon0/temp1_input",
	}
	if state.Summary != wantSummary {
		t.Errorf("summary = %+v, want %+v", state.Summary, wantSummary)
	}
}

func TestLabelAttachesToSensor(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		wantRead: {out: strings.Join([]string{
			attr("/sys/class/hwmon/hwmon0/name", "coretemp"),
			attr("/sys/class/hwmon/hwmon0/temp1_input", "45000"),
			attr("/sys/class/hwmon/hwmon0/temp1_label", "Package id 0"),
		}, "\n")},
	})
	state := readState(t, r)
	rows := flatten(state.Chips)
	if len(rows) != 1 || rows[0].Label != "Package id 0" {
		t.Fatalf("rows = %+v, want the label attached", rows)
	}
	if state.Summary.HottestSensor != "coretemp Package id 0" {
		t.Errorf("hottest = %q, want chip and label", state.Summary.HottestSensor)
	}
}

func TestTemperatureStatus(t *testing.T) {
	tests := []struct {
		name   string
		lines  []string
		status string
	}{
		{
			name:   "critical at crit",
			lines:  []string{attr("/sys/class/hwmon/hwmon0/temp1_input", "100000"), attr("/sys/class/hwmon/hwmon0/temp1_crit", "100000")},
			status: statusCritical,
		},
		{
			name:   "critical above crit",
			lines:  []string{attr("/sys/class/hwmon/hwmon0/temp1_input", "101000"), attr("/sys/class/hwmon/hwmon0/temp1_crit", "100000")},
			status: statusCritical,
		},
		{
			name:   "warning at max",
			lines:  []string{attr("/sys/class/hwmon/hwmon0/temp1_input", "85000"), attr("/sys/class/hwmon/hwmon0/temp1_max", "80000")},
			status: statusWarning,
		},
		{
			name:   "ok below max",
			lines:  []string{attr("/sys/class/hwmon/hwmon0/temp1_input", "70000"), attr("/sys/class/hwmon/hwmon0/temp1_max", "80000")},
			status: statusOK,
		},
		{
			name:   "alarm without thresholds is critical",
			lines:  []string{attr("/sys/class/hwmon/hwmon0/temp1_input", "45000"), attr("/sys/class/hwmon/hwmon0/temp1_alarm", "1")},
			status: statusCritical,
		},
		{
			name:   "alarm zero is ok",
			lines:  []string{attr("/sys/class/hwmon/hwmon0/temp1_input", "45000"), attr("/sys/class/hwmon/hwmon0/temp1_alarm", "0")},
			status: statusOK,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lines := append([]string{attr("/sys/class/hwmon/hwmon0/name", "chip")}, tc.lines...)
			r := newFakeRunner(map[string]fakeResult{wantRead: {out: strings.Join(lines, "\n")}})
			state := readState(t, r)
			rows := flatten(state.Chips)
			if len(rows) != 1 {
				t.Fatalf("rows = %+v, want one", rows)
			}
			if rows[0].Status != tc.status {
				t.Errorf("status = %q, want %q", rows[0].Status, tc.status)
			}
		})
	}
}

func TestOtherKindsScaleAndUnits(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		wantRead: {out: strings.Join([]string{
			attr("/sys/class/hwmon/hwmon0/name", "chip"),
			attr("/sys/class/hwmon/hwmon0/fan1_input", "1200"),
			attr("/sys/class/hwmon/hwmon0/in0_input", "12000"),
			attr("/sys/class/hwmon/hwmon0/power1_input", "5000000"),
			attr("/sys/class/hwmon/hwmon0/curr1_input", "1500"),
		}, "\n")},
	})
	state := readState(t, r)
	rows := flatten(state.Chips)
	if len(rows) != 4 {
		t.Fatalf("rows = %+v, want four", rows)
	}
	want := map[string]struct {
		value float64
		unit  string
	}{
		kindFan:     {1200, "RPM"},
		kindVoltage: {12, "V"},
		kindPower:   {5, "W"},
		kindCurrent: {1.5, "A"},
	}
	for _, row := range rows {
		expected, ok := want[row.Kind]
		if !ok {
			t.Errorf("unexpected kind %q", row.Kind)
			continue
		}
		if row.Value != expected.value || row.Unit != expected.unit {
			t.Errorf("%s = %v %s, want %v %s", row.Kind, row.Value, row.Unit, expected.value, expected.unit)
		}
	}
	wantSummary := Summary{
		Chips:    1,
		Sensors:  4,
		Fans:     1,
		Voltages: 1,
		Powers:   1,
		Currents: 1,
	}
	if state.Summary != wantSummary {
		t.Errorf("summary = %+v, want %+v", state.Summary, wantSummary)
	}
}

func TestOtherKindsAlarmIsWarning(t *testing.T) {
	for _, kind := range []string{"fan", "in", "power", "curr"} {
		t.Run(kind, func(t *testing.T) {
			r := newFakeRunner(map[string]fakeResult{
				wantRead: {out: strings.Join([]string{
					attr("/sys/class/hwmon/hwmon0/name", "chip"),
					attr("/sys/class/hwmon/hwmon0/"+kind+"1_input", "1000"),
					attr("/sys/class/hwmon/hwmon0/"+kind+"1_alarm", "1"),
				}, "\n")},
			})
			rows := flatten(readState(t, r).Chips)
			if len(rows) != 1 || rows[0].Status != statusWarning {
				t.Fatalf("rows = %+v, want one warning", rows)
			}
		})
	}
}

func TestChipWithoutNameUsesDirectory(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		wantRead: {out: attr("/sys/class/hwmon/hwmon1/temp1_input", "30000")},
	})
	state := readState(t, r)
	if len(state.Chips) != 1 || state.Chips[0].Name != "hwmon1" {
		t.Fatalf("chips = %+v, want hwmon1 named after its directory", state.Chips)
	}
}

func TestThresholdScaling(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		wantRead: {out: strings.Join([]string{
			attr("/sys/class/hwmon/hwmon0/name", "chip"),
			attr("/sys/class/hwmon/hwmon0/temp1_input", "45000"),
			attr("/sys/class/hwmon/hwmon0/temp1_max", "80000"),
			attr("/sys/class/hwmon/hwmon0/temp1_crit", "100000"),
			attr("/sys/class/hwmon/hwmon0/temp1_min", "5000"),
		}, "\n")},
	})
	rows := flatten(readState(t, r).Chips)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want one", rows)
	}
	if rows[0].Max != 80 || rows[0].Crit != 100 || rows[0].Min != 5 {
		t.Errorf("thresholds = max %v crit %v min %v, want 80/100/5", rows[0].Max, rows[0].Crit, rows[0].Min)
	}
}

func TestMalformedInputIsDroppedAndCountedOnce(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		wantRead: {out: strings.Join([]string{
			attr("/sys/class/hwmon/hwmon0/name", "chip"),
			attr("/sys/class/hwmon/hwmon0/temp1_input", "45000"),
			attr("/sys/class/hwmon/hwmon0/temp2_input", "abc"),
		}, "\n")},
	})
	state := readState(t, r)
	rows := flatten(state.Chips)
	if len(rows) != 1 || rows[0].Path != "/sys/class/hwmon/hwmon0/temp1_input" {
		t.Fatalf("rows = %+v, want only temp1", rows)
	}
	if len(state.Warnings) != 1 || !hasWarningContaining(state.Warnings, "skipped 1 malformed hwmon readings") {
		t.Errorf("warnings = %v, want exactly one malformed warning", state.Warnings)
	}
	if state.Summary.Sensors != 1 {
		t.Errorf("summary = %+v, want one sensor", state.Summary)
	}
}

func TestMalformedThresholdsAndAlarmAreSkipped(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		wantRead: {out: strings.Join([]string{
			attr("/sys/class/hwmon/hwmon0/name", "chip"),
			attr("/sys/class/hwmon/hwmon0/temp1_input", "45000"),
			attr("/sys/class/hwmon/hwmon0/temp1_max", "abc"),
			attr("/sys/class/hwmon/hwmon0/temp1_alarm", "x"),
		}, "\n")},
	})
	state := readState(t, r)
	rows := flatten(state.Chips)
	if len(rows) != 1 || rows[0].Max != 0 || rows[0].Alarm {
		t.Fatalf("rows = %+v, want the sensor kept with no threshold", rows)
	}
	if len(state.Warnings) != 1 || !hasWarningContaining(state.Warnings, "skipped 2 malformed hwmon readings") {
		t.Errorf("warnings = %v, want one warning counting both", state.Warnings)
	}
}

func TestMalformedLinesAndUnknownAttributes(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		wantRead: {out: strings.Join([]string{
			attr("/sys/class/hwmon/hwmon0/name", "chip"),
			attr("/sys/class/hwmon/hwmon0/temp1_input", "45000"),
			attr("/sys/class/hwmon/hwmon0/temp1_crit_alarm", "1"),
			attr("/sys/class/hwmon/hwmon0/temp1_emergency", "120000"),
			attr("/sys/class/hwmon/hwmon0/temp2_label", "orphan"),
			attr("/sys/class/hwmon/hwmon0/intrusion0_alarm", "1"),
			"no-tab-here",
			"\t42",
		}, "\n")},
	})
	state := readState(t, r)
	if rows := flatten(state.Chips); len(rows) != 1 {
		t.Fatalf("rows = %+v, want the one valid sensor", rows)
	}
	if len(state.Warnings) != 1 || !hasWarningContaining(state.Warnings, "skipped 2 malformed hwmon readings") {
		t.Errorf("warnings = %v, want only the two malformed lines counted", state.Warnings)
	}
}

func TestReadEmptyOutput(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{wantRead: {out: ""}})
	state := readState(t, r)
	if state.Chips == nil || len(state.Chips) != 0 {
		t.Errorf("chips = %v, want a non-nil empty slice", state.Chips)
	}
	if state.Summary != (Summary{}) {
		t.Errorf("summary = %+v, want the zero value", state.Summary)
	}
	if len(state.Warnings) != 1 || state.Warnings[0] != "no hwmon sensors found" {
		t.Errorf("warnings = %v, want exactly the no-sensors warning", state.Warnings)
	}
}

func TestReadCommandFailure(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		wantRead: {err: errors.New("find: permission denied")},
	})
	state := readState(t, r)
	assertCalls(t, r, wantRead)

	if !hasWarningContaining(state.Warnings, wantRead) ||
		!hasWarningContaining(state.Warnings, "permission denied") {
		t.Errorf("warnings = %v, want the command and its error text", state.Warnings)
	}
	if state.Chips == nil || len(state.Chips) != 0 {
		t.Errorf("chips = %v, want a non-nil empty slice", state.Chips)
	}
	if state.Summary != (Summary{}) {
		t.Errorf("summary = %+v, want the zero value", state.Summary)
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
	if state.Source != "hwmon" || !hasWarningContaining(state.Warnings, "runner is nil") {
		t.Fatalf("state = %+v, want an hwmon payload with a runner warning", state)
	}
	if state.Chips == nil {
		t.Error("chips must never be nil")
	}
}

func TestReadContextCanceledBeforeCommand(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	r := newFakeRunner(nil)
	_, err := New().Read(ctx, r, plugin.HostFacts{OSFamily: "linux"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if len(r.callList()) != 0 {
		t.Errorf("calls = %v, want none for a canceled context", r.callList())
	}
}

func TestReadContextCanceledAfterCommand(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	r := newFakeRunner(map[string]fakeResult{wantRead: {out: attr("/sys/class/hwmon/hwmon0/temp1_input", "45000")}})
	r.hook = cancel

	_, err := New().Read(ctx, r, plugin.HostFacts{OSFamily: "linux"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	assertCalls(t, r, wantRead)
}

func TestOrdering(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		wantRead: {out: strings.Join([]string{
			attr("/sys/class/hwmon/hwmon0/name", "chipA"),
			attr("/sys/class/hwmon/hwmon0/temp1_input", "30000"),
			attr("/sys/class/hwmon/hwmon0/temp2_input", "85000"),
			attr("/sys/class/hwmon/hwmon0/temp2_max", "80000"),
			attr("/sys/class/hwmon/hwmon0/temp3_input", "99000"),
			attr("/sys/class/hwmon/hwmon0/temp3_crit", "90000"),
			attr("/sys/class/hwmon/hwmon0/fan1_input", "1000"),
			attr("/sys/class/hwmon/hwmon0/fan2_input", "2000"),
			attr("/sys/class/hwmon/hwmon0/fan2_alarm", "1"),
		}, "\n")},
	})
	rows := flatten(readState(t, r).Chips)
	want := []struct {
		kind   string
		status string
	}{
		{kindTemperature, statusCritical},
		{kindFan, statusWarning},
		{kindTemperature, statusWarning},
		{kindFan, statusOK},
		{kindTemperature, statusOK},
	}
	if len(rows) != len(want) {
		t.Fatalf("rows = %+v, want %d", rows, len(want))
	}
	for i := range want {
		if rows[i].Kind != want[i].kind || rows[i].Status != want[i].status {
			t.Errorf("row %d = %s/%s, want %s/%s", i, rows[i].Kind, rows[i].Status, want[i].kind, want[i].status)
		}
	}
}

func TestOrderingTieBreakers(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		wantRead: {out: strings.Join([]string{
			attr("/sys/class/hwmon/hwmon2/name", "chipB"),
			attr("/sys/class/hwmon/hwmon2/temp1_input", "45000"),
			attr("/sys/class/hwmon/hwmon2/temp1_label", "a"),
			attr("/sys/class/hwmon/hwmon1/name", "chipA"),
			attr("/sys/class/hwmon/hwmon1/temp2_input", "45000"),
			attr("/sys/class/hwmon/hwmon1/temp2_label", "a"),
			attr("/sys/class/hwmon/hwmon1/temp1_input", "45000"),
			attr("/sys/class/hwmon/hwmon1/temp1_label", "a"),
			attr("/sys/class/hwmon/hwmon1/temp3_input", "45000"),
			attr("/sys/class/hwmon/hwmon1/temp3_label", "b"),
		}, "\n")},
	})
	rows := flatten(readState(t, r).Chips)
	got := make([]string, 0, len(rows))
	for _, row := range rows {
		got = append(got, fmt.Sprintf("%s/%s/%s", filepathBase(row.Path), row.Label, row.Path))
	}
	wantPaths := []string{
		"/sys/class/hwmon/hwmon1/temp1_input",
		"/sys/class/hwmon/hwmon1/temp2_input",
		"/sys/class/hwmon/hwmon1/temp3_input",
		"/sys/class/hwmon/hwmon2/temp1_input",
	}
	if len(rows) != len(wantPaths) {
		t.Fatalf("rows = %v, want %d", got, len(wantPaths))
	}
	for i, path := range wantPaths {
		if rows[i].Path != path {
			t.Errorf("row %d path = %s, want %s (order %v)", i, rows[i].Path, path, got)
		}
	}
}

func TestCapKeepsHottest(t *testing.T) {
	lines := make([]string, 0, 600)
	for i := 0; i < 600; i++ {
		value := i
		if i == 599 {
			value = 100000 // the numerically last chip is the hottest
		}
		lines = append(lines, attr(fmt.Sprintf("/sys/class/hwmon/hwmon%d/temp1_input", i), fmt.Sprintf("%d", value)))
		// Every chip from 500 on is at/above its crit threshold and every
		// chip from 300 to 499 at/above its max, so the summary's severity
		// counts cover rows both kept and dropped by the cap.
		switch {
		case i >= 500:
			lines = append(lines, attr(fmt.Sprintf("/sys/class/hwmon/hwmon%d/temp1_crit", i), fmt.Sprintf("%d", value-1)))
		case i >= 300:
			lines = append(lines, attr(fmt.Sprintf("/sys/class/hwmon/hwmon%d/temp1_max", i), fmt.Sprintf("%d", value-1)))
		}
	}
	r := newFakeRunner(map[string]fakeResult{wantRead: {out: strings.Join(lines, "\n")}})
	state := readState(t, r)

	rows := flatten(state.Chips)
	if len(rows) != maxSensors {
		t.Fatalf("rows = %d, want %d", len(rows), maxSensors)
	}
	if rows[0].Path != "/sys/class/hwmon/hwmon599/temp1_input" || rows[0].Value != 100 {
		t.Errorf("first row = %+v, want the hottest sensor kept", rows[0])
	}
	if !state.Summary.Truncated || state.Summary.Sensors != 600 || state.Summary.Temperatures != 600 || state.Summary.Chips != 600 {
		t.Errorf("summary = %+v, want 600 rows over 600 chips and truncated", state.Summary)
	}
	// 100 critical rows (500-599) and 200 warning rows (300-499), counted
	// before the cap even though only some of them are visible.
	if state.Summary.Critical != 100 || state.Summary.Warning != 200 {
		t.Errorf("summary = %+v, want 100 critical and 200 warning", state.Summary)
	}
	if state.Summary.MaxTemperature != 100 {
		t.Errorf("maxTemperature = %v, want 100 (summary over all rows)", state.Summary.MaxTemperature)
	}
	if !hasWarningContaining(state.Warnings, "88 dropped") {
		t.Errorf("warnings = %v, want the truncation warning", state.Warnings)
	}
}

func TestReadDeterministic(t *testing.T) {
	results := map[string]fakeResult{
		wantRead: {out: strings.Join([]string{
			attr("/sys/class/hwmon/hwmon0/name", "chip"),
			attr("/sys/class/hwmon/hwmon0/temp1_input", "45000"),
			attr("/sys/class/hwmon/hwmon0/fan1_input", "1200"),
		}, "\n")},
	}
	first := readState(t, newFakeRunner(results))
	second := readState(t, newFakeRunner(results))
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("payloads differ between identical runs:\nfirst  = %+v\nsecond = %+v", first, second)
	}
}

func TestReadJSONShape(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		wantRead: {out: strings.Join([]string{
			attr("/sys/class/hwmon/hwmon0/name", "chip"),
			attr("/sys/class/hwmon/hwmon0/temp1_input", "45000"),
		}, "\n")},
	})
	state := readState(t, r)
	payload, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	text := string(payload)
	for _, want := range []string{`"source":"hwmon"`, `"chips":[`, `"sensors":[`, `"summary":`, `"critical":0`, `"warning":0`, `"unit":"°C"`} {
		if !strings.Contains(text, want) {
			t.Errorf("payload = %s, want %s", text, want)
		}
	}
	if strings.Contains(text, `"warnings"`) {
		t.Errorf("payload = %s, want warnings omitted when empty", text)
	}

	empty := readState(t, newFakeRunner(map[string]fakeResult{wantRead: {out: ""}}))
	payload, err = json.Marshal(empty)
	if err != nil {
		t.Fatalf("marshal empty: %v", err)
	}
	if !strings.Contains(string(payload), `"chips":[]`) {
		t.Errorf("payload = %s, want chips as [] and never null", payload)
	}
}

func TestParseSensorFile(t *testing.T) {
	tests := []struct {
		base string
		kind string
		key  string
		attr string
		ok   bool
	}{
		{base: "temp1_input", kind: kindTemperature, key: "temp1", attr: "input", ok: true},
		{base: "fan12_max", kind: kindFan, key: "fan12", attr: "max", ok: true},
		{base: "in0_label", kind: kindVoltage, key: "in0", attr: "label", ok: true},
		{base: "power1_crit", kind: kindPower, key: "power1", attr: "crit", ok: true},
		{base: "curr1_alarm", kind: kindCurrent, key: "curr1", attr: "alarm", ok: true},
		{base: "temp1_emergency"},
		{base: "temp1"},
		{base: "temp_input"},
		{base: "temp1input"},
		{base: "intrusion0_alarm"},
		{base: "name"},
		{base: "foo1_input"},
	}
	for _, tc := range tests {
		t.Run(tc.base, func(t *testing.T) {
			def, key, attr, ok := parseSensorFile(tc.base)
			if ok != tc.ok || def.kind != tc.kind || key != tc.key || attr != tc.attr {
				t.Errorf("parseSensorFile(%q) = %q/%q/%q/%v, want %q/%q/%q/%v",
					tc.base, def.kind, key, attr, ok, tc.kind, tc.key, tc.attr, tc.ok)
			}
		})
	}
}

// filepathBase keeps the test independent of path/filepath's full API.
func filepathBase(path string) string {
	return path[strings.LastIndex(path, "/")+1:]
}

package processes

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
	wantProbe = "command -v ps >/dev/null 2>&1"
	wantList  = "ps -eo pid=,ppid=,user=,stat=,pcpu=,pmem=,rss=,vsz=,etimes=,comm= --sort=-pcpu"
	wantLoad  = "cat /proc/loadavg"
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

func TestMeta(t *testing.T) {
	p := New()
	meta := p.Meta()
	if meta.ID != PluginID || meta.Kind != plugin.KindSystem || meta.Name != "processes" ||
		meta.Label != "Processes" || meta.Icon != "memory" || meta.Order != 26 {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if meta.Description != "Running processes with CPU/memory usage, state counts and load average" {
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
	if schema.RootKey != "processes" || schema.Version != "v2" || schema.Description != p.Meta().Description {
		t.Errorf("schema = %+v, want rootKey processes, version v2 and the plugin description", schema)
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

	t.Run("ps present", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{wantProbe: {}})
		det, err := p.Probe(ctx, r, h)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !det.Detected || det.Status != "ONLINE" || det.Details != "procps ps" {
			t.Fatalf("unexpected detection: %+v", det)
		}
		assertCalls(t, r, wantProbe)
	})

	t.Run("ps absent", func(t *testing.T) {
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
		if !strings.Contains(det.Error, "exit status 1") {
			t.Fatalf("error should carry the command failure: %q", det.Error)
		}
	})
}

func TestReadCommandsAndPayload(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		wantList: {out: strings.Join([]string{
			"    1     0 root   Ss    0.5  0.1   2048   8192 90000 systemd",
			" 2345  1234 alice  Rl   50.0  5.5 131072 2097152   120 worker one",
			" 3456  2345 root   Z     0.0  0.0      0       0     5 zombie",
		}, "\n")},
		wantLoad: {out: "1.25 0.75 0.50 2/345 9999\n"},
	})

	state := readState(t, r)
	assertCalls(t, r, wantList, wantLoad)

	if state.Source != "ps" {
		t.Errorf("source = %q, want ps", state.Source)
	}
	if len(state.Warnings) != 0 {
		t.Errorf("warnings = %v, want none", state.Warnings)
	}
	if len(state.Processes) != 3 {
		t.Fatalf("processes = %+v, want three rows", state.Processes)
	}
	top := state.Processes[0]
	if top.PID != 2345 || top.PPID != 1234 || top.User != "alice" || top.Stat != "Rl" || top.State != "running" {
		t.Errorf("top process identity = %+v", top)
	}
	if top.CPUPercent != 50.0 || top.MemPercent != 5.5 {
		t.Errorf("top process percentages = %v/%v", top.CPUPercent, top.MemPercent)
	}
	if top.RSSBytes != 131072*1024 || top.VirtualBytes != 2097152*1024 || top.ElapsedSeconds != 120 {
		t.Errorf("top process sizes = rss %d vsz %d etimes %d", top.RSSBytes, top.VirtualBytes, top.ElapsedSeconds)
	}
	if top.Command != "worker one" {
		t.Errorf("top process command = %q, want the joined comm", top.Command)
	}
	wantSummary := Summary{Total: 3, Running: 1, Sleeping: 1, Zombie: 1, Load1: 1.25, Load5: 0.75, Load15: 0.50}
	if state.Summary != wantSummary {
		t.Errorf("summary = %+v, want %+v", state.Summary, wantSummary)
	}
}

func TestReadPSFailure(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		wantList: {err: errors.New("ps: unrecognized option '--sort'")},
	})
	state := readState(t, r)
	assertCalls(t, r, wantList)

	if !hasWarningContaining(state.Warnings, wantList) ||
		!hasWarningContaining(state.Warnings, "unrecognized option") {
		t.Errorf("warnings = %v, want the command and its error text", state.Warnings)
	}
	if state.Processes == nil || len(state.Processes) != 0 {
		t.Errorf("processes = %v, want a non-nil empty slice", state.Processes)
	}
	if state.Summary != (Summary{}) {
		t.Errorf("summary = %+v, want the zero value", state.Summary)
	}
}

func TestReadLoadFailure(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		wantList: {out: "10 1 bob S 1.0 0.1 1024 2048 30 cmd\n"},
		wantLoad: {err: errors.New("exit status 1")},
	})
	state := readState(t, r)
	assertCalls(t, r, wantList, wantLoad)

	if !hasWarningContaining(state.Warnings, wantLoad) ||
		!hasWarningContaining(state.Warnings, "exit status 1") {
		t.Errorf("warnings = %v, want the load command failure", state.Warnings)
	}
	if len(state.Processes) != 1 || state.Summary.Total != 1 || state.Summary.Sleeping != 1 {
		t.Errorf("processes = %+v, summary = %+v; want the list kept", state.Processes, state.Summary)
	}
	if state.Summary.Load1 != 0 || state.Summary.Load5 != 0 || state.Summary.Load15 != 0 {
		t.Errorf("load = %v/%v/%v, want zeros after a failure", state.Summary.Load1, state.Summary.Load5, state.Summary.Load15)
	}
}

func TestReadMalformedLoad(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		wantList: {out: "10 1 bob S 1.0 0.1 1024 2048 30 cmd\n"},
		wantLoad: {out: "not-a-number\n"},
	})
	state := readState(t, r)
	if !hasWarningContaining(state.Warnings, "malformed /proc/loadavg") {
		t.Errorf("warnings = %v, want a malformed load warning", state.Warnings)
	}
	if len(state.Processes) != 1 {
		t.Errorf("processes = %+v, want the list kept", state.Processes)
	}
}

func TestReadEmptyOutput(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		wantList: {out: ""},
		wantLoad: {out: ""},
	})
	state := readState(t, r)
	if state.Processes == nil || len(state.Processes) != 0 {
		t.Errorf("processes = %v, want a non-nil empty slice", state.Processes)
	}
	if state.Summary != (Summary{}) {
		t.Errorf("summary = %+v, want the zero value", state.Summary)
	}
	if !hasWarningContaining(state.Warnings, "malformed /proc/loadavg") {
		t.Errorf("warnings = %v, want the empty-load warning", state.Warnings)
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
	if state.Source != "ps" || !hasWarningContaining(state.Warnings, "runner is nil") {
		t.Fatalf("state = %+v, want a ps payload with a runner warning", state)
	}
	if state.Processes == nil {
		t.Error("processes must never be nil")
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
	commands := []string{wantList, wantLoad}
	for i := range commands {
		t.Run(fmt.Sprintf("after command %d", i+1), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			r := newFakeRunner(map[string]fakeResult{
				wantList: {out: "10 1 bob S 1.0 0.1 1024 2048 30 cmd\n"},
				wantLoad: {out: "0.1 0.2 0.3 1/10 100\n"},
			})
			seen := 0
			r.hook = func() {
				seen++
				if seen == i+1 {
					cancel()
				}
			}

			_, err := New().Read(ctx, r, plugin.HostFacts{OSFamily: "linux"})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("error = %v, want context.Canceled", err)
			}
			assertCalls(t, r, commands[:i+1]...)
		})
	}
}

func TestReadDeterministic(t *testing.T) {
	results := map[string]fakeResult{
		wantList: {out: strings.Join([]string{
			"2 1 b R 2.0 0.2 10 20 1 two",
			"1 0 a S 2.0 0.2 10 20 1 one",
		}, "\n")},
		wantLoad: {out: "0.5 0.4 0.3 1/2 3\n"},
	}

	first := readState(t, newFakeRunner(results))
	second := readState(t, newFakeRunner(results))
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("payloads differ between identical runs:\nfirst  = %+v\nsecond = %+v", first, second)
	}
}

func TestReadJSONShape(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		wantList: {out: ""},
		wantLoad: {out: "0.1 0.2 0.3 1/2 3\n"},
	})
	state := readState(t, r)
	payload, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	text := string(payload)
	if !strings.Contains(text, `"processes":[]`) {
		t.Errorf("payload = %s, want processes as [] and never null", text)
	}
	if !strings.Contains(text, `"source":"ps"`) {
		t.Errorf("payload = %s, want source ps", text)
	}
	if strings.Contains(text, `"warnings"`) {
		t.Errorf("payload = %s, want warnings omitted when empty", text)
	}
	if state.Summary.Load1 != 0.1 || state.Summary.Load5 != 0.2 || state.Summary.Load15 != 0.3 {
		t.Errorf("summary load = %+v, want the parsed load average", state.Summary)
	}
}

func TestReadCapKeepsHighestCPU(t *testing.T) {
	lines := make([]string, 0, 130)
	for pid := 0; pid < 130; pid++ {
		lines = append(lines, fmt.Sprintf("%d 1 u S %d.0 0.0 1024 2048 10 cmd-%d", pid, 200-pid, pid))
	}
	r := newFakeRunner(map[string]fakeResult{
		wantList: {out: strings.Join(lines, "\n")},
		wantLoad: {out: "1.0 2.0 3.0 1/2 3\n"},
	})
	state := readState(t, r)

	if len(state.Processes) != maxProcesses {
		t.Fatalf("processes = %d, want %d", len(state.Processes), maxProcesses)
	}
	if state.Processes[0].PID != 0 || state.Processes[len(state.Processes)-1].PID != maxProcesses-1 {
		t.Errorf("kept pids = %d..%d, want 0..%d", state.Processes[0].PID, state.Processes[len(state.Processes)-1].PID, maxProcesses-1)
	}
	if !state.Summary.Truncated || state.Summary.Total != 130 {
		t.Errorf("summary = %+v, want 130 rows and truncated", state.Summary)
	}
	if !hasWarningContaining(state.Warnings, "2 dropped") {
		t.Errorf("warnings = %v, want the truncation warning", state.Warnings)
	}
}

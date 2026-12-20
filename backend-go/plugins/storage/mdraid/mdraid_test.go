package mdraid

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
	got := r.callList()
	if strings.Join(got, "|") != strings.Join(want, "|") {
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
	if meta.ID != PluginID || meta.Kind != plugin.KindStorage || meta.Name != "mdraid" ||
		meta.Label != "Software RAID (mdraid)" || meta.Icon != "storage" || meta.Order != 40 {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if meta.Description != "Linux md software RAID array health from /proc/mdstat" {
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
	if got, want := p.CollectionSchedule(), newapi.DefaultScheduleForKind(plugin.KindStorage); got != want {
		t.Errorf("schedule = %+v, want %+v", got, want)
	}
	schema := p.CollectionSchema()
	if schema.RootKey != "arrays" || schema.Version != "v2" {
		t.Errorf("schema = %+v, want rootKey arrays and version v2", schema)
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

	t.Run("mdstat readable", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{"test -r /proc/mdstat": {}})
		det, err := p.Probe(ctx, r, h)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !det.Detected || det.Status != "ONLINE" || det.Details != "/proc/mdstat" {
			t.Fatalf("unexpected detection: %+v", det)
		}
		assertCalls(t, r, "test -r /proc/mdstat")
	})

	t.Run("mdstat missing", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{
			"test -r /proc/mdstat": {err: errors.New("exit status 1")},
		})
		det, err := p.Probe(ctx, r, h)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if det.Detected || det.Status != "UNAVAILABLE" {
			t.Fatalf("unexpected detection: %+v", det)
		}
		if !strings.Contains(det.Error, "/proc/mdstat") || !strings.Contains(det.Error, "exit status 1") {
			t.Fatalf("error should carry the command failure: %q", det.Error)
		}
	})
}

func TestReadHealthyRaid1(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"cat /proc/mdstat": {out: strings.Join([]string{
			"Personalities : [raid1]",
			"md0 : active raid1 sdb1[1] sda1[0]",
			"      976630464 blocks super 1.2 [2/2] [UU]",
			"",
			"unused devices: <none>",
			"",
		}, "\n")},
	})

	state := readState(t, r)
	assertCalls(t, r, "cat /proc/mdstat")
	if state.Source != "mdstat" || len(state.Arrays) != 1 {
		t.Fatalf("state = %+v, want one mdstat array", state)
	}
	if len(state.Warnings) != 0 {
		t.Errorf("unexpected warnings: %v", state.Warnings)
	}
	arr := state.Arrays[0]
	if arr.Name != "md0" || arr.Level != "raid1" {
		t.Errorf("identity = %+v", arr)
	}
	if strings.Join(arr.State, ",") != "active" {
		t.Errorf("state = %v, want [active]", arr.State)
	}
	if arr.RaidDevices != 2 || arr.WorkingDevices != 2 || arr.FailedDevices != 0 ||
		arr.SpareDevices != 0 || arr.Degraded || arr.SizeBlocks != 976630464 || arr.Rebuild != nil {
		t.Errorf("array fields = %+v", arr)
	}
	if len(arr.Devices) != 2 || arr.Devices[0].Device != "sda1" || arr.Devices[0].Slot != 0 ||
		arr.Devices[1].Device != "sdb1" || arr.Devices[1].Slot != 1 {
		t.Errorf("devices not sorted by slot: %+v", arr.Devices)
	}
	if state.Summary != (Summary{Arrays: 1}) {
		t.Errorf("summary = %+v, want one healthy array", state.Summary)
	}
}

func TestReadDegraded(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"cat /proc/mdstat": {out: strings.Join([]string{
			"md2 : active raid1 sda1[0] sdb1[1](F)",
			"      976630464 blocks super 1.2 [2/1] [U_]",
			"",
			"md3 : active raid1 sdc1[0] sdd1[1](F)",
			"      100 blocks super 1.2 [2/2] [UU]",
		}, "\n")},
	})

	state := readState(t, r)
	if len(state.Arrays) != 2 {
		t.Fatalf("arrays = %+v, want two", state.Arrays)
	}
	first := state.Arrays[0]
	if !first.Degraded || first.FailedDevices != 1 || first.WorkingDevices != 1 || first.RaidDevices != 2 {
		t.Errorf("pair-degraded array = %+v", first)
	}
	if !first.Devices[1].Failed {
		t.Errorf("member flags = %+v, want sdb1 failed", first.Devices)
	}
	// WorkingDevices equals RaidDevices here; the failed member alone must
	// mark the array degraded.
	second := state.Arrays[1]
	if !second.Degraded || second.FailedDevices != 1 || second.WorkingDevices != 2 {
		t.Errorf("failed-member array = %+v", second)
	}
	if state.Summary != (Summary{Arrays: 2, Degraded: 2, FailedDevices: 2}) {
		t.Errorf("summary = %+v", state.Summary)
	}
}

func TestReadRaid5Resync(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"cat /proc/mdstat": {out: strings.Join([]string{
			"md1 : active raid5 sdc1[2] sdd1[1] sde1[0]",
			"      2929893888 blocks super 1.2 level 5, 512k chunk, algorithm 2 [3/3] [UUU]",
			"      [=>...................]  resync =  7.9% (231487488/2929893888) finish=123.4min speed=36448K/sec",
		}, "\n")},
	})

	state := readState(t, r)
	if len(state.Arrays) != 1 {
		t.Fatalf("arrays = %+v", state.Arrays)
	}
	arr := state.Arrays[0]
	if arr.Level != "raid5" || arr.SizeBlocks != 2929893888 || arr.RaidDevices != 3 {
		t.Errorf("array = %+v", arr)
	}
	if arr.Rebuild == nil {
		t.Fatal("rebuild = nil, want the resync progress")
	}
	want := Rebuild{Action: "resync", Percent: 7.9, FinishMinutes: 123.4, Speed: "36448K/sec"}
	if *arr.Rebuild != want {
		t.Errorf("rebuild = %+v, want %+v", *arr.Rebuild, want)
	}
	if state.Summary.Rebuilding != 1 || state.Summary.Arrays != 1 {
		t.Errorf("summary = %+v", state.Summary)
	}
}

func TestReadReshapeAndCheck(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"cat /proc/mdstat": {out: strings.Join([]string{
			"md0 : active raid6 sda1[0] sdb1[1]",
			"      1000 blocks super 1.2 [2/2] [UU]",
			"      [===>................]  reshape = 42.5% (425/1000) finish=10.0min speed=1000K/sec",
			"",
			"md1 : active raid1 sdc1[0] sdd1[1]",
			"      2000 blocks super 1.2 [2/2] [UU]",
			"      [==>..................]  check = 12.3% (123/1000) finish=5.5min speed=2000K/sec",
		}, "\n")},
	})

	state := readState(t, r)
	if len(state.Arrays) != 2 || state.Summary.Rebuilding != 2 {
		t.Fatalf("state = %+v, want two rebuilding arrays", state)
	}
	if got := state.Arrays[0].Rebuild; got == nil || got.Action != "reshape" || got.Percent != 42.5 {
		t.Errorf("reshape rebuild = %+v", got)
	}
	if got := state.Arrays[1].Rebuild; got == nil || got.Action != "check" || got.Percent != 12.3 {
		t.Errorf("check rebuild = %+v", got)
	}
}

func TestReadRaid0DefaultsFromMembers(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"cat /proc/mdstat": {out: strings.Join([]string{
			"md0 : active raid0 sdb1[1] sda1[0]",
			"      500 blocks super 1.2 512k chunks",
		}, "\n")},
	})

	state := readState(t, r)
	if len(state.Arrays) != 1 {
		t.Fatalf("arrays = %+v", state.Arrays)
	}
	arr := state.Arrays[0]
	if arr.RaidDevices != 2 || arr.WorkingDevices != 2 || arr.Degraded {
		t.Errorf("array = %+v, want members used as defaults", arr)
	}
	if arr.SizeBlocks != 500 {
		t.Errorf("sizeBlocks = %d, want 500", arr.SizeBlocks)
	}
}

func TestReadSpareAndReplacement(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"cat /proc/mdstat": {out: strings.Join([]string{
			"md0 : active raid0 sda1[0] sdb1[1](S) sdc1[2](R)",
			"      300 blocks 64k chunks",
		}, "\n")},
	})

	state := readState(t, r)
	arr := state.Arrays[0]
	if arr.SpareDevices != 1 || arr.FailedDevices != 0 {
		t.Errorf("counts = %+v, want one spare", arr)
	}
	// The spare is not a raid device, so the default pair excludes it.
	if arr.RaidDevices != 2 || arr.WorkingDevices != 2 {
		t.Errorf("default pair = %d/%d, want 2/2", arr.RaidDevices, arr.WorkingDevices)
	}
	flags := map[string]Member{}
	for _, member := range arr.Devices {
		flags[member.Device] = member
	}
	if !flags["sdb1"].Spare || flags["sdb1"].Replacement {
		t.Errorf("sdb1 = %+v, want spare only", flags["sdb1"])
	}
	if !flags["sdc1"].Replacement || flags["sdc1"].Spare {
		t.Errorf("sdc1 = %+v, want replacement only", flags["sdc1"])
	}
}

func TestReadSortsArraysAndMembers(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"cat /proc/mdstat": {out: strings.Join([]string{
			"md1 : active raid1 sdz1[2] sdy1[2]",
			"      100 blocks [2/2] [UU]",
			"",
			"md0 : active raid1 sdb1[1] sda1[0]",
			"      100 blocks [2/2] [UU]",
		}, "\n")},
	})

	state := readState(t, r)
	if len(state.Arrays) != 2 || state.Arrays[0].Name != "md0" || state.Arrays[1].Name != "md1" {
		t.Fatalf("arrays not sorted by name: %+v", state.Arrays)
	}
	// Equal slots fall back to device name for deterministic order.
	md1 := state.Arrays[1]
	if md1.Devices[0].Device != "sdy1" || md1.Devices[1].Device != "sdz1" {
		t.Errorf("equal-slot members not sorted by name: %+v", md1.Devices)
	}
}

func TestReadArrayCap(t *testing.T) {
	var b strings.Builder
	for i := 0; i < maxArrays+1; i++ {
		fmt.Fprintf(&b, "md%02d : active raid1 sda1[0]\n      100 blocks super 1.2 [1/1] [U]\n\n", i)
	}
	state := readState(t, newFakeRunner(map[string]fakeResult{"cat /proc/mdstat": {out: b.String()}}))

	if len(state.Arrays) != maxArrays {
		t.Fatalf("arrays = %d, want the %d cap", len(state.Arrays), maxArrays)
	}
	if state.Arrays[0].Name != "md00" || state.Arrays[maxArrays-1].Name != "md15" {
		t.Errorf("unexpected capped names: %q..%q", state.Arrays[0].Name, state.Arrays[maxArrays-1].Name)
	}
	if !hasWarningContaining(state.Warnings, "truncated") {
		t.Errorf("warnings = %v, want a truncation note", state.Warnings)
	}
	if len(state.Warnings) != 1 {
		t.Errorf("warnings = %v, want exactly one truncation note", state.Warnings)
	}
	if state.Summary.Arrays != maxArrays {
		t.Errorf("summary = %+v, want the capped count", state.Summary)
	}
}

func TestReadMemberCap(t *testing.T) {
	var b strings.Builder
	b.WriteString("md0 : active raid1")
	for i := 0; i < maxMembers+1; i++ {
		fmt.Fprintf(&b, " disk%d[%d]", i, i)
	}
	b.WriteString("\n      100 blocks super 1.2\n")
	state := readState(t, newFakeRunner(map[string]fakeResult{"cat /proc/mdstat": {out: b.String()}}))

	if got := len(state.Arrays[0].Devices); got != maxMembers {
		t.Fatalf("members = %d, want the %d cap", got, maxMembers)
	}
	if state.Arrays[0].RaidDevices != maxMembers {
		t.Errorf("default pair = %d, want %d", state.Arrays[0].RaidDevices, maxMembers)
	}
}

func TestReadInvalidDeviceTokens(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"cat /proc/mdstat": {out: strings.Join([]string{
			"md0 : active raid1 bad;dev[0] sda1[1] sdb1[99999999999999999999]",
			"      100 blocks super 1.2 [2/2] [UU]",
		}, "\n")},
	})

	state := readState(t, r)
	arr := state.Arrays[0]
	if len(arr.Devices) != 1 || arr.Devices[0].Device != "sda1" {
		t.Fatalf("devices = %+v, want only the valid member", arr.Devices)
	}
	if !hasWarningContaining(state.Warnings, "bad;dev[0]") {
		t.Errorf("warnings = %v, want the rejected device name", state.Warnings)
	}
	if !hasWarningContaining(state.Warnings, "invalid slot") {
		t.Errorf("warnings = %v, want the overflowed slot", state.Warnings)
	}
}

func TestReadMalformedValues(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"cat /proc/mdstat": {out: strings.Join([]string{
			"Personalities : [raid1]",
			"bitmap : 0/1 pages [4KB], 65536KB chunk",
			"Events : 0",
			"garbage line without colon",
			"  stray continuation before any array",
			"md0 : active raid1 sda1[0]",
			"      99999999999999999999999 blocks super 1.2 [99999999999999999999/2] [UU]",
			"      [=>...]  resync =  1.2.3% finish=1.2.3min speed=12K/sec",
			"      an unrecognized continuation line",
			"unused devices: <none>",
		}, "\n")},
	})

	state := readState(t, r)
	if len(state.Arrays) != 1 {
		t.Fatalf("arrays = %+v, want one", state.Arrays)
	}
	arr := state.Arrays[0]
	if arr.SizeBlocks != 0 {
		t.Errorf("sizeBlocks = %d, want the malformed count skipped", arr.SizeBlocks)
	}
	if arr.RaidDevices != 1 || arr.WorkingDevices != 1 {
		t.Errorf("pair = %d/%d, want defaults from the single member", arr.RaidDevices, arr.WorkingDevices)
	}
	if arr.Rebuild == nil || arr.Rebuild.Action != "resync" || arr.Rebuild.Percent != 0 ||
		arr.Rebuild.FinishMinutes != 0 || arr.Rebuild.Speed != "12K/sec" {
		t.Errorf("rebuild = %+v, want the action and speed kept", arr.Rebuild)
	}
	for _, want := range []string{"block count", "redundancy pair", "progress percent", "finish time"} {
		if !hasWarningContaining(state.Warnings, want) {
			t.Errorf("warnings = %v, want one about %q", state.Warnings, want)
		}
	}
}

func TestReadPendingResync(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"cat /proc/mdstat": {out: "md0 : active raid1 sda1[0] sdb1[1]\n      100 blocks [2/2] [UU]\n      [=]  resync = PENDING\n"},
	})

	state := readState(t, r)
	rebuild := state.Arrays[0].Rebuild
	if rebuild == nil || rebuild.Action != "resync" || rebuild.Percent != 0 {
		t.Fatalf("rebuild = %+v, want a pending resync", rebuild)
	}
	if len(state.Warnings) != 0 {
		t.Errorf("warnings = %v, want none", state.Warnings)
	}
}

func TestReadLevelTokens(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"cat /proc/mdstat": {out: strings.Join([]string{
			"md0 : active linear sda1[0]",
			"      100 blocks",
			"md1 : active multipath sdb1[0]",
			"      200 blocks",
		}, "\n")},
	})

	state := readState(t, r)
	if len(state.Arrays) != 2 || state.Arrays[0].Level != "linear" || state.Arrays[1].Level != "multipath" {
		t.Fatalf("levels = %+v, want linear and multipath", state.Arrays)
	}
}

func TestReadEmptyMdstat(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"cat /proc/mdstat": {out: "Personalities : [raid1] [raid6]\nunused devices: <none>\n"},
	})

	state := readState(t, r)
	if len(state.Arrays) != 0 {
		t.Fatalf("arrays = %+v, want none", state.Arrays)
	}
	if state.Arrays == nil {
		t.Error("arrays should be an empty slice, not nil, for stable JSON")
	}
	if len(state.Warnings) != 0 {
		t.Errorf("warnings = %v, want none", state.Warnings)
	}
	if state.Summary != (Summary{}) {
		t.Errorf("summary = %+v, want zero", state.Summary)
	}
}

func TestReadCommandFailure(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"cat /proc/mdstat": {err: errors.New("cat: /proc/mdstat: Permission denied")},
	})

	state := readState(t, r)
	if len(state.Arrays) != 0 {
		t.Fatalf("arrays = %+v, want none", state.Arrays)
	}
	if !hasWarningContaining(state.Warnings, "Permission denied") {
		t.Errorf("warnings = %v, want the command failure", state.Warnings)
	}
	if state.Summary != (Summary{}) {
		t.Errorf("summary = %+v, want zero", state.Summary)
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
	if len(state.Arrays) != 0 || !hasWarningContaining(state.Warnings, "runner is nil") {
		t.Fatalf("state = %+v, want no arrays and a warning", state)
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

	r := newFakeRunner(map[string]fakeResult{"cat /proc/mdstat": {out: "md0 : active raid1 sda1[0]\n"}})
	r.hook = cancel

	_, err := New().Read(ctx, r, plugin.HostFacts{OSFamily: "linux"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	assertCalls(t, r, "cat /proc/mdstat")
}

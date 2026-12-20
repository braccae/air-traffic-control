package kernel

import (
	"context"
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
	wantProbe            = "test -r /proc/version && test -r /proc/modules"
	wantRelease          = "uname -r"
	wantArch             = "uname -m"
	wantVersion          = "cat /proc/version"
	wantBootID           = "cat /proc/sys/kernel/random/boot_id"
	wantUptime           = "cat /proc/uptime"
	wantCmdline          = "cat /proc/cmdline"
	wantModules          = "cat /proc/modules"
	wantTaint            = "cat /proc/sys/kernel/tainted"
	wantRebootFlag       = "cat /var/run/reboot-required 2>/dev/null || true"
	wantRebootPackages   = "cat /var/run/reboot-required.pkgs 2>/dev/null || true"
	wantInstalledKernels = "ls -1 /boot/vmlinuz-* 2>/dev/null | sort -V 2>/dev/null || true"
)

// readOrder is the exact sequence Read runs its commands in.
var readOrder = []string{
	wantRelease, wantArch, wantVersion, wantBootID, wantUptime, wantCmdline,
	wantModules, wantTaint, wantRebootFlag, wantRebootPackages, wantInstalledKernels,
}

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

// allSources returns a fake result for every Read command, empty unless a test
// overrides an entry.
func allSources(overrides map[string]fakeResult) map[string]fakeResult {
	results := make(map[string]fakeResult, len(readOrder))
	for _, command := range readOrder {
		results[command] = fakeResult{}
	}
	for command, result := range overrides {
		results[command] = result
	}
	return results
}

func TestMeta(t *testing.T) {
	p := New()
	meta := p.Meta()
	if meta.ID != PluginID || meta.Kind != plugin.KindSystem || meta.Name != "kernel" ||
		meta.Label != "Kernel" || meta.Icon != "memory" || meta.Order != 25 {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if meta.Description != "Running kernel, loaded modules, taint, boot cmdline and pending reboot" {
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
	if schema.RootKey != "kernel" || schema.Version != "v2" {
		t.Errorf("schema = %+v, want rootKey kernel and version v2", schema)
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

	t.Run("proc readable", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{wantProbe: {}})
		det, err := p.Probe(ctx, r, h)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !det.Detected || det.Status != "ONLINE" || det.Details != "/proc/version and /proc/modules" {
			t.Fatalf("unexpected detection: %+v", det)
		}
		assertCalls(t, r, wantProbe)
	})

	t.Run("proc unreadable", func(t *testing.T) {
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
	r := newFakeRunner(allSources(map[string]fakeResult{
		wantRelease: {out: "6.12.0-264.28.1.el10_3.x86_64\n"},
		wantArch:    {out: "x86_64\n"},
		wantVersion: {out: "Linux version 6.12.0-264.28.1.el10_3.x86_64 (builder@host) #1 SMP\n"},
		wantBootID:  {out: "0b9c6f3e-1111-2222-3333-444455556666\n"},
		wantUptime:  {out: "206670.84 957881.88\n"},
		wantCmdline: {out: "BOOT_IMAGE=/boot/vmlinuz root=UUID=abc console=tty0\n"},
		wantModules: {out: strings.Join([]string{
			"zfs 1234 2 spl,znvpair Live 0x0000000000000000",
			"spl 100 1 - Live 0x0000000000000000",
			"znvpair 50 1 spl Loading 0x0000000000000000",
		}, "\n")},
		wantTaint:            {out: "0\n"},
		wantInstalledKernels: {out: "/boot/vmlinuz-6.12.0-264.25.1.el10_3.x86_64\n/boot/vmlinuz-6.12.0-264.28.1.el10_3.x86_64\n"},
	}))

	state := readState(t, r)
	assertCalls(t, r, readOrder...)

	if state.Source != "proc" {
		t.Errorf("source = %q, want proc", state.Source)
	}
	if state.Release != "6.12.0-264.28.1.el10_3.x86_64" || state.Arch != "x86_64" {
		t.Errorf("release/arch = %q/%q", state.Release, state.Arch)
	}
	if state.BootID != "0b9c6f3e-1111-2222-3333-444455556666" || state.UptimeSeconds != 206670.84 {
		t.Errorf("boot id/uptime = %q/%v", state.BootID, state.UptimeSeconds)
	}
	if state.Cmdline != "BOOT_IMAGE=/boot/vmlinuz root=UUID=abc console=tty0" || len(state.CmdlineArgs) != 3 {
		t.Errorf("cmdline = %q, args = %v", state.Cmdline, state.CmdlineArgs)
	}
	if len(state.Modules) != 3 || state.Modules[0].Name != "spl" || state.Modules[1].Name != "zfs" {
		t.Fatalf("modules = %+v, want three sorted by name", state.Modules)
	}
	if !reflect.DeepEqual(state.Modules[1].Dependencies, []string{"spl", "znvpair"}) {
		t.Errorf("zfs dependencies = %v", state.Modules[1].Dependencies)
	}
	if state.Modules[0].Dependencies == nil {
		t.Error("dependency slices must never be nil")
	}
	if state.Modules[2].State != "Loading" {
		t.Errorf("znvpair state = %q, want Loading", state.Modules[2].State)
	}
	if state.NewestInstalledKernel != "6.12.0-264.28.1.el10_3.x86_64" || state.KernelUpdatePending {
		t.Errorf("newest/pending = %q/%v, want the running kernel", state.NewestInstalledKernel, state.KernelUpdatePending)
	}
	wantSummary := Summary{Modules: 3}
	if state.Summary != wantSummary {
		t.Errorf("summary = %+v, want %+v", state.Summary, wantSummary)
	}
	if state.CmdlineArgs == nil || state.TaintedFlags == nil || state.RebootPackages == nil || state.BootKernels == nil {
		t.Error("slice fields must never be nil")
	}
}

func TestReadRebootAndTaint(t *testing.T) {
	r := newFakeRunner(allSources(map[string]fakeResult{
		wantRelease:        {out: "6.1.0\n"},
		wantTaint:          {out: "521\n"},
		wantRebootFlag:     {out: "*** System restart required ***\n"},
		wantRebootPackages: {out: "linux-image-6.1.0\nlibc6\n\nsystemd\n"},
		wantInstalledKernels: {out: "/boot/vmlinuz-6.0.5\n" +
			"/boot/vmlinuz-6.1.0\n"},
	}))

	state := readState(t, r)
	if !state.RebootRequired || len(state.RebootPackages) != 3 {
		t.Errorf("reboot = %v, packages = %v", state.RebootRequired, state.RebootPackages)
	}
	if !reflect.DeepEqual(state.TaintedFlags, []string{"proprietary_module", "forced_module_unload", "kernel_warning"}) {
		t.Errorf("taint flags = %v", state.TaintedFlags)
	}
	if state.KernelUpdatePending {
		t.Error("newest installed kernel equals the release, so no update is pending")
	}
	if !state.Summary.Tainted || !state.Summary.RebootRequired || state.Summary.KernelUpdatePending {
		t.Errorf("summary = %+v", state.Summary)
	}

	older := readState(t, newFakeRunner(allSources(map[string]fakeResult{
		wantRelease:          {out: "6.0.5\n"},
		wantInstalledKernels: {out: "/boot/vmlinuz-6.0.5\n/boot/vmlinuz-6.1.0\n"},
	})))
	if !older.KernelUpdatePending || !older.Summary.KernelUpdatePending {
		t.Errorf("pending = %v, summary = %+v; want a pending update", older.KernelUpdatePending, older.Summary)
	}
}

func TestReadSourceFailures(t *testing.T) {
	t.Run("release and modules fail", func(t *testing.T) {
		r := newFakeRunner(allSources(map[string]fakeResult{
			wantRelease: {err: errors.New("boom")},
			wantModules: {err: errors.New("permission denied")},
			wantTaint:   {out: "0\n"},
		}))
		state := readState(t, r)
		if !hasWarningContaining(state.Warnings, "uname -r failed") ||
			!hasWarningContaining(state.Warnings, "cat /proc/modules failed") {
			t.Errorf("warnings = %v, want both command failures", state.Warnings)
		}
		if state.Release != "" || len(state.Modules) != 0 {
			t.Errorf("release/modules = %q/%v, want zero values", state.Release, state.Modules)
		}
		if state.Modules == nil {
			t.Error("modules must stay a non-nil slice after a failure")
		}
	})

	t.Run("every command fails", func(t *testing.T) {
		failure := fakeResult{err: errors.New("boom")}
		results := make(map[string]fakeResult, len(readOrder))
		for _, command := range readOrder {
			results[command] = failure
		}
		state := readState(t, newFakeRunner(results))
		for _, label := range []string{
			"uname -r failed", "uname -m failed", "cat /proc/version failed",
			"cat /proc/sys/kernel/random/boot_id failed", "cat /proc/uptime failed",
			"cat /proc/cmdline failed", "cat /proc/modules failed",
			"cat /proc/sys/kernel/tainted failed", "/var/run/reboot-required failed",
			"/var/run/reboot-required.pkgs failed", "/boot kernel list failed",
		} {
			if !hasWarningContaining(state.Warnings, label) {
				t.Errorf("warnings = %v, want %q", state.Warnings, label)
			}
		}
		if len(state.Warnings) != len(readOrder) {
			t.Errorf("warnings = %d, want one per command", len(state.Warnings))
		}
	})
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
	if state.Source != "proc" || !hasWarningContaining(state.Warnings, "runner is nil") {
		t.Fatalf("state = %+v, want a proc payload with a runner warning", state)
	}
	if state.Modules == nil || state.CmdlineArgs == nil || state.TaintedFlags == nil ||
		state.RebootPackages == nil || state.BootKernels == nil {
		t.Error("slice fields must never be nil")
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
	for i := range readOrder {
		t.Run(fmt.Sprintf("after command %d", i+1), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			r := newFakeRunner(allSources(nil))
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
			assertCalls(t, r, readOrder[:i+1]...)
		})
	}
}

func TestReadDeterministic(t *testing.T) {
	results := allSources(map[string]fakeResult{
		wantRelease: {out: "6.1.0\n"},
		wantModules: {out: "b 2 0 - Live 0x0\na 1 0 b Live 0x0\n"},
		wantTaint:   {out: "3\n"},
		wantUptime:  {out: "10.5 20.0\n"},
		wantCmdline: {out: "quiet root=/dev/sda1\n"},
	})

	first := readState(t, newFakeRunner(results))
	second := readState(t, newFakeRunner(results))
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("payloads differ between identical runs:\nfirst  = %+v\nsecond = %+v", first, second)
	}
}

package cron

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
	wantProbe         = "command -v systemctl >/dev/null 2>&1 || test -r /etc/crontab"
	wantTimers        = "systemctl list-timers --all --no-pager --no-legend 2>/dev/null"
	wantSystemCrontab = "cat /etc/crontab 2>/dev/null"
	wantCronD         = `for f in /etc/cron.d/*; do echo "== $f"; cat "$f"; done 2>/dev/null`
	wantUserCrontab   = "crontab -l 2>/dev/null"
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

// allSources returns a fake result for every Read command, using empty output
// unless a test overrides an entry.
func allSources(overrides map[string]fakeResult) map[string]fakeResult {
	results := map[string]fakeResult{
		wantTimers:        {},
		wantSystemCrontab: {},
		wantCronD:         {},
		wantUserCrontab:   {},
	}
	for command, result := range overrides {
		results[command] = result
	}
	return results
}

func TestMeta(t *testing.T) {
	p := New()
	meta := p.Meta()
	if meta.ID != PluginID || meta.Kind != plugin.KindSystem || meta.Name != "cron" ||
		meta.Label != "Scheduled Jobs" || meta.Icon != "schedule" || meta.Order != 35 {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if meta.Description != "Lists cron entries and systemd timers" {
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
	if schema.RootKey != "cron" || schema.Version != "v2" {
		t.Errorf("schema = %+v, want rootKey cron and version v2", schema)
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

	t.Run("systemctl or crontab present", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{wantProbe: {}})
		det, err := p.Probe(ctx, r, h)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !det.Detected || det.Status != "ONLINE" || det.Details != "systemctl or /etc/crontab" {
			t.Fatalf("unexpected detection: %+v", det)
		}
		assertCalls(t, r, wantProbe)
	})

	t.Run("neither available", func(t *testing.T) {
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
		wantTimers: {out: "Sun 2026-12-20 03:00:00 UTC  1h 2min left  Sat 2026-12-19 03:00:00 UTC  23h ago  logrotate.timer  logrotate.service\n"},
		wantSystemCrontab: {out: strings.Join([]string{
			"SHELL=/bin/sh",
			"17 * * * * root cd / && run-parts --report /etc/cron.hourly",
		}, "\n")},
		wantCronD:       {out: "== /etc/cron.d/sysstat\n*/10 * * * * root /usr/lib/sysstat/sa1 1 1\n"},
		wantUserCrontab: {out: "*/5 * * * * /usr/local/bin/poll\n"},
	}))

	state := readState(t, r)
	assertCalls(t, r, wantTimers, wantSystemCrontab, wantCronD, wantUserCrontab)

	if state.Source != "cron" {
		t.Errorf("source = %q, want cron", state.Source)
	}
	if len(state.Warnings) != 0 {
		t.Errorf("unexpected warnings: %v", state.Warnings)
	}
	if len(state.Timers) != 1 {
		t.Fatalf("timers = %+v, want one", state.Timers)
	}
	wantTimer := Timer{
		Unit:      "logrotate.timer",
		Activates: "logrotate.service",
		Next:      "Sun 2026-12-20 03:00:00 UTC",
		Left:      "1h 2min left",
		Last:      "Sat 2026-12-19 03:00:00 UTC",
		Passed:    "23h ago",
	}
	if state.Timers[0] != wantTimer {
		t.Errorf("timer = %+v, want %+v", state.Timers[0], wantTimer)
	}

	wantJobs := []CronJob{
		{Origin: "/etc/cron.d/sysstat", Line: 1, User: "root", Schedule: "*/10 * * * *", Command: "/usr/lib/sysstat/sa1 1 1"},
		{Origin: "/etc/crontab", Line: 2, User: "root", Schedule: "17 * * * *", Command: "cd / && run-parts --report /etc/cron.hourly"},
		{Origin: "crontab", Line: 1, Schedule: "*/5 * * * *", Command: "/usr/local/bin/poll"},
	}
	if !reflect.DeepEqual(state.CronJobs, wantJobs) {
		t.Errorf("cron jobs = %+v, want %+v", state.CronJobs, wantJobs)
	}
}

func TestReadSourceFailures(t *testing.T) {
	t.Run("systemctl missing", func(t *testing.T) {
		r := newFakeRunner(allSources(map[string]fakeResult{
			wantTimers:      {err: errors.New("systemctl: command not found")},
			wantUserCrontab: {out: "@daily /usr/local/bin/rotate\n"},
		}))
		state := readState(t, r)
		if !hasWarningContaining(state.Warnings, "systemctl list-timers failed") {
			t.Errorf("warnings = %v, want the systemctl failure", state.Warnings)
		}
		if len(state.Timers) != 0 {
			t.Errorf("timers = %+v, want none", state.Timers)
		}
		if len(state.CronJobs) != 1 {
			t.Errorf("cron jobs = %+v, want the other sources kept", state.CronJobs)
		}
	})

	t.Run("crontab denied", func(t *testing.T) {
		r := newFakeRunner(allSources(map[string]fakeResult{
			wantUserCrontab: {err: errors.New("crontab: permission denied")},
		}))
		state := readState(t, r)
		if !hasWarningContaining(state.Warnings, "crontab -l failed") {
			t.Errorf("warnings = %v, want the crontab failure", state.Warnings)
		}
		if !hasWarningContaining(state.Warnings, "no scheduled jobs reported") {
			t.Errorf("warnings = %v, want the empty inventory note", state.Warnings)
		}
	})

	t.Run("all sources empty", func(t *testing.T) {
		state := readState(t, newFakeRunner(allSources(nil)))
		if len(state.Timers) != 0 || len(state.CronJobs) != 0 {
			t.Fatalf("state = %+v, want an empty inventory", state)
		}
		if state.Timers == nil || state.CronJobs == nil {
			t.Error("empty slices must not be nil for stable JSON")
		}
		if len(state.Warnings) != 1 || state.Warnings[0] != "no scheduled jobs reported" {
			t.Errorf("warnings = %v, want exactly the empty inventory note", state.Warnings)
		}
	})

	t.Run("all sources fail", func(t *testing.T) {
		failure := fakeResult{err: errors.New("boom")}
		r := newFakeRunner(map[string]fakeResult{
			wantTimers:        failure,
			wantSystemCrontab: failure,
			wantCronD:         failure,
			wantUserCrontab:   failure,
		})
		state := readState(t, r)
		for _, label := range []string{
			"systemctl list-timers failed", "cat /etc/crontab failed",
			"/etc/cron.d inventory failed", "crontab -l failed",
		} {
			if !hasWarningContaining(state.Warnings, label) {
				t.Errorf("warnings = %v, want %q", state.Warnings, label)
			}
		}
		if !hasWarningContaining(state.Warnings, "no scheduled jobs reported") {
			t.Errorf("warnings = %v, want the empty inventory note", state.Warnings)
		}
	})
}

func TestReadDeterministic(t *testing.T) {
	results := allSources(map[string]fakeResult{
		wantTimers: {out: strings.Join([]string{
			"Sun 2026-12-20 05:00:00 UTC  2h left  n/a  n/a  zeta.timer  zeta.service",
			"Sun 2026-12-20 03:00:00 UTC  1h left  n/a  n/a  alpha.timer  alpha.service",
			"broken timer line",
		}, "\n")},
		wantSystemCrontab: {out: "1 2 3 4 5 root /bin/true\n"},
		wantCronD:         {out: "== /etc/cron.d/a\n@daily root /bin/true\n"},
		wantUserCrontab:   {out: "@reboot /bin/true\n"},
	})

	first := readState(t, newFakeRunner(results))
	second := readState(t, newFakeRunner(results))
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("payloads differ between identical runs:\nfirst  = %+v\nsecond = %+v", first, second)
	}
	if first.Timers[0].Unit != "alpha.timer" || first.Timers[1].Unit != "zeta.timer" {
		t.Errorf("timers = %+v, want sorted by unit", first.Timers)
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
	if len(state.Timers) != 0 || len(state.CronJobs) != 0 || !hasWarningContaining(state.Warnings, "runner is nil") {
		t.Fatalf("state = %+v, want an empty inventory and a warning", state)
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
	commands := []string{wantTimers, wantSystemCrontab, wantCronD, wantUserCrontab}
	for i := range commands {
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
			assertCalls(t, r, commands[:i+1]...)
		})
	}
}

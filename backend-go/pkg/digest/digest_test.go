package digest

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// testNow is the fixed clock every test builds on.
var testNow = time.Date(2026, 1, 8, 12, 0, 0, 0, time.UTC)

func mustBuild(t *testing.T, hosts []Host, alerts []AlertEvent, tasks []Task, opts Options) Report {
	t.Helper()
	report, err := Build(hosts, alerts, tasks, opts)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return report
}

func at(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func ms(t time.Time) int64 { return t.UnixMilli() }

func TestBuildValidation(t *testing.T) {
	tests := []struct {
		name string
		opts Options
		want string
	}{
		{"zero now", Options{Since: testNow.Add(-time.Hour)}, "Now must be set"},
		{"since after now", Options{Since: testNow.Add(time.Hour), Now: testNow}, "must not be after Now"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Build(nil, nil, nil, tt.opts)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Build error = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func TestBuildWindowBoundaries(t *testing.T) {
	since := testNow.Add(-48 * time.Hour)
	alerts := []AlertEvent{
		{ID: 1, RecordedAt: since.Add(-time.Nanosecond).Format(time.RFC3339Nano), Transition: "fired"},
		{ID: 2, RecordedAt: since.Format(time.RFC3339Nano), Transition: "fired"},
		{ID: 3, RecordedAt: testNow.Format(time.RFC3339Nano), Transition: "resolved"},
		{ID: 4, RecordedAt: testNow.Add(time.Nanosecond).Format(time.RFC3339Nano), Transition: "fired"},
	}
	report := mustBuild(t, nil, alerts, nil, Options{Since: since, Now: testNow})

	if report.Alerts.Fired != 1 || report.Alerts.Resolved != 1 {
		t.Fatalf("window counts = fired %d resolved %d, want 1/1", report.Alerts.Fired, report.Alerts.Resolved)
	}
	if len(report.Alerts.Top) != 2 {
		t.Fatalf("len(Top) = %d, want 2", len(report.Alerts.Top))
	}
	if report.Alerts.Top[0].Transition != "resolved" || report.Alerts.Top[1].Transition != "fired" {
		t.Fatalf("Top transitions = %q, %q, want resolved, fired",
			report.Alerts.Top[0].Transition, report.Alerts.Top[1].Transition)
	}
	if report.Alerts.BySeverity[severityUnknown] != 2 {
		t.Fatalf("unknown severity count = %d, want 2", report.Alerts.BySeverity[severityUnknown])
	}
}

func TestBuildNormalization(t *testing.T) {
	ts := func(minutes int) string { return at(testNow.Add(-time.Duration(minutes) * time.Minute)) }
	alerts := []AlertEvent{
		{ID: 1, RecordedAt: ts(4), Transition: "FIRED", Severity: "CRITICAL"},
		{ID: 2, RecordedAt: ts(3), Transition: " resolved ", Severity: "Warning"},
		{ID: 3, RecordedAt: ts(2), Transition: "acked", Severity: "info"},
		{ID: 4, RecordedAt: ts(1), Transition: "", Severity: "bogus"},
	}
	report := mustBuild(t, nil, alerts, nil, Options{Since: testNow.Add(-time.Hour), Now: testNow})

	wantSeverity := map[string]int{"critical": 1, "warning": 1, "info": 1, "unknown": 1}
	if !reflect.DeepEqual(report.Alerts.BySeverity, wantSeverity) {
		t.Fatalf("BySeverity = %v, want %v", report.Alerts.BySeverity, wantSeverity)
	}
	wantTransitions := []string{"unknown", "unknown", "resolved", "fired"}
	gotTransitions := make([]string, 0, len(report.Alerts.Top))
	for _, a := range report.Alerts.Top {
		gotTransitions = append(gotTransitions, a.Transition)
	}
	if !reflect.DeepEqual(gotTransitions, wantTransitions) {
		t.Fatalf("Top transitions = %v, want %v", gotTransitions, wantTransitions)
	}
	if report.Alerts.Top[3].Severity != severityCritical || report.Alerts.Top[2].Severity != severityWarning {
		t.Fatalf("Top severities = %q, %q", report.Alerts.Top[3].Severity, report.Alerts.Top[2].Severity)
	}
}

func TestBuildCurrentlyFiring(t *testing.T) {
	early := testNow.Add(-10 * time.Hour)
	late := testNow.Add(-5 * time.Hour)
	event := func(id int64, when time.Time, transition, host, severity string) AlertEvent {
		return AlertEvent{
			ID: id, RecordedAt: at(when), Transition: transition, Severity: severity,
			HostID: host, Hostname: "host-" + host, Kind: "k", Source: "s", Message: transition,
		}
	}
	alerts := []AlertEvent{
		// a: fired then resolved -> cleared.
		event(1, early, "fired", "a", "critical"),
		event(2, late, "resolved", "a", "critical"),
		// b: fired twice -> still firing.
		event(3, early, "fired", "b", "critical"),
		event(4, late, "fired", "b", "critical"),
		// c: same timestamp, higher ID wins -> fired.
		event(5, late, "resolved", "c", "warning"),
		event(6, late, "fired", "c", "warning"),
		// d: same timestamp, higher ID wins -> resolved.
		event(8, late, "fired", "d", "warning"),
		event(9, late, "resolved", "d", "warning"),
		// e: unknown latest transition -> not firing.
		event(10, late, "acked", "e", "critical"),
		// f/g: firing with info and unknown severities (rank coverage).
		event(11, late, "fired", "f", "info"),
		event(12, late, "fired", "g", "weird"),
	}
	report := mustBuild(t, nil, alerts, nil, Options{Since: testNow.Add(-24 * time.Hour), Now: testNow})
	if report.Alerts.Firing != 4 {
		t.Fatalf("Firing = %d, want 4", report.Alerts.Firing)
	}
	// Only critical/warning firing alerts become attention entries.
	for _, a := range report.Attention {
		if a.Severity != severityCritical && a.Severity != severityWarning {
			t.Fatalf("attention alert severity = %q, want critical or warning", a.Severity)
		}
	}
	if len(report.Attention) != 2 {
		t.Fatalf("len(Attention) = %d, want 2", len(report.Attention))
	}
	// Critical before warning, then hostname.
	if report.Attention[0].Severity != severityCritical || report.Attention[0].Host != "host-b" {
		t.Fatalf("Attention[0] = %+v, want critical host-b", report.Attention[0])
	}
	if report.Attention[1].Severity != severityWarning || report.Attention[1].Host != "host-c" {
		t.Fatalf("Attention[1] = %+v, want warning host-c", report.Attention[1])
	}
	if report.Attention[1].Ref != "k:c:s" {
		t.Fatalf("alert ref = %q, want k:c:s", report.Attention[1].Ref)
	}
}

func TestBuildMalformedAlert(t *testing.T) {
	alerts := []AlertEvent{
		{ID: 1, RecordedAt: "not-a-time", Transition: "fired"},
		{ID: 2, RecordedAt: at(testNow), Transition: "fired"},
	}
	report := mustBuild(t, nil, alerts, nil, Options{Since: testNow.Add(-time.Hour), Now: testNow})
	if report.SkippedAlerts != 1 {
		t.Fatalf("SkippedAlerts = %d, want 1", report.SkippedAlerts)
	}
	if len(report.Alerts.Top) != 1 || report.Alerts.Fired != 1 {
		t.Fatalf("Top = %d, Fired = %d, want 1/1", len(report.Alerts.Top), report.Alerts.Fired)
	}
}

func TestBuildHosts(t *testing.T) {
	hosts := []Host{
		{ID: "b", Name: "beta", Status: "online", UpdatedAt: ms(testNow)},
		{ID: "a", Name: "alpha", Status: "offline", UpdatedAt: ms(testNow.Add(-7 * 24 * time.Hour))},
		{ID: "c", Name: "gamma", Status: "degraded", UpdatedAt: ms(testNow.Add(-7*24*time.Hour - time.Millisecond))},
		{ID: "d", Name: "delta", Status: "unmonitored", UpdatedAt: ms(testNow.Add(-8 * 24 * time.Hour))},
		{ID: "e", Name: "epsilon", Status: "", UpdatedAt: ms(testNow.Add(-8 * 24 * time.Hour))},
	}
	report := mustBuild(t, hosts, nil, nil, Options{Since: testNow.Add(-time.Hour), Now: testNow})

	if report.Hosts.Total != 5 || report.Hosts.Online != 1 || report.Hosts.NotOnline != 4 {
		t.Fatalf("host counts = %+v, want total 5 online 1 notOnline 4", report.Hosts)
	}
	wantStale := []string{"d", "e", "c"}
	gotStale := make([]string, 0, len(report.Hosts.Stale))
	for _, h := range report.Hosts.Stale {
		gotStale = append(gotStale, h.ID)
	}
	if !reflect.DeepEqual(gotStale, wantStale) {
		t.Fatalf("stale IDs = %v, want %v (exactly 7d is not stale, oldest first, ID tiebreak)", gotStale, wantStale)
	}
	if report.Hosts.Stale[0].UpdatedAt != at(testNow.Add(-8*24*time.Hour)) {
		t.Fatalf("stale updatedAt = %q", report.Hosts.Stale[0].UpdatedAt)
	}

	capped := mustBuild(t, hosts, nil, nil, Options{Since: testNow.Add(-time.Hour), Now: testNow, MaxItems: 2})
	if len(capped.Hosts.Stale) != 2 || capped.Hosts.Stale[0].ID != "d" || capped.Hosts.Stale[1].ID != "e" {
		t.Fatalf("capped stale = %+v, want d, e", capped.Hosts.Stale)
	}
}

func TestBuildTasks(t *testing.T) {
	local := func(t time.Time) string { return t.In(time.Local).Format(taskStartLayout) }
	since := testNow.Add(-time.Hour)
	tasks := []Task{
		// Exactly 24h: not stuck.
		{ID: "t1", StartTime: local(testNow.Add(-24 * time.Hour)), Status: "RUNNING", Description: "run"},
		// One second past 24h: stuck.
		{ID: "t2", StartTime: local(testNow.Add(-24*time.Hour - time.Second)), Status: "pending", Description: "pend"},
		// Oldest stuck.
		{ID: "t3", StartTime: local(testNow.Add(-25 * time.Hour)), Status: "queued", Description: "queue"},
		// Active with unreadable start: skipped.
		{ID: "t4", StartTime: "garbage", Status: "running", Description: "bad"},
		// Completed with unreadable start: not parsed, not skipped.
		{ID: "t5", StartTime: "garbage", Status: "completed", Description: "done"},
		// Failed at exactly Now, Since and outside the window.
		{ID: "t6", StartTime: local(testNow), Status: "failed", UpdatedAt: ms(testNow)},
		{ID: "t7", StartTime: local(testNow), Status: "failed", UpdatedAt: ms(since)},
		{ID: "t8", StartTime: local(testNow), Status: "failed", UpdatedAt: ms(testNow.Add(time.Millisecond))},
	}
	report := mustBuild(t, nil, nil, tasks, Options{Since: since, Now: testNow})

	if report.Tasks.Running != 2 {
		t.Fatalf("Running = %d, want 2", report.Tasks.Running)
	}
	if report.Tasks.Failed != 3 {
		t.Fatalf("Failed = %d, want 3", report.Tasks.Failed)
	}
	if report.Tasks.FailedInWindow != 2 {
		t.Fatalf("FailedInWindow = %d, want 2", report.Tasks.FailedInWindow)
	}
	if report.SkippedTasks != 1 {
		t.Fatalf("SkippedTasks = %d, want 1", report.SkippedTasks)
	}
	gotStuck := make([]string, 0, len(report.Tasks.Stuck))
	for _, s := range report.Tasks.Stuck {
		gotStuck = append(gotStuck, s.ID)
	}
	if want := []string{"t3", "t2"}; !reflect.DeepEqual(gotStuck, want) {
		t.Fatalf("stuck IDs = %v, want %v (oldest first)", gotStuck, want)
	}
	parsed, err := time.ParseInLocation(taskStartLayout, local(testNow.Add(-25*time.Hour)), time.Local)
	if err != nil {
		t.Fatalf("parse expected start: %v", err)
	}
	wantStarted := parsed.UTC().Format(time.RFC3339)
	if report.Tasks.Stuck[0].StartedAt != wantStarted {
		t.Fatalf("startedAt = %q, want %q", report.Tasks.Stuck[0].StartedAt, wantStarted)
	}
}

func TestBuildMaxItems(t *testing.T) {
	hosts := make([]Host, 0, 3)
	for i, id := range []string{"h1", "h2", "h3"} {
		hosts = append(hosts, Host{ID: id, Name: id, Status: "offline", UpdatedAt: ms(testNow.Add(-time.Duration(8+i) * 24 * time.Hour))})
	}
	alerts := make([]AlertEvent, 0, 5)
	for i := 1; i <= 5; i++ {
		alerts = append(alerts, AlertEvent{ID: int64(i), RecordedAt: at(testNow.Add(-time.Duration(i) * time.Minute)), Transition: "fired", Severity: "critical"})
	}
	tasks := make([]Task, 0, 3)
	for i, id := range []string{"t1", "t2", "t3"} {
		tasks = append(tasks, Task{ID: id, StartTime: testNow.Add(-time.Duration(25+i) * time.Hour).In(time.Local).Format(taskStartLayout), Status: "running"})
	}
	opts := Options{Since: testNow.Add(-time.Hour), Now: testNow}

	if got := mustBuild(t, nil, nil, nil, opts).MaxItems; got != 20 {
		t.Fatalf("MaxItems(0) = %d, want 20", got)
	}
	opts.MaxItems = 500
	if got := mustBuild(t, nil, nil, nil, opts).MaxItems; got != 100 {
		t.Fatalf("MaxItems(500) = %d, want 100", got)
	}

	opts.MaxItems = 2
	report := mustBuild(t, hosts, alerts, tasks, opts)
	if len(report.Alerts.Top) != 2 || len(report.Hosts.Stale) != 2 || len(report.Tasks.Stuck) != 2 {
		t.Fatalf("capped lengths = top %d stale %d stuck %d, want 2/2/2",
			len(report.Alerts.Top), len(report.Hosts.Stale), len(report.Tasks.Stuck))
	}
	// 3 hosts + 1 firing critical alert (all five events share one
	// host/kind/source group, so only the latest is firing) + 3 stuck tasks.
	if len(report.Attention) != 2 || report.HiddenAttention != 5 {
		t.Fatalf("attention = %d entries, hidden %d, want 2 and 5", len(report.Attention), report.HiddenAttention)
	}
	if report.Alerts.Top[0].RecordedAt != at(testNow.Add(-time.Minute)) {
		t.Fatalf("Top[0] = %q, want the newest event", report.Alerts.Top[0].RecordedAt)
	}
}

func TestBuildDeterministic(t *testing.T) {
	hosts := []Host{
		{ID: "h1", Name: "one", Status: "offline", UpdatedAt: ms(testNow.Add(-8 * 24 * time.Hour))},
		{ID: "h2", Name: "two", Status: "online", UpdatedAt: ms(testNow)},
	}
	alerts := []AlertEvent{
		{ID: 1, RecordedAt: at(testNow.Add(-2 * time.Hour)), Transition: "fired", HostID: "h1", Hostname: "one", Severity: "critical", Kind: "k", Source: "s"},
		{ID: 2, RecordedAt: at(testNow.Add(-time.Hour)), Transition: "resolved", HostID: "h1", Hostname: "one", Severity: "warning", Kind: "k", Source: "s"},
	}
	tasks := []Task{
		{ID: "t1", StartTime: testNow.Add(-25 * time.Hour).In(time.Local).Format(taskStartLayout), Status: "running", Description: "run"},
		{ID: "t2", StartTime: testNow.Add(-26 * time.Hour).In(time.Local).Format(taskStartLayout), Status: "queued", Description: "queue"},
	}
	opts := Options{Since: testNow.Add(-48 * time.Hour), Now: testNow}

	want := mustBuild(t, hosts, alerts, tasks, opts)
	again := mustBuild(t, hosts, alerts, tasks, opts)
	if !reflect.DeepEqual(want, again) {
		t.Fatal("two builds of the same input differ")
	}

	shuffled := mustBuild(t, reversed(hosts), reversed(alerts), reversed(tasks), opts)
	if !reflect.DeepEqual(want, shuffled) {
		t.Fatalf("reversed inputs produced a different report:\nwant %+v\ngot  %+v", want, shuffled)
	}
}

func TestBuildEmpty(t *testing.T) {
	report := mustBuild(t, nil, nil, nil, Options{Since: testNow.Add(-168 * time.Hour), Now: testNow})

	if report.Alerts.Top == nil || report.Hosts.Stale == nil || report.Tasks.Stuck == nil || report.Attention == nil {
		t.Fatal("empty report contains a nil slice")
	}
	if len(report.Alerts.BySeverity) != 4 {
		t.Fatalf("BySeverity = %v, want all four keys", report.Alerts.BySeverity)
	}
	for _, severity := range severityOrder {
		if _, ok := report.Alerts.BySeverity[severity]; !ok {
			t.Fatalf("BySeverity missing %q", severity)
		}
	}
	if report.Alerts.Fired != 0 || report.Alerts.Resolved != 0 || report.Alerts.Firing != 0 ||
		report.Hosts.Total != 0 || report.Tasks.Failed != 0 || report.SkippedAlerts != 0 ||
		report.SkippedTasks != 0 || report.HiddenAttention != 0 {
		t.Fatalf("empty report has non-zero counts: %+v", report)
	}
	if report.WindowHours != 168 || report.MaxItems != 20 {
		t.Fatalf("WindowHours = %d, MaxItems = %d, want 168, 20", report.WindowHours, report.MaxItems)
	}
	if report.Since != at(testNow.Add(-168*time.Hour)) || report.GeneratedAt != at(testNow) {
		t.Fatalf("Since/GeneratedAt = %q/%q", report.Since, report.GeneratedAt)
	}
}

// reversed returns in in reverse order, used to prove order independence.
func reversed[T any](in []T) []T {
	out := make([]T, len(in))
	for i := range in {
		out[i] = in[len(in)-1-i]
	}
	return out
}

package digest

import (
	"reflect"
	"testing"
	"time"
)

// alertRefs returns the refs of the alert attention entries, in order. The
// firing comparator's only observable effect is the order of these entries.
func alertRefs(attention []Attention) []string {
	refs := make([]string, 0, len(attention))
	for _, a := range attention {
		if a.Kind == AttentionAlert {
			refs = append(refs, a.Ref)
		}
	}
	return refs
}

// TestBuildFiringComparatorArms drives every tie-break arm of the firing-alert
// comparator (digest.go:322-337). Each case has two firing events that share
// every earlier field and differ in the arm under test; the later fields are
// ordered against it, so a comparator that fell through would produce the
// opposite order. Both input orders must yield the same result, proving the
// order is total rather than input-order dependent.
func TestBuildFiringComparatorArms(t *testing.T) {
	base := AlertEvent{
		RecordedAt: at(testNow.Add(-time.Hour)),
		Transition: "fired",
		Severity:   severityCritical,
		HostID:     "host-1",
		Hostname:   "alpha",
		Kind:       "kind",
		Source:     "source",
		Message:    "m",
	}
	with := func(mutate func(*AlertEvent)) AlertEvent {
		e := base
		mutate(&e)
		return e
	}
	cases := []struct {
		name string
		a, b AlertEvent
	}{
		{
			// Hostname decides before the (oppositely ordered) host ID.
			name: "hostname",
			a:    with(func(e *AlertEvent) { e.ID = 1; e.Hostname = "alpha"; e.HostID = "host-2" }),
			b:    with(func(e *AlertEvent) { e.ID = 2; e.Hostname = "beta"; e.HostID = "host-1" }),
		},
		{
			// Kind decides before the (oppositely ordered) source.
			name: "kind",
			a:    with(func(e *AlertEvent) { e.ID = 1; e.Kind = "kind-a"; e.Source = "source-z" }),
			b:    with(func(e *AlertEvent) { e.ID = 2; e.Kind = "kind-b"; e.Source = "source-a" }),
		},
		{
			// Source is the last field before the ID tie-break.
			name: "source",
			a:    with(func(e *AlertEvent) { e.ID = 1; e.Source = "source-a" }),
			b:    with(func(e *AlertEvent) { e.ID = 2; e.Source = "source-b" }),
		},
		{
			// Host ID is the final tie-break.
			name: "host id",
			a:    with(func(e *AlertEvent) { e.ID = 1; e.HostID = "host-1" }),
			b:    with(func(e *AlertEvent) { e.ID = 2; e.HostID = "host-2" }),
		},
	}
	opts := Options{Since: testNow.Add(-24 * time.Hour), Now: testNow}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := []string{
				tc.a.Kind + ":" + tc.a.HostID + ":" + tc.a.Source,
				tc.b.Kind + ":" + tc.b.HostID + ":" + tc.b.Source,
			}
			for _, input := range [][]AlertEvent{{tc.a, tc.b}, {tc.b, tc.a}} {
				report := mustBuild(t, nil, input, nil, opts)
				if report.Alerts.Firing != 2 {
					t.Fatalf("Firing = %d, want 2", report.Alerts.Firing)
				}
				if got := alertRefs(report.Attention); !reflect.DeepEqual(got, want) {
					t.Fatalf("attention refs = %v, want %v", got, want)
				}
			}
		})
	}
}

// TestBuildStuckTieBreakByID covers the stuck comparator's ID tie-break
// (digest.go:412): two active tasks started at the same instant sort by ID.
func TestBuildStuckTieBreakByID(t *testing.T) {
	start := testNow.Add(-25 * time.Hour).In(time.Local).Format(taskStartLayout)
	tasks := []Task{
		{ID: "b", StartTime: start, Status: "running", Description: "b"},
		{ID: "a", StartTime: start, Status: "pending", Description: "a"},
	}
	opts := Options{Since: testNow.Add(-time.Hour), Now: testNow}
	for _, input := range [][]Task{tasks, reversed(tasks)} {
		report := mustBuild(t, nil, nil, input, opts)
		got := make([]string, 0, len(report.Tasks.Stuck))
		for _, s := range report.Tasks.Stuck {
			got = append(got, s.ID)
		}
		if want := []string{"a", "b"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("stuck IDs = %v, want %v", got, want)
		}
	}
}

// TestBuildNotOnlineTieBreakByID covers the not-online host comparator's ID
// tie-break (digest.go:442): two hosts with the same name sort by ID.
func TestBuildNotOnlineTieBreakByID(t *testing.T) {
	hosts := []Host{
		{ID: "b", Name: "same", Status: "offline", UpdatedAt: ms(testNow)},
		{ID: "a", Name: "same", Status: "degraded", UpdatedAt: ms(testNow)},
	}
	opts := Options{Since: testNow.Add(-time.Hour), Now: testNow}
	for _, input := range [][]Host{hosts, reversed(hosts)} {
		report := mustBuild(t, input, nil, nil, opts)
		refs := make([]string, 0, len(report.Attention))
		for _, a := range report.Attention {
			if a.Kind == AttentionHost {
				refs = append(refs, a.Ref)
			}
		}
		if want := []string{"a", "b"}; !reflect.DeepEqual(refs, want) {
			t.Fatalf("host attention refs = %v, want %v", refs, want)
		}
	}
}

// TestBuildFailedInWindowTieBreakByID covers the failed-in-window comparator's
// ID tie-break (digest.go:485): two failures with the same timestamp sort by
// ascending ID even though the timestamps sort newest first.
func TestBuildFailedInWindowTieBreakByID(t *testing.T) {
	updated := ms(testNow.Add(-time.Minute))
	tasks := []Task{
		{ID: "b", Status: "failed", UpdatedAt: updated},
		{ID: "a", Status: "failed", UpdatedAt: updated},
	}
	opts := Options{Since: testNow.Add(-time.Hour), Now: testNow}
	for _, input := range [][]Task{tasks, reversed(tasks)} {
		report := mustBuild(t, nil, nil, input, opts)
		refs := make([]string, 0, len(report.Attention))
		for _, a := range report.Attention {
			if a.Kind == AttentionFailed {
				refs = append(refs, a.Ref)
			}
		}
		if want := []string{"a", "b"}; !reflect.DeepEqual(refs, want) {
			t.Fatalf("failed attention refs = %v, want %v", refs, want)
		}
	}
}

// TestBuildUnknownTaskStatus covers normalizeTaskStatus's default arm
// (digest.go:553): an unrecognized status normalizes to unknown, so it is
// counted in no bucket and an unreadable start is not reported as skipped.
func TestBuildUnknownTaskStatus(t *testing.T) {
	if got := normalizeTaskStatus(" Mystery "); got != taskUnknown {
		t.Fatalf("normalizeTaskStatus(Mystery) = %q, want %q", got, taskUnknown)
	}
	tasks := []Task{{ID: "t1", StartTime: "not-a-time", Status: "mystery", Description: "m"}}
	report := mustBuild(t, nil, nil, tasks, Options{Since: testNow.Add(-time.Hour), Now: testNow})
	if report.Tasks.Running != 0 || report.Tasks.Failed != 0 || report.SkippedTasks != 0 || len(report.Tasks.Stuck) != 0 {
		t.Fatalf("unknown status counted somewhere: %+v", report.Tasks)
	}
}

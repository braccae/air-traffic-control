package incidentapi

import (
	"reflect"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/alertsapi"
	"air-traffic-control/backend/pkg/ansqueue"
	"air-traffic-control/backend/pkg/auditapi"
	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/maintenance"
)

var testNow = time.Date(2026, 4, 15, 12, 0, 0, 0, time.UTC)

func ts(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

func TestValidateOptionsRejectsZeroNowAndFutureSince(t *testing.T) {
	if _, err := BuildIncidents(Input{}, Options{Since: testNow}); err == nil {
		t.Fatal("BuildIncidents(zero Now) = nil, want error")
	}
	if _, err := BuildIncidents(Input{}, Options{Now: testNow, Since: testNow.Add(time.Second)}); err == nil {
		t.Fatal("BuildIncidents(Since > Now) = nil, want error")
	}
	if _, _, err := FindIncident(Input{}, Options{}, "abc"); err == nil {
		t.Fatal("FindIncident(zero Now) = nil, want error")
	}
	if _, found, err := FindIncident(Input{}, Options{Now: testNow, Since: testNow.Add(-time.Hour)}, "   "); err != nil || found {
		t.Fatalf("FindIncident(blank id) = (%v, %v), want (false, nil)", found, err)
	}
	if _, err := BuildNotifications(Input{}, Options{}); err == nil {
		t.Fatal("BuildNotifications(zero Now) = nil, want error")
	}
	if _, err := BuildNotifications(Input{}, Options{Now: testNow, Since: testNow.Add(time.Minute)}); err == nil {
		t.Fatal("BuildNotifications(Since > Now) = nil, want error")
	}
}

func TestBuildIncidentsEpisodeLifecycle(t *testing.T) {
	t0 := testNow.Add(-3 * time.Hour)
	input := Input{
		Hosts: []hostcache.NodeRecord{
			{ID: "h1", Name: "alpha", Group: "dc1"},
		},
		Alerts: []alertsapi.HistoryEntry{
			// Episode 1: open -> extra fired -> resolved
			{ID: 1, RecordedAt: ts(t0), Transition: alertsapi.TransitionFired, HostID: "h1", Severity: "warning", Kind: "disk_high", Source: "/var", Message: "Disk 85%"},
			{ID: 2, RecordedAt: ts(t0.Add(10 * time.Minute)), Transition: alertsapi.TransitionFired, HostID: "h1", Severity: "critical", Kind: "disk_high", Source: "/var", Message: "Disk 95%"},
			{ID: 3, RecordedAt: ts(t0.Add(30 * time.Minute)), Transition: alertsapi.TransitionResolved, HostID: "h1", Severity: "info", Kind: "disk_high", Source: "/var", Message: "Disk recovered"},
			// Episode 2: reopened later, still open
			{ID: 4, RecordedAt: ts(t0.Add(2 * time.Hour)), Transition: alertsapi.TransitionFired, HostID: "h1", Severity: "warning", Kind: "disk_high", Source: "/var", Message: "Disk 88% again"},
			// Episode 3: standalone resolved (no prior fired in retention)
			{ID: 5, RecordedAt: ts(t0.Add(90 * time.Minute)), Transition: alertsapi.TransitionResolved, HostID: "h1", Hostname: "alpha", Datacenter: "dc1", Severity: "weird", Kind: "cpu_high", Source: "cpu", Message: ""},
			// Episode 4: old resolved before Since (must be dropped)
			{ID: 6, RecordedAt: ts(testNow.Add(-48 * time.Hour)), Transition: alertsapi.TransitionFired, HostID: "h1", Severity: "critical", Kind: "mem_high", Source: "ram", Message: "Old OOM"},
			{ID: 7, RecordedAt: ts(testNow.Add(-47 * time.Hour)), Transition: alertsapi.TransitionResolved, HostID: "h1", Severity: "info", Kind: "mem_high", Source: "ram", Message: "Old OOM resolved"},
			// Episode 5: old open opened before Since (must be kept because still open)
			{ID: 8, RecordedAt: ts(testNow.Add(-36 * time.Hour)), Transition: alertsapi.TransitionFired, HostID: "h1", Severity: "critical", Kind: "raid_degraded", Source: "md0", Message: "RAID degraded"},
			// Malformed timestamp and future alert
			{ID: 9, RecordedAt: "not-a-timestamp", Transition: alertsapi.TransitionFired, HostID: "h1", Severity: "critical", Kind: "bad", Source: "s", Message: "bad"},
			{ID: 10, RecordedAt: ts(testNow.Add(5 * time.Minute)), Transition: alertsapi.TransitionFired, HostID: "h1", Severity: "critical", Kind: "future", Source: "s", Message: "future"},
		},
	}

	report, err := BuildIncidents(input, Options{Now: testNow, Since: testNow.Add(-24 * time.Hour)})
	if err != nil {
		t.Fatalf("BuildIncidents: %v", err)
	}
	if report.SkippedAlerts != 1 {
		t.Fatalf("SkippedAlerts = %d, want 1", report.SkippedAlerts)
	}
	if report.Totals.Total != 4 || report.Totals.Open != 2 || report.Totals.Resolved != 2 || report.Totals.Critical != 2 || report.Totals.Warning != 1 {
		t.Fatalf("Totals = %+v, want total=4 open=2 resolved=2 critical=2 warning=1", report.Totals)
	}
	if len(report.Incidents) != 4 {
		t.Fatalf("len(Incidents) = %d, want 4", len(report.Incidents))
	}

	// Newest first: Episode 2 (t0+2h) -> Episode 3 (t0+90m) -> Episode 1 (t0+30m) -> Episode 5 (now-36h)
	ep2 := report.Incidents[0]
	if ep2.Status != StatusOpen || ep2.Summary != "Disk 88% again" || ep2.DurationSeconds != 3600 {
		t.Fatalf("ep2 = %+v, want open, summary 'Disk 88%% again', duration 3600", ep2)
	}
	if ep2.Hostname != "alpha" || ep2.Datacenter != "dc1" {
		t.Fatalf("ep2 host fallback = (%q, %q), want (alpha, dc1)", ep2.Hostname, ep2.Datacenter)
	}

	ep3 := report.Incidents[1]
	if ep3.Status != StatusResolved || ep3.Severity != SeverityInfo || ep3.DurationSeconds != 0 || ep3.OpenedAt != ep3.ResolvedAt {
		t.Fatalf("ep3 = %+v, want standalone resolved info incident with 0 duration", ep3)
	}
	if ep3.Summary != "cpu_high resolved" {
		t.Fatalf("ep3.Summary = %q, want fallback title", ep3.Summary)
	}

	ep1 := report.Incidents[2]
	if ep1.Status != StatusResolved || ep1.Severity != SeverityCritical || ep1.DurationSeconds != 1800 || ep1.EventCount != 3 || ep1.Summary != "Disk recovered" {
		t.Fatalf("ep1 = %+v, want resolved critical 1800s 3 events", ep1)
	}
	if ep1.ID == ep2.ID {
		t.Fatalf("reopened episode reused ID %q", ep1.ID)
	}

	ep5 := report.Incidents[3]
	if ep5.Status != StatusOpen || ep5.AlertKind != "raid_degraded" {
		t.Fatalf("ep5 = %+v, want old open raid_degraded kept", ep5)
	}
}

func TestBuildIncidentsDeterministicAcrossPermutations(t *testing.T) {
	t0 := testNow.Add(-2 * time.Hour)
	hosts := []hostcache.NodeRecord{
		{ID: "h1", Name: "alpha", ShortName: "alp", IP: "10.0.0.1", TailscaleIP: "100.64.0.1"},
		{ID: "h2", Name: "beta", ShortName: "bet", IP: "10.0.0.2", TailscaleIP: "100.64.0.2"},
	}
	alerts := []alertsapi.HistoryEntry{
		{ID: 1, RecordedAt: ts(t0), Transition: "fired", HostID: "h1", Hostname: "alpha", Severity: "critical", Kind: "disk", Source: "/"},
		{ID: 2, RecordedAt: ts(t0.Add(20 * time.Minute)), Transition: "resolved", HostID: "h1", Hostname: "alpha", Severity: "info", Kind: "disk", Source: "/"},
		{ID: 3, RecordedAt: ts(t0.Add(5 * time.Minute)), Transition: "fired", HostID: "h2", Hostname: "beta", Severity: "warning", Kind: "cpu", Source: "load"},
	}
	execs := []ansqueue.ExecutionRecord{
		{ID: 10, TaskID: "t1", Title: "Clean tmp", TargetNode: "alpha", TargetHost: "10.0.0.1", Success: true, FinishedAt: t0.Add(10 * time.Minute).UnixMilli()},
		{ID: 11, TaskID: "t2", Title: "Restart svc", TargetNode: "beta", TargetHost: "10.0.0.2", Failed: true, FinishedAt: t0.Add(12 * time.Minute).UnixMilli()},
	}
	audits := []auditapi.Entry{
		{ID: 20, Timestamp: ts(t0.Add(11 * time.Minute)), Actor: "ops", Method: "POST", Path: "/api/nodes/h1/restart", Status: 200},
		{ID: 21, Timestamp: ts(t0.Add(15 * time.Minute)), Actor: "ops", Method: "POST", Path: "/api/queue/execute", Status: 500},
	}
	windows := []maintenance.Window{
		{ID: "w1", HostID: "h1", StartsAt: t0.Add(-5 * time.Minute), EndsAt: t0.Add(25 * time.Minute), Reason: "patching"},
	}

	opts := Options{Now: testNow, Since: testNow.Add(-24 * time.Hour)}
	forward, err := BuildIncidents(Input{Hosts: hosts, Alerts: alerts, Executions: execs, Audits: audits, Maintenance: windows}, opts)
	if err != nil {
		t.Fatalf("forward BuildIncidents: %v", err)
	}

	revHosts := []hostcache.NodeRecord{hosts[1], hosts[0]}
	revAlerts := []alertsapi.HistoryEntry{alerts[2], alerts[1], alerts[0]}
	revExecs := []ansqueue.ExecutionRecord{execs[1], execs[0]}
	revAudits := []auditapi.Entry{audits[1], audits[0]}
	reversed, err := BuildIncidents(Input{Hosts: revHosts, Alerts: revAlerts, Executions: revExecs, Audits: revAudits, Maintenance: windows}, opts)
	if err != nil {
		t.Fatalf("reversed BuildIncidents: %v", err)
	}

	if !reflect.DeepEqual(forward, reversed) {
		t.Fatalf("permutation mismatch:\nforward = %+v\nreversed = %+v", forward, reversed)
	}
	if len(forward.Incidents[0].ID) != 12 {
		t.Fatalf("incident ID %q length = %d, want 12 hex chars", forward.Incidents[0].ID, len(forward.Incidents[0].ID))
	}
}

func TestBuildIncidentsCorrelationBoundariesAndMatching(t *testing.T) {
	opened := testNow.Add(-40 * time.Minute)
	resolved := testNow.Add(-20 * time.Minute)

	hosts := []hostcache.NodeRecord{
		{
			ID: "h1", Name: "Web-01", ShortName: "web",
			IP: "192.168.1.10", TailscaleIP: "100.64.0.10", TailscaleHost: "web-01.ts.net",
		},
		{
			ID: "h10", Name: "Web-10", ShortName: "web10",
			IP: "192.168.1.11", TailscaleIP: "100.64.0.11", TailscaleHost: "web-10.ts.net",
		},
	}

	alerts := []alertsapi.HistoryEntry{
		{ID: 1, RecordedAt: ts(opened), Transition: "fired", HostID: "h1", Hostname: "Web-01", Severity: "info", Kind: "svc", Source: "nginx", Message: "nginx down"},
		{ID: 2, RecordedAt: ts(resolved), Transition: "resolved", HostID: "h1", Hostname: "Web-01", Severity: "info", Kind: "svc", Source: "nginx", Message: "nginx up"},
	}

	execs := []ansqueue.ExecutionRecord{
		// Exact -15m boundary: match by ID (case-insensitive + spaces)
		{ID: 101, TaskID: "t1", Title: "By ID at -15m", TargetNode: "  H1 ", Success: true, FinishedAt: opened.Add(-15 * time.Minute).UnixMilli()},
		// Outside -15m boundary (-15m01s): excluded
		{ID: 102, TaskID: "t2", Title: "Too early", TargetNode: "h1", Success: true, FinishedAt: opened.Add(-15*time.Minute - time.Second).UnixMilli()},
		// Exact +15m boundary: match by Name
		{ID: 103, TaskID: "t3", Title: "By Name at +15m", TargetNode: "web-01", Success: true, FinishedAt: resolved.Add(15 * time.Minute).UnixMilli()},
		// Outside +15m boundary (+15m01s): excluded
		{ID: 104, TaskID: "t4", Title: "Too late", TargetNode: "web-01", Success: true, FinishedAt: resolved.Add(15*time.Minute + time.Second).UnixMilli()},
		// Match by ShortName, using StartedAt fallback when FinishedAt == 0
		{ID: 105, TaskID: "t5", Title: "By ShortName", TargetNode: "WEB", Success: true, StartedAt: opened.Add(1 * time.Minute).UnixMilli()},
		// Match by IP
		{ID: 106, TaskID: "t6", Title: "By IP", TargetHost: "192.168.1.10", Success: true, FinishedAt: opened.Add(2 * time.Minute).UnixMilli()},
		// Match by TailscaleIP
		{ID: 107, TaskID: "t7", Title: "By TS IP", TargetHost: "100.64.0.10", Success: true, FinishedAt: opened.Add(3 * time.Minute).UnixMilli()},
		// Match by TailscaleHost (failed -> bumps severity to warning)
		{ID: 108, TaskID: "t8", Title: "By TS Host", TargetHost: "WEB-01.TS.NET", Failed: true, Error: "rc=1", FinishedAt: opened.Add(4 * time.Minute).UnixMilli()},
		// Match by TargetHost == Name
		{ID: 109, TaskID: "t9", Title: "By Host Name", TargetHost: "web-01", Success: true, FinishedAt: opened.Add(5 * time.Minute).UnixMilli()},
		// Non-matching host h10: excluded
		{ID: 110, TaskID: "t10", Title: "Other host", TargetNode: "h10", TargetHost: "192.168.1.11", Success: true, FinishedAt: opened.Add(6 * time.Minute).UnixMilli()},
		// Non-positive timestamps: skipped
		{ID: 111, TaskID: "t11", Title: "No timestamp", TargetNode: "h1", Success: true, StartedAt: 0, FinishedAt: 0},
	}

	audits := []auditapi.Entry{
		// Exact /nodes/h1 segment -> matches
		{ID: 201, Timestamp: ts(opened.Add(7 * time.Minute)), Actor: "alice", Method: "POST", Path: "/api/nodes/h1", Status: 200},
		// Exact /nodes/h1/restart -> matches
		{ID: 202, Timestamp: ts(opened.Add(8 * time.Minute)), Actor: "alice", Method: "POST", Path: "/api/nodes/h1/restart", Status: 500},
		// /nodes/h10 -> MUST NOT match h1
		{ID: 203, Timestamp: ts(opened.Add(9 * time.Minute)), Actor: "alice", Method: "POST", Path: "/api/nodes/h10/restart", Status: 200},
		// Global prefixes -> match
		{ID: 204, Timestamp: ts(opened.Add(10 * time.Minute)), Actor: "bob", Method: "POST", Path: "/api/alerts/silences", Status: 201},
		{ID: 205, Timestamp: ts(opened.Add(11 * time.Minute)), Actor: "bob", Method: "POST", Path: "/api/alerts/acknowledgments/abc", Status: 200},
		{ID: 206, Timestamp: ts(opened.Add(12 * time.Minute)), Actor: "bob", Method: "POST", Path: "/api/maintenance", Status: 201},
		{ID: 207, Timestamp: ts(opened.Add(13 * time.Minute)), Actor: "bob", Method: "POST", Path: "/api/queue/execute", Status: 200},
		// Unrelated path -> excluded
		{ID: 208, Timestamp: ts(opened.Add(14 * time.Minute)), Actor: "bob", Method: "POST", Path: "/api/vault/secrets", Status: 200},
		// Malformed timestamp -> skipped
		{ID: 209, Timestamp: "invalid", Actor: "bob", Method: "POST", Path: "/api/nodes/h1", Status: 200},
	}

	windows := []maintenance.Window{
		// Started in window, ends in future (> Now): start emitted, end omitted
		{ID: "mw1", HostID: "h1", StartsAt: opened.Add(-10 * time.Minute), EndsAt: testNow.Add(30 * time.Minute), Reason: "upgrade"},
		// Both start and end in window
		{ID: "mw2", HostID: "h1", StartsAt: opened.Add(1 * time.Minute), EndsAt: resolved.Add(5 * time.Minute), Reason: "reboot"},
		// Different host: excluded
		{ID: "mw3", HostID: "h10", StartsAt: opened.Add(1 * time.Minute), EndsAt: resolved.Add(5 * time.Minute), Reason: "other"},
	}

	report, err := BuildIncidents(Input{
		Hosts: hosts, Alerts: alerts, Executions: execs, Audits: audits, Maintenance: windows,
	}, Options{Now: testNow, Since: testNow.Add(-24 * time.Hour)})
	if err != nil {
		t.Fatalf("BuildIncidents: %v", err)
	}
	if len(report.Incidents) != 1 {
		t.Fatalf("len(Incidents) = %d, want 1", len(report.Incidents))
	}

	inc := report.Incidents[0]
	// Failed exec/audit elevates incident severity from info -> warning.
	if inc.Severity != SeverityWarning {
		t.Fatalf("Severity = %q, want warning", inc.Severity)
	}

	gotIDs := make(map[string]TimelineEvent, len(inc.Timeline))
	for _, ev := range inc.Timeline {
		gotIDs[ev.ID] = ev
	}

	wantPresent := []string{
		"alert:1", "alert:2",
		"exec:101", "exec:103", "exec:105", "exec:106", "exec:107", "exec:108", "exec:109",
		"audit:201", "audit:202", "audit:204", "audit:205", "audit:206", "audit:207",
		"maint:mw1:start", "maint:mw2:start", "maint:mw2:end",
	}
	for _, id := range wantPresent {
		if _, ok := gotIDs[id]; !ok {
			t.Errorf("expected timeline event %q to be present", id)
		}
	}

	wantAbsent := []string{
		"exec:102", "exec:104", "exec:110", "exec:111",
		"audit:203", "audit:208", "audit:209",
		"maint:mw1:end", "maint:mw3:start", "maint:mw3:end",
	}
	for _, id := range wantAbsent {
		if _, ok := gotIDs[id]; ok {
			t.Errorf("expected timeline event %q to be absent", id)
		}
	}

	if gotIDs["exec:108"].Severity != SeverityWarning || gotIDs["exec:108"].Status != "failed" {
		t.Errorf("exec:108 = %+v, want warning/failed", gotIDs["exec:108"])
	}
	if gotIDs["audit:202"].Severity != SeverityWarning || gotIDs["audit:201"].Severity != SeverityInfo {
		t.Errorf("audit severities = (%q, %q), want (warning, info)", gotIDs["audit:202"].Severity, gotIDs["audit:201"].Severity)
	}
	if inc.LastEventAt != ts(resolved.Add(15*time.Minute)) {
		t.Errorf("LastEventAt = %q, want %q", inc.LastEventAt, ts(resolved.Add(15*time.Minute)))
	}
	// Verify ascending sort by (Timestamp, ID).
	for i := 1; i < len(inc.Timeline); i++ {
		prev, cur := inc.Timeline[i-1], inc.Timeline[i]
		if prev.Timestamp > cur.Timestamp || (prev.Timestamp == cur.Timestamp && prev.ID >= cur.ID) {
			t.Fatalf("timeline out of order at %d: %+v then %+v", i, prev, cur)
		}
	}
}

func TestBuildIncidentsFiltersLimitsAndFindIncident(t *testing.T) {
	base := testNow.Add(-2 * time.Hour)
	input := Input{
		Alerts: []alertsapi.HistoryEntry{
			{ID: 1, RecordedAt: ts(base), Transition: "fired", HostID: "h1", Hostname: "a", Severity: "critical", Kind: "k1", Source: "s1", Message: "m1"},
			{ID: 2, RecordedAt: ts(base.Add(10 * time.Minute)), Transition: "fired", HostID: "h1", Hostname: "a", Severity: "warning", Kind: "k2", Source: "s2", Message: "m2"},
			{ID: 3, RecordedAt: ts(base.Add(20 * time.Minute)), Transition: "resolved", HostID: "h2", Hostname: "b", Severity: "info", Kind: "k3", Source: "s3", Message: "m3"},
		},
	}

	// Limit=1 truncates incidents slice, but totals reflect all 3 matched episodes.
	report, err := BuildIncidents(input, Options{Now: testNow, Since: testNow.Add(-24 * time.Hour), Limit: 1})
	if err != nil {
		t.Fatalf("BuildIncidents: %v", err)
	}
	if len(report.Incidents) != 1 || report.Totals.Total != 3 || report.Totals.Open != 2 || report.Totals.Resolved != 1 {
		t.Fatalf("limit=1 got len=%d totals=%+v", len(report.Incidents), report.Totals)
	}

	// FindIncident finds the oldest incident even though Limit=1 would drop it.
	wantID := shortHash("h1", "k1", "s1", ts(base))
	foundInc, found, err := FindIncident(input, Options{Now: testNow, Since: testNow.Add(-24 * time.Hour), Limit: 1}, wantID)
	if err != nil || !found || foundInc.ID != wantID {
		t.Fatalf("FindIncident(%q) = (%+v, %v, %v), want found", wantID, foundInc, found, err)
	}
	if _, found, err := FindIncident(input, Options{Now: testNow, Since: testNow.Add(-24 * time.Hour)}, "doesnotexist"); err != nil || found {
		t.Fatalf("FindIncident(missing) = (%v, %v), want (false, nil)", found, err)
	}

	// Filter by host, status, severity.
	filtered, err := BuildIncidents(input, Options{
		Now: testNow, Since: testNow.Add(-24 * time.Hour),
		HostID: "h1", Status: "open", Severity: "warning",
	})
	if err != nil {
		t.Fatalf("filtered BuildIncidents: %v", err)
	}
	if len(filtered.Incidents) != 1 || filtered.Incidents[0].AlertKind != "k2" || filtered.Totals.Total != 1 {
		t.Fatalf("filtered = %+v, want only k2", filtered)
	}
}

func TestBuildNotificationsFiltersSortLimitsAndTotals(t *testing.T) {
	t0 := testNow.Add(-30 * time.Minute)
	input := Input{
		Hosts: []hostcache.NodeRecord{
			{ID: "h1", Name: "alpha", IP: "10.0.0.1"},
		},
		Alerts: []alertsapi.HistoryEntry{
			{ID: 1, RecordedAt: ts(t0), Transition: "fired", HostID: "h1", Hostname: "alpha", Severity: "critical", Kind: "disk", Source: "/", Message: "Disk full"},
			{ID: 2, RecordedAt: ts(testNow.Add(-48 * time.Hour)), Transition: "fired", HostID: "h1", Hostname: "alpha", Severity: "warning", Kind: "old", Source: "/", Message: "Old open alert"},
			{ID: 3, RecordedAt: "bad-ts", Transition: "fired", HostID: "h1", Severity: "critical", Kind: "bad", Source: "/"},
		},
		Executions: []ansqueue.ExecutionRecord{
			{ID: 10, TaskID: "t1", Title: "Clean disk", TargetNode: "alpha", Failed: true, FinishedAt: t0.Add(5 * time.Minute).UnixMilli()},
		},
		Audits: []auditapi.Entry{
			{ID: 20, Timestamp: ts(t0.Add(10 * time.Minute)), Actor: "ops", Method: "POST", Path: "/api/nodes/h1/restart", Status: 200},
		},
		Maintenance: []maintenance.Window{
			{ID: "w1", HostID: "h1", StartsAt: t0.Add(15 * time.Minute), EndsAt: testNow.Add(1 * time.Hour), Reason: "disk swap"},
		},
	}

	// Window is last 1h: 4 events inside window, 2 open incidents (including older open alert).
	report, err := BuildNotifications(input, Options{Now: testNow, Since: testNow.Add(-1 * time.Hour), Limit: 2})
	if err != nil {
		t.Fatalf("BuildNotifications: %v", err)
	}
	if report.SkippedAlerts != 1 {
		t.Fatalf("SkippedAlerts = %d, want 1", report.SkippedAlerts)
	}
	if len(report.Notifications) != 2 {
		t.Fatalf("len(Notifications) = %d, want 2 (capped by Limit)", len(report.Notifications))
	}
	if report.Totals != (NotificationTotals{Total: 4, Critical: 1, Warning: 1, Info: 2, OpenIncidents: 2}) {
		t.Fatalf("Totals = %+v, want {Total:4 Critical:1 Warning:1 Info:2 OpenIncidents:2}", report.Totals)
	}
	// Newest first: maint:w1:start (+15m) then audit:20 (+10m).
	if report.Notifications[0].ID != "maint:w1:start" || report.Notifications[1].ID != "audit:20" {
		t.Fatalf("order = [%s, %s], want [maint:w1:start, audit:20]", report.Notifications[0].ID, report.Notifications[1].ID)
	}

	// Filter by kind, hostId, severity.
	onlyExec, err := BuildNotifications(input, Options{
		Now: testNow, Since: testNow.Add(-1 * time.Hour),
		HostID: "h1", Kind: KindExecution, Severity: SeverityWarning,
	})
	if err != nil {
		t.Fatalf("filtered BuildNotifications: %v", err)
	}
	if len(onlyExec.Notifications) != 1 || onlyExec.Notifications[0].ID != "exec:10" || onlyExec.Totals.Total != 1 {
		t.Fatalf("onlyExec = %+v, want single exec:10", onlyExec)
	}

	// Empty input produces non-nil slices.
	empty, err := BuildNotifications(Input{}, Options{Now: testNow, Since: testNow.Add(-time.Hour), Limit: 999})
	if err != nil {
		t.Fatalf("empty BuildNotifications: %v", err)
	}
	if empty.Notifications == nil || len(empty.Notifications) != 0 {
		t.Fatalf("empty notifications = %#v, want non-nil empty slice", empty.Notifications)
	}
}

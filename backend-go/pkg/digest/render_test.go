package digest

import (
	"strings"
	"testing"
	"time"
)

// markdownFixture exercises every section: a stale offline host, an online
// host, a firing critical alert, a resolved warning, a stuck task and a failed
// task.
func markdownFixture(t *testing.T) Report {
	t.Helper()
	hosts := []Host{
		{ID: "h1", Name: "db1", Status: "offline", UpdatedAt: ms(testNow.Add(-8 * 24 * time.Hour))},
		{ID: "h2", Name: "web1", Status: "online", UpdatedAt: ms(testNow)},
	}
	alerts := []AlertEvent{
		{ID: 2, RecordedAt: at(testNow.Add(-time.Hour)), Transition: "fired", HostID: "h1", Hostname: "db1", Severity: "critical", Kind: "storage", Source: "zfs", Message: "Pool degraded"},
		{ID: 1, RecordedAt: at(testNow.Add(-2 * time.Hour)), Transition: "resolved", HostID: "h2", Hostname: "web1", Severity: "warning", Kind: "ups", Source: "battery", Message: "Battery low"},
	}
	tasks := []Task{
		{ID: "t1", StartTime: testNow.Add(-25 * time.Hour).In(time.Local).Format(taskStartLayout), Status: "running", Description: "Upgrade packages", NodeTarget: "db1", UpdatedAt: ms(testNow)},
		{ID: "t2", StartTime: testNow.In(time.Local).Format(taskStartLayout), Status: "failed", Description: "Apply network", NodeTarget: "web1", UpdatedAt: ms(testNow.Add(-time.Hour))},
	}
	return mustBuild(t, hosts, alerts, tasks, Options{Since: testNow.Add(-48 * time.Hour), Now: testNow})
}

func TestMarkdownExact(t *testing.T) {
	want := `# Weekly digest

Window: 2026-01-06T12:00:00Z to 2026-01-08T12:00:00Z (48h)

## What changed

1 fired, 1 resolved.

By severity: critical 1, warning 1, info 0, unknown 0.

- 2026-01-08T11:00:00Z [critical] storage on db1: Pool degraded (fired)
- 2026-01-08T10:00:00Z [warning] ups on web1: Battery low (resolved)

## What is aging

- Stale host db1 (offline), last updated 2025-12-31T12:00:00Z
- Stuck task t1 on db1 (running since 2026-01-07T11:00:00Z): Upgrade packages

## What needs attention

- WARNING host db1: Host is offline
- CRITICAL alert db1: Pool degraded
- WARNING stuck db1: Upgrade packages
- WARNING failed web1: Apply network

## Fleet

Hosts: 2 total, 1 online, 1 not online.
Tasks: 1 running, 1 failed.
`
	if got := Markdown(markdownFixture(t)); got != want {
		t.Fatalf("Markdown mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestMarkdownEmpty(t *testing.T) {
	got := Markdown(mustBuild(t, nil, nil, nil, Options{Since: testNow.Add(-time.Hour), Now: testNow}))

	for _, line := range []string{"Nothing changed.", "Nothing is aging.", "Nothing needs attention."} {
		if !strings.Contains(got, line) {
			t.Fatalf("empty Markdown missing %q:\n%s", line, got)
		}
	}
	if strings.Contains(got, "- ") {
		t.Fatalf("empty Markdown contains a bullet:\n%s", got)
	}
	if strings.Contains(got, "0 items") {
		t.Fatalf("empty Markdown contains a zero list:\n%s", got)
	}
	if !strings.HasSuffix(got, "Tasks: 0 running, 0 failed.\n") {
		t.Fatalf("empty Markdown fleet tail = %q", got)
	}
}

func TestMarkdownHiddenAttention(t *testing.T) {
	hosts := []Host{
		{ID: "h1", Name: "a", Status: "offline", UpdatedAt: ms(testNow)},
		{ID: "h2", Name: "b", Status: "offline", UpdatedAt: ms(testNow)},
		{ID: "h3", Name: "c", Status: "offline", UpdatedAt: ms(testNow)},
	}
	got := Markdown(mustBuild(t, hosts, nil, nil, Options{Since: testNow.Add(-time.Hour), Now: testNow, MaxItems: 2}))

	if !strings.Contains(got, "(+1 more not shown)") {
		t.Fatalf("Markdown missing the hidden attention line:\n%s", got)
	}
	if bullets := strings.Count(got, "\n- "); bullets != 2 {
		t.Fatalf("attention bullets = %d, want 2:\n%s", bullets, got)
	}
}

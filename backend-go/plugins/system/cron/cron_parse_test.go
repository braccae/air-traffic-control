package cron

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestParseTimers(t *testing.T) {
	out := strings.Join([]string{
		"Sun 2026-12-20 05:00:00 UTC  2h left  Sat 2026-12-19 05:00:00 UTC  22h ago  backup.timer  backup.service",
		"Sun 2026-12-20 03:00:00 UTC  1h 2min left  Sat 2026-12-19 03:00:00 UTC  23h ago  logrotate.timer  logrotate.service",
		"n/a  n/a  n/a  n/a  manual.timer  n/a",
		"garbage without any timer",
		"a  b  c.timer",
		"n/a  n/a  n/a  n/a  only.timer",
	}, "\n")

	timers, warnings := parseTimers(out)
	want := []Timer{
		{Unit: "backup.timer", Activates: "backup.service", Next: "Sun 2026-12-20 05:00:00 UTC", Left: "2h left", Last: "Sat 2026-12-19 05:00:00 UTC", Passed: "22h ago"},
		{Unit: "logrotate.timer", Activates: "logrotate.service", Next: "Sun 2026-12-20 03:00:00 UTC", Left: "1h 2min left", Last: "Sat 2026-12-19 03:00:00 UTC", Passed: "23h ago"},
		{Unit: "manual.timer", Activates: "n/a", Next: "n/a", Left: "n/a", Last: "n/a", Passed: "n/a"},
	}
	if !reflect.DeepEqual(timers, want) {
		t.Errorf("timers = %+v, want %+v", timers, want)
	}
	for _, bad := range []string{"garbage", "c.timer", "only.timer"} {
		if !hasWarningContaining(warnings, bad) {
			t.Errorf("warnings = %v, want one naming %q", warnings, bad)
		}
	}

	warnings = []string{}
	timers = finalizeTimers(timers, &warnings)
	if timers[0].Unit != "backup.timer" || timers[1].Unit != "logrotate.timer" || timers[2].Unit != "manual.timer" {
		t.Errorf("timers = %+v, want sorted by unit", timers)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings = %v, want none under the cap", warnings)
	}
}

func TestFinalizeTimersCap(t *testing.T) {
	timers := make([]Timer, 0, maxTimers+1)
	for i := maxTimers; i >= 0; i-- {
		timers = append(timers, Timer{Unit: fmt.Sprintf("t%02d.timer", i)})
	}
	warnings := []string{}

	got := finalizeTimers(timers, &warnings)
	if len(got) != maxTimers {
		t.Fatalf("timers = %d, want the %d cap", len(got), maxTimers)
	}
	if got[0].Unit != "t00.timer" || got[maxTimers-1].Unit != fmt.Sprintf("t%02d.timer", maxTimers-1) {
		t.Errorf("unexpected capped units: %q..%q", got[0].Unit, got[maxTimers-1].Unit)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "truncated") {
		t.Errorf("warnings = %v, want one truncation note", warnings)
	}
}

func TestParseCronFileSystem(t *testing.T) {
	lines := []string{
		"SHELL=/bin/sh",                  // 1
		"# m h dom mon dow user command", // 2
		"17 * * * * root cd / && run-parts --report /etc/cron.hourly",                        // 3
		"25 6 * * * root test -x /usr/sbin/anacron || ( cd / && run-parts /etc/cron.daily )", // 4
		"@reboot root /usr/local/bin/warmup",                                                 // 5
		"@daily root /usr/local/bin/rotate",                                                  // 6
		"MAILTO=root",                                                                        // 7
		"-*/5 * * * * root /usr/local/bin/noisy",                                             // 8
		"",                                                                                   // 9
		"not a cron line",                                                                    // 10
		"0 0 * * * root",                                                                     // 11
		"0 0 * * *",                                                                          // 12
		"@sometimes root /bin/true",                                                          // 13
	}

	jobs, warnings := parseCronFile(strings.Join(lines, "\n"), "/etc/crontab", true)
	want := []CronJob{
		{Origin: "/etc/crontab", Line: 3, User: "root", Schedule: "17 * * * *", Command: "cd / && run-parts --report /etc/cron.hourly"},
		{Origin: "/etc/crontab", Line: 4, User: "root", Schedule: "25 6 * * *", Command: "test -x /usr/sbin/anacron || ( cd / && run-parts /etc/cron.daily )"},
		{Origin: "/etc/crontab", Line: 5, User: "root", Schedule: "@reboot", Command: "/usr/local/bin/warmup"},
		{Origin: "/etc/crontab", Line: 6, User: "root", Schedule: "@daily", Command: "/usr/local/bin/rotate"},
	}
	if !reflect.DeepEqual(jobs, want) {
		t.Errorf("jobs = %+v, want %+v", jobs, want)
	}
	for _, lineNo := range []int{10, 11, 12, 13} {
		if !hasWarningContaining(warnings, fmt.Sprintf("/etc/crontab:%d:", lineNo)) {
			t.Errorf("warnings = %v, want a file:line note for line %d", warnings, lineNo)
		}
	}
	if len(warnings) != 4 {
		t.Errorf("warnings = %v, want exactly four", warnings)
	}
}

func TestParseCronD(t *testing.T) {
	out := strings.Join([]string{
		"orphan line before any header",
		"== /etc/cron.d/sysstat",
		"# comment",
		"SHELL=/bin/sh",
		"*/10 * * * * root /usr/lib/sysstat/sa1 1 1",
		"== /etc/cron.d/backup",
		"30 2 * * * backup /usr/local/bin/backup.sh --full",
		"broken cron line",
	}, "\n")

	jobs, warnings := parseCronD(out)
	want := []CronJob{
		{Origin: "/etc/cron.d/sysstat", Line: 3, User: "root", Schedule: "*/10 * * * *", Command: "/usr/lib/sysstat/sa1 1 1"},
		{Origin: "/etc/cron.d/backup", Line: 1, User: "backup", Schedule: "30 2 * * *", Command: "/usr/local/bin/backup.sh --full"},
	}
	if !reflect.DeepEqual(jobs, want) {
		t.Errorf("jobs = %+v, want %+v", jobs, want)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "/etc/cron.d/backup:2:") {
		t.Errorf("warnings = %v, want one for the broken line", warnings)
	}
}

func TestParseCronFileUser(t *testing.T) {
	lines := []string{
		"# comment",
		"*/5 * * * * /usr/local/bin/poll",
		"@hourly /usr/local/bin/hourly",
		"@reboot /usr/local/bin/start",
		"0 0 1 1 * /usr/local/bin/yearly",
		"@every 5m /usr/local/bin/bad",
		"0 0 * * *",
	}

	jobs, warnings := parseCronFile(strings.Join(lines, "\n"), "crontab", false)
	want := []CronJob{
		{Origin: "crontab", Line: 2, Schedule: "*/5 * * * *", Command: "/usr/local/bin/poll"},
		{Origin: "crontab", Line: 3, Schedule: "@hourly", Command: "/usr/local/bin/hourly"},
		{Origin: "crontab", Line: 4, Schedule: "@reboot", Command: "/usr/local/bin/start"},
		{Origin: "crontab", Line: 5, Schedule: "0 0 1 1 *", Command: "/usr/local/bin/yearly"},
	}
	if !reflect.DeepEqual(jobs, want) {
		t.Errorf("jobs = %+v, want %+v", jobs, want)
	}
	for _, lineNo := range []int{6, 7} {
		if !hasWarningContaining(warnings, fmt.Sprintf("crontab:%d:", lineNo)) {
			t.Errorf("warnings = %v, want a note for line %d", warnings, lineNo)
		}
	}
}

func TestParseCronEntryEmptyLine(t *testing.T) {
	if _, reason := parseCronEntry("", "x", 1, false); reason != "empty line" {
		t.Errorf("reason = %q, want empty line", reason)
	}
}

func TestFinalizeCronJobsCap(t *testing.T) {
	jobs := make([]CronJob, 0, maxCronJobs+1)
	for i := maxCronJobs; i >= 0; i-- {
		origin := "crontab"
		if i%2 == 0 {
			origin = "/etc/crontab"
		}
		jobs = append(jobs, CronJob{Origin: origin, Line: i, Command: "x"})
	}
	warnings := []string{}

	got := finalizeCronJobs(jobs, &warnings)
	if len(got) != maxCronJobs {
		t.Fatalf("jobs = %d, want the %d cap", len(got), maxCronJobs)
	}
	for i := 1; i < len(got); i++ {
		prev, cur := got[i-1], got[i]
		if prev.Origin > cur.Origin || (prev.Origin == cur.Origin && prev.Line > cur.Line) {
			t.Fatalf("jobs not sorted at %d: %+v then %+v", i, prev, cur)
		}
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "truncated") {
		t.Errorf("warnings = %v, want one truncation note", warnings)
	}
}

func TestTruncateCommand(t *testing.T) {
	short := "/usr/local/bin/backup.sh --full"
	if got := truncateCommand(short); got != short {
		t.Errorf("short command = %q, want it unchanged", got)
	}

	long := strings.Repeat("é", maxCommandLength+1)
	got := truncateCommand(long)
	if utf8.RuneCountInString(got) != maxCommandLength {
		t.Errorf("truncated runes = %d, want %d", utf8.RuneCountInString(got), maxCommandLength)
	}
	if !strings.HasPrefix(long, got) {
		t.Error("truncation should keep a prefix of the command")
	}
}

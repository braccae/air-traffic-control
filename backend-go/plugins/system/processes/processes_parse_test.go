package processes

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func psLine(pid, ppid int, user, stat string, cpu, mem float64, rss, vsz, etimes int64, command string) string {
	return fmt.Sprintf("%d %d %s %s %g %g %d %d %d %s", pid, ppid, user, stat, cpu, mem, rss, vsz, etimes, command)
}

func TestDecodeState(t *testing.T) {
	cases := []struct {
		stat string
		want string
	}{
		{"", "unknown"},
		{"R", "running"},
		{"R+", "running"},
		{"S", "sleeping"},
		{"Sl+", "sleeping"},
		{"D", "disk-sleep"},
		{"Z", "zombie"},
		{"T", "stopped"},
		{"t", "tracing"},
		{"I", "idle"},
		{"X", "dead"},
		{"x", "dead"},
		{"K", "unknown"},
	}
	for _, c := range cases {
		if got := decodeState(c.stat); got != c.want {
			t.Errorf("decodeState(%q) = %q, want %q", c.stat, got, c.want)
		}
	}
}

func TestParseProcessesEmpty(t *testing.T) {
	got, summary, warnings := parseProcesses("")
	if got == nil || len(got) != 0 {
		t.Errorf("processes = %v, want a non-nil empty slice", got)
	}
	if summary != (Summary{}) {
		t.Errorf("summary = %+v, want the zero value", summary)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings = %v, want none", warnings)
	}
}

func TestParseProcessesSingleRow(t *testing.T) {
	got, summary, warnings := parseProcesses("4321 1 root Ss 3.5 0.8 2048 8192 600 foo\n")
	want := []Process{{
		PID:            4321,
		PPID:           1,
		User:           "root",
		Stat:           "Ss",
		State:          "sleeping",
		CPUPercent:     3.5,
		MemPercent:     0.8,
		RSSBytes:       2048 * 1024,
		VirtualBytes:   8192 * 1024,
		ElapsedSeconds: 600,
		Command:        "foo",
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("processes = %+v, want %+v", got, want)
	}
	wantSummary := Summary{Total: 1, Sleeping: 1}
	if summary != wantSummary {
		t.Errorf("summary = %+v, want %+v", summary, wantSummary)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings = %v, want none", warnings)
	}
}

func TestParseProcessesCommandWithSpaces(t *testing.T) {
	got, _, _ := parseProcesses("99 1 bob R 1.0 0.1 10 20 30 my worker\n")
	if len(got) != 1 || got[0].Command != "my worker" {
		t.Errorf("processes = %+v, want the command joined from the remaining fields", got)
	}
}

func TestParseProcessesMalformed(t *testing.T) {
	cases := map[string]string{
		"missing fields": "1 2 root S 0.0 0.0 1 2 3",
		"bad pid":        "x 2 root S 0.0 0.0 1 2 3 cmd",
		"bad ppid":       "1 x root S 0.0 0.0 1 2 3 cmd",
		"bad cpu":        "1 2 root S nope 0.0 1 2 3 cmd",
		"bad mem":        "1 2 root S 0.0 nope 1 2 3 cmd",
		"bad rss":        "1 2 root S 0.0 0.0 nope 2 3 cmd",
		"bad vsz":        "1 2 root S 0.0 0.0 1 nope 3 cmd",
		"bad etimes":     "1 2 root S 0.0 0.0 1 2 nope cmd",
	}
	for name, line := range cases {
		t.Run(name, func(t *testing.T) {
			got, summary, warnings := parseProcesses(line)
			if len(got) != 0 {
				t.Errorf("processes = %+v, want none", got)
			}
			if summary != (Summary{}) {
				t.Errorf("summary = %+v, want the zero value", summary)
			}
			want := []string{"skipped 1 malformed process lines"}
			if !reflect.DeepEqual(warnings, want) {
				t.Errorf("warnings = %v, want %v", warnings, want)
			}
		})
	}
}

func TestParseProcessesMalformedCountedOnce(t *testing.T) {
	lines := []string{
		"1 2 root S 0.0 0.0 1 2 3",
		"x 2 root S 0.0 0.0 1 2 3 cmd",
		"1 2 root S nope 0.0 1 2 3 cmd",
		"7 1 bob R 4.0 0.4 1024 2048 60 good",
	}
	got, summary, warnings := parseProcesses(strings.Join(lines, "\n"))
	if len(got) != 1 || got[0].PID != 7 {
		t.Errorf("processes = %+v, want only the valid row", got)
	}
	if summary.Total != 1 || summary.Running != 1 {
		t.Errorf("summary = %+v, want one running process", summary)
	}
	want := []string{"skipped 3 malformed process lines"}
	if !reflect.DeepEqual(warnings, want) {
		t.Errorf("warnings = %v, want %v", warnings, want)
	}
}

func TestParseProcessesDuplicates(t *testing.T) {
	row := psLine(10, 1, "bob", "S", 1.0, 0.5, 100, 200, 10, "cmd")
	got, summary, warnings := parseProcesses(strings.Join([]string{row, row, row}, "\n"))
	if len(got) != 1 {
		t.Errorf("processes = %+v, want one collapsed row", got)
	}
	if summary.Total != 1 {
		t.Errorf("summary = %+v, want one process", summary)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings = %v, want none", warnings)
	}
}

func TestParseProcessesSorting(t *testing.T) {
	lines := []string{
		psLine(30, 1, "u", "S", 5.0, 1.0, 1, 1, 1, "cpu-tie-mem-low"),
		psLine(20, 1, "u", "S", 5.0, 2.0, 1, 1, 1, "cpu-tie-mem-high-pid-20"),
		psLine(10, 1, "u", "S", 5.0, 2.0, 1, 1, 1, "cpu-tie-mem-high-pid-10"),
		psLine(40, 1, "u", "S", 9.0, 0.1, 1, 1, 1, "highest-cpu"),
		psLine(50, 1, "u", "S", 1.0, 9.9, 1, 1, 1, "lowest-cpu"),
	}
	got, _, _ := parseProcesses(strings.Join(lines, "\n"))
	want := []int{40, 10, 20, 30, 50}
	if len(got) != len(want) {
		t.Fatalf("processes = %+v, want %d rows", got, len(want))
	}
	for i, pid := range want {
		if got[i].PID != pid {
			t.Errorf("row %d pid = %d, want %d (order %v)", i, got[i].PID, pid, want)
		}
	}
}

func TestParseProcessesSummaryCountsEveryState(t *testing.T) {
	lines := []string{
		psLine(1, 0, "u", "R", 0, 0, 0, 0, 0, "running"),
		psLine(2, 0, "u", "S", 0, 0, 0, 0, 0, "sleeping"),
		psLine(3, 0, "u", "Z", 0, 0, 0, 0, 0, "zombie"),
		psLine(4, 0, "u", "T", 0, 0, 0, 0, 0, "stopped"),
		psLine(5, 0, "u", "D", 0, 0, 0, 0, 0, "disk-sleep"),
		psLine(6, 0, "u", "I", 0, 0, 0, 0, 0, "idle"),
		psLine(7, 0, "u", "t", 0, 0, 0, 0, 0, "tracing"),
		psLine(8, 0, "u", "X", 0, 0, 0, 0, 0, "dead"),
		psLine(9, 0, "u", "K", 0, 0, 0, 0, 0, "unknown"),
	}
	_, summary, _ := parseProcesses(strings.Join(lines, "\n"))
	want := Summary{Total: 9, Running: 1, Sleeping: 1, Zombie: 1, Stopped: 1}
	if summary != want {
		t.Errorf("summary = %+v, want %+v", summary, want)
	}
}

func TestParseProcessesTruncation(t *testing.T) {
	// 130 rows in ascending pid order, so the highest-CPU rows (lowest pids)
	// start last in the input: surviving pids prove the sort, not input order.
	lines := make([]string, 0, 130)
	for pid := 129; pid >= 0; pid-- {
		cpu := float64(200 - pid)
		lines = append(lines, psLine(pid, 1, "u", "S", cpu, 0, 1024, 2048, 10, fmt.Sprintf("cmd-%d", pid)))
	}
	got, summary, warnings := parseProcesses(strings.Join(lines, "\n"))

	if len(got) != maxProcesses {
		t.Fatalf("processes = %d, want %d", len(got), maxProcesses)
	}
	for i := range got {
		if got[i].PID != i {
			t.Errorf("row %d pid = %d, want %d (the highest-CPU rows survive)", i, got[i].PID, i)
		}
	}
	wantSummary := Summary{Total: 130, Sleeping: 130, Truncated: true}
	if summary != wantSummary {
		t.Errorf("summary = %+v, want %+v (counted before the cap)", summary, wantSummary)
	}
	want := []string{"process list truncated to 128 entries: 2 dropped"}
	if !reflect.DeepEqual(warnings, want) {
		t.Errorf("warnings = %v, want %v", warnings, want)
	}
}

func TestParseLoadAverage(t *testing.T) {
	cases := []struct {
		name     string
		out      string
		want     [3]float64
		warnings []string
	}{
		{"valid with extra fields", "0.52 0.58 0.59 1/1234 56789\n", [3]float64{0.52, 0.58, 0.59}, nil},
		{"valid bare", "1 2 3", [3]float64{1, 2, 3}, nil},
		{"empty", "", [3]float64{}, []string{"malformed /proc/loadavg: expected at least 3 values"}},
		{"too few values", "0.52 0.58", [3]float64{}, []string{"malformed /proc/loadavg: expected at least 3 values"}},
		{"bad first", "x 0.58 0.59", [3]float64{}, []string{`malformed /proc/loadavg value "x"`}},
		{"bad second", "0.52 x 0.59", [3]float64{}, []string{`malformed /proc/loadavg value "x"`}},
		{"bad third", "0.52 0.58 x", [3]float64{}, []string{`malformed /proc/loadavg value "x"`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			one, five, fifteen, warnings := parseLoadAverage(c.out)
			if one != c.want[0] || five != c.want[1] || fifteen != c.want[2] {
				t.Errorf("load = %v/%v/%v, want %v", one, five, fifteen, c.want)
			}
			if !reflect.DeepEqual(warnings, c.warnings) {
				t.Errorf("warnings = %v, want %v", warnings, c.warnings)
			}
		})
	}
}

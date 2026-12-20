package processes

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

const (
	// maxProcesses bounds the visible list on busy hosts. The summary still
	// counts every row, so truncation never hides load or state totals.
	maxProcesses = 128

	// processFieldCount is the number of ps columns requested by listCommand:
	// pid ppid user stat pcpu pmem rss vsz etimes comm.
	processFieldCount = 10

	// kib is the size of one KiB in bytes; ps prints rss/vsz in KiB.
	kib = 1024
)

// processKey identifies an exact duplicate row. Every parsed field is part of
// the key, so only lines that describe the same process with the same values
// collapse. ps prints one line per process, but defensive deduplication keeps
// the payload stable if a ps implementation repeats a line.
type processKey struct {
	pid     int
	ppid    int
	user    string
	stat    string
	cpu     float64
	mem     float64
	rss     int64
	vsz     int64
	etimes  int64
	command string
}

// parseProcesses parses `ps -eo pid=,...` output into deterministic process
// rows. It returns the visible rows, a summary counted over every unique row
// before the cap, and warnings.
//
// Rules:
//   - blank lines are ignored;
//   - a line with fewer than 10 fields, or with a numeric column that does not
//     parse, is skipped and counted in ONE warning;
//   - the last column (comm) is the join of the remaining fields, because a
//     command name may contain spaces;
//   - exact duplicate rows are collapsed;
//   - rows are sorted by CPU descending, memory descending and PID ascending;
//   - the visible list is capped at maxProcesses, keeping the highest-CPU rows.
func parseProcesses(out string) ([]Process, Summary, []string) {
	processes := make([]Process, 0)
	warnings := make([]string, 0)
	seen := make(map[processKey]bool)
	malformed := 0

	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		// Split into at most 10 logical fields: the first nine are columns and
		// the remainder is the command name.
		fields := strings.Fields(line)
		if len(fields) < processFieldCount {
			malformed++
			continue
		}
		command := strings.Join(fields[processFieldCount-1:], " ")

		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			malformed++
			continue
		}
		ppid, err := strconv.Atoi(fields[1])
		if err != nil {
			malformed++
			continue
		}
		cpu, err := strconv.ParseFloat(fields[4], 64)
		if err != nil {
			malformed++
			continue
		}
		mem, err := strconv.ParseFloat(fields[5], 64)
		if err != nil {
			malformed++
			continue
		}
		rss, err := strconv.ParseInt(fields[6], 10, 64)
		if err != nil {
			malformed++
			continue
		}
		vsz, err := strconv.ParseInt(fields[7], 10, 64)
		if err != nil {
			malformed++
			continue
		}
		etimes, err := strconv.ParseInt(fields[8], 10, 64)
		if err != nil {
			malformed++
			continue
		}

		row := Process{
			PID:            pid,
			PPID:           ppid,
			User:           fields[2],
			Stat:           fields[3],
			State:          decodeState(fields[3]),
			CPUPercent:     cpu,
			MemPercent:     mem,
			RSSBytes:       rss * kib,
			VirtualBytes:   vsz * kib,
			ElapsedSeconds: etimes,
			Command:        command,
		}
		key := processKey{
			pid:     row.PID,
			ppid:    row.PPID,
			user:    row.User,
			stat:    row.Stat,
			cpu:     row.CPUPercent,
			mem:     row.MemPercent,
			rss:     row.RSSBytes,
			vsz:     row.VirtualBytes,
			etimes:  row.ElapsedSeconds,
			command: row.Command,
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		processes = append(processes, row)
	}

	// Summarize before sorting and capping: the summary describes the host,
	// not the visible page.
	summary := summarize(processes)

	sort.SliceStable(processes, func(i, j int) bool {
		a, b := processes[i], processes[j]
		if a.CPUPercent != b.CPUPercent {
			return a.CPUPercent > b.CPUPercent
		}
		if a.MemPercent != b.MemPercent {
			return a.MemPercent > b.MemPercent
		}
		return a.PID < b.PID
	})

	if malformed > 0 {
		warnings = append(warnings, fmt.Sprintf("skipped %d malformed process lines", malformed))
	}
	if len(processes) > maxProcesses {
		dropped := len(processes) - maxProcesses
		processes = processes[:maxProcesses]
		summary.Truncated = true
		warnings = append(warnings, fmt.Sprintf("process list truncated to %d entries: %d dropped", maxProcesses, dropped))
	}
	return processes, summary, warnings
}

// decodeState maps the first letter of the ps stat column to a readable state.
// The raw stat string is kept separately; only the leading letter is decoded.
func decodeState(stat string) string {
	if stat == "" {
		return "unknown"
	}
	switch stat[0] {
	case 'R':
		return "running"
	case 'S':
		return "sleeping"
	case 'D':
		return "disk-sleep"
	case 'Z':
		return "zombie"
	case 'T':
		return "stopped"
	case 't':
		return "tracing"
	case 'I':
		return "idle"
	case 'X', 'x':
		return "dead"
	default:
		return "unknown"
	}
}

// summarize counts every row by decoded state. The load averages are filled in
// later by Read; only the four states the summary exposes are counted.
func summarize(processes []Process) Summary {
	summary := Summary{Total: len(processes)}
	for _, process := range processes {
		switch process.State {
		case "running":
			summary.Running++
		case "sleeping":
			summary.Sleeping++
		case "zombie":
			summary.Zombie++
		case "stopped":
			summary.Stopped++
		}
	}
	return summary
}

// parseLoadAverage reads the 1/5/15 minute load averages from /proc/loadavg.
// Extra fields (running/total processes, last PID) are ignored. A missing or
// malformed value is a warning with zero load, never an error.
func parseLoadAverage(out string) (float64, float64, float64, []string) {
	fields := strings.Fields(out)
	if len(fields) < 3 {
		return 0, 0, 0, []string{"malformed /proc/loadavg: expected at least 3 values"}
	}
	values := [3]float64{}
	for i := range values {
		value, err := strconv.ParseFloat(fields[i], 64)
		if err != nil {
			return 0, 0, 0, []string{fmt.Sprintf("malformed /proc/loadavg value %q", fields[i])}
		}
		values[i] = value
	}
	return values[0], values[1], values[2], nil
}

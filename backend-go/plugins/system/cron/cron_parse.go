package cron

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

const (
	// maxTimers and maxCronJobs bound the payload on busy hosts.
	maxTimers   = 64
	maxCronJobs = 128
	// maxCommandLength bounds a display-only command string.
	maxCommandLength = 200
)

var (
	// columnPattern splits systemctl columns: timestamps contain single
	// spaces, while columns are separated by two or more whitespace.
	columnPattern = regexp.MustCompile(`\s{2,}`)
	// envLinePattern matches cron environment lines such as PATH=... or
	// MAILTO=root, which are not jobs.
	envLinePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\s*=`)
	// macroSchedules is the allowlist of @-macros kept as schedules.
	macroSchedules = map[string]struct{}{
		"@reboot": {}, "@daily": {}, "@weekly": {}, "@monthly": {},
		"@yearly": {}, "@annually": {}, "@midnight": {}, "@hourly": {},
	}
)

// parseTimers parses `systemctl list-timers --all --no-legend` rows. Columns
// are separated by two or more spaces; the token ending in ".timer" is the
// unit and the token after it activates it. Rows that do not parse are skipped
// with a warning, never a panic.
func parseTimers(out string) ([]Timer, []string) {
	timers := make([]Timer, 0)
	warnings := make([]string, 0)
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		tokens := columnPattern.Split(line, -1)
		for i := range tokens {
			tokens[i] = strings.TrimSpace(tokens[i])
		}
		unitIdx := -1
		for i, token := range tokens {
			if strings.HasSuffix(token, ".timer") {
				unitIdx = i
				break
			}
		}
		if unitIdx < 0 {
			warnings = append(warnings, fmt.Sprintf("skipping unparsable timer line %q", line))
			continue
		}
		if unitIdx < 4 || unitIdx+1 >= len(tokens) {
			warnings = append(warnings, fmt.Sprintf("skipping malformed timer line %q", line))
			continue
		}
		timers = append(timers, Timer{
			Unit:      tokens[unitIdx],
			Activates: tokens[unitIdx+1],
			Next:      tokens[unitIdx-4],
			Left:      tokens[unitIdx-3],
			Last:      tokens[unitIdx-2],
			Passed:    tokens[unitIdx-1],
		})
	}
	return timers, warnings
}

// parseCronFile parses one cron file. hasUser is true for /etc/crontab and
// /etc/cron.d entries, whose command follows a user field, and false for the
// user crontab.
func parseCronFile(out, origin string, hasUser bool) ([]CronJob, []string) {
	jobs := make([]CronJob, 0)
	warnings := make([]string, 0)
	for i, raw := range strings.Split(out, "\n") {
		appendCronLine(raw, origin, i+1, hasUser, &jobs, &warnings)
	}
	return jobs, warnings
}

// parseCronD parses the concatenated output of the /etc/cron.d loop, using the
// "== <path>" header lines as origins and restarting line numbers per file.
func parseCronD(out string) ([]CronJob, []string) {
	jobs := make([]CronJob, 0)
	warnings := make([]string, 0)
	origin := ""
	lineNo := 0
	for _, raw := range strings.Split(out, "\n") {
		if strings.HasPrefix(raw, "== ") {
			origin = strings.TrimSpace(strings.TrimPrefix(raw, "== "))
			lineNo = 0
			continue
		}
		lineNo++
		if origin == "" {
			continue
		}
		appendCronLine(raw, origin, lineNo, true, &jobs, &warnings)
	}
	return jobs, warnings
}

// appendCronLine classifies one raw cron line: blanks, comments, "-" prefixed
// directives and VAR=value environment lines are skipped; anything else must
// parse into a job or becomes a file:line warning.
func appendCronLine(raw, origin string, lineNo int, hasUser bool, jobs *[]CronJob, warnings *[]string) {
	line := strings.TrimSpace(raw)
	if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "-") || envLinePattern.MatchString(line) {
		return
	}
	job, reason := parseCronEntry(line, origin, lineNo, hasUser)
	if reason != "" {
		*warnings = append(*warnings, fmt.Sprintf("%s:%d: %s", origin, lineNo, reason))
		return
	}
	*jobs = append(*jobs, job)
}

// parseCronEntry parses one non-comment cron line. It accepts a 5-field
// schedule or an allowlisted @-macro, then an optional user field (system
// files only) and the command.
func parseCronEntry(line, origin string, lineNo int, hasUser bool) (CronJob, string) {
	first, _, _ := cutFields(line, 1)
	if len(first) == 0 {
		return CronJob{}, "empty line"
	}
	consumed := 5
	if strings.HasPrefix(first[0], "@") {
		consumed = 1
	}

	scheduleFields, rest, ok := cutFields(line, consumed)
	if !ok {
		return CronJob{}, "malformed schedule: expected 5 fields"
	}
	schedule := strings.Join(scheduleFields, " ")
	if consumed == 1 {
		macro := strings.ToLower(scheduleFields[0])
		if _, known := macroSchedules[macro]; !known {
			return CronJob{}, fmt.Sprintf("unsupported schedule macro %q", scheduleFields[0])
		}
		schedule = macro
	}

	user := ""
	if hasUser {
		userFields, remainder, ok := cutFields(rest, 1)
		if !ok {
			return CronJob{}, "malformed line: missing user or command"
		}
		user, rest = userFields[0], remainder
	}
	if rest == "" {
		return CronJob{}, "malformed line: missing command"
	}
	return CronJob{
		Origin:   origin,
		Line:     lineNo,
		User:     user,
		Schedule: schedule,
		Command:  truncateCommand(rest),
	}, ""
}

// cutFields removes n leading whitespace-separated fields from line and
// returns them together with the trimmed remainder.
func cutFields(line string, n int) ([]string, string, bool) {
	fields := make([]string, 0, n)
	i := 0
	for len(fields) < n {
		for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		if i >= len(line) {
			return fields, "", false
		}
		start := i
		for i < len(line) && line[i] != ' ' && line[i] != '\t' {
			i++
		}
		fields = append(fields, line[start:i])
	}
	return fields, strings.TrimSpace(line[i:]), true
}

// finalizeTimers sorts by unit and caps the list, warning when it truncates.
func finalizeTimers(timers []Timer, warnings *[]string) []Timer {
	sort.SliceStable(timers, func(i, j int) bool { return timers[i].Unit < timers[j].Unit })
	if len(timers) > maxTimers {
		timers = timers[:maxTimers]
		*warnings = append(*warnings, fmt.Sprintf("timer list truncated to %d entries", maxTimers))
	}
	return timers
}

// finalizeCronJobs sorts by origin then line and caps the list, warning when it
// truncates.
func finalizeCronJobs(jobs []CronJob, warnings *[]string) []CronJob {
	sort.SliceStable(jobs, func(i, j int) bool {
		if jobs[i].Origin != jobs[j].Origin {
			return jobs[i].Origin < jobs[j].Origin
		}
		return jobs[i].Line < jobs[j].Line
	})
	if len(jobs) > maxCronJobs {
		jobs = jobs[:maxCronJobs]
		*warnings = append(*warnings, fmt.Sprintf("cron job list truncated to %d entries", maxCronJobs))
	}
	return jobs
}

// truncateCommand bounds a display-only command to maxCommandLength runes. The
// command is never executed.
func truncateCommand(command string) string {
	runes := []rune(command)
	if len(runes) <= maxCommandLength {
		return command
	}
	return string(runes[:maxCommandLength])
}

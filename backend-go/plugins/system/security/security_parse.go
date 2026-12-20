package security

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

const (
	// maxSSHDirectives bounds the visible SSH rows. Findings, checks and the
	// summary are computed over every directive before the cap.
	maxSSHDirectives = 256

	severityCritical = "critical"
	severityWarning  = "warning"
	severityInfo     = "info"

	assessmentOK      = "ok"
	assessmentWarning = "warning"
	assessmentInfo    = "info"
	assessmentUnknown = "unknown"

	macEnabled    = "enabled"
	macDisabled   = "disabled"
	macEnforcing  = "enforcing"
	macPermissive = "permissive"
	macUnknown    = "unknown"
)

// sshKeywords are the directives the plugin evaluates.
var sshKeywords = map[string]bool{
	"passwordauthentication": true,
	"permitrootlogin":        true,
	"permitemptypasswords":   true,
	"pubkeyauthentication":   true,
	"port":                   true,
}

// newFinding builds one finding.
func newFinding(severity, category, title, detail, source string) Finding {
	return Finding{Severity: severity, Category: category, Title: title, Detail: detail, Source: source}
}

// numberedLine splits one `nl -ba` line into its line number and content.
func numberedLine(raw string) (int, string, bool) {
	number, content, ok := strings.Cut(raw, "\t")
	if !ok {
		return 0, "", false
	}
	n, err := strconv.Atoi(strings.TrimSpace(number))
	if err != nil {
		return 0, "", false
	}
	return n, content, true
}

// splitDirective splits a config line into its keyword and the verbatim rest.
func splitDirective(content string) (string, string) {
	keyword := content
	if i := strings.IndexAny(content, " \t"); i >= 0 {
		keyword = content[:i]
	}
	return keyword, strings.TrimSpace(content[len(keyword):])
}

// parseSSH parses the marked sshd config output into directive rows, findings,
// evaluated checks and warnings. Rows are kept in file order (file, then line)
// and values are never reconciled: when occurrences disagree, every row gets a
// conflict note and one finding reports the ambiguity instead of an "effective"
// value.
func parseSSH(out string, runErr error) ([]SSHDirective, []Finding, int, []string) {
	rows := make([]SSHDirective, 0)
	file := ""
	conditional := false
	for _, raw := range strings.Split(out, "\n") {
		if marker, ok := strings.CutPrefix(strings.TrimSpace(raw), "== "); ok {
			file = strings.TrimSpace(marker)
			conditional = false // a Match block ends with its file
			continue
		}
		line, content, ok := numberedLine(raw)
		if !ok {
			continue
		}
		content = strings.TrimSpace(content)
		if content == "" || strings.HasPrefix(content, "#") {
			continue
		}
		keyword, rest := splitDirective(content)
		keyword = strings.ToLower(keyword)
		if keyword == "match" {
			conditional = !strings.EqualFold(rest, "all")
			continue
		}
		if !sshKeywords[keyword] {
			continue
		}
		rows = append(rows, SSHDirective{Name: keyword, Value: rest, File: file, Line: line, Conditional: conditional})
	}

	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].File != rows[j].File {
			return rows[i].File < rows[j].File
		}
		return rows[i].Line < rows[j].Line
	})
	findings := sshFindings(rows)

	warnings := make([]string, 0)
	if runErr != nil {
		warnings = append(warnings, fmt.Sprintf("ssh: read failed: %v", runErr))
	} else if len(rows) == 0 {
		warnings = append(warnings, "ssh: no readable sshd configuration found")
	}
	return rows, findings, len(rows), warnings
}

// sshFindings evaluates every non-conditional directive. A keyword that occurs
// with different values is reported once as ambiguous and its per-value checks
// are skipped. Port is exempt: sshd listens on every Port line, so repeated
// occurrences are a list and each one is checked.
func sshFindings(rows []SSHDirective) []Finding {
	findings := make([]Finding, 0)
	byName := make(map[string][]int)
	for i, row := range rows {
		if !row.Conditional {
			byName[row.Name] = append(byName[row.Name], i)
		}
	}
	conflicted := make(map[string]bool)
	for name, indexes := range byName {
		if name == "port" {
			continue
		}
		values := make(map[string]bool)
		for _, i := range indexes {
			values[normalizedSSHValue(name, rows[i].Value)] = true
		}
		if len(values) < 2 {
			continue
		}
		conflicted[name] = true
		for _, i := range indexes {
			rows[i].Note = conflictNote(rows, indexes, i)
		}
		findings = append(findings, ambiguityFinding(rows, indexes))
	}
	for _, row := range rows {
		if row.Conditional || conflicted[row.Name] {
			continue
		}
		findings = append(findings, valueFindings(row)...)
	}
	return findings
}

// normalizedSSHValue canonicalizes documented value aliases for conflict
// detection only: rows and notes keep the verbatim value.
func normalizedSSHValue(name, value string) string {
	value = strings.ToLower(value)
	if name == "permitrootlogin" && value == "without-password" {
		return "prohibit-password"
	}
	return value
}

// conflictNote names the other occurrences a row disagrees with.
func conflictNote(rows []SSHDirective, indexes []int, self int) string {
	parts := make([]string, 0, len(indexes)-1)
	for _, i := range indexes {
		if i != self {
			parts = append(parts, fmt.Sprintf("%s at %s:%d", rows[i].Value, rows[i].File, rows[i].Line))
		}
	}
	return fmt.Sprintf("conflicts with %s (this %s at %s:%d)",
		strings.Join(parts, "; "), rows[self].Value, rows[self].File, rows[self].Line)
}

// ambiguityFinding reports one keyword whose occurrences disagree.
func ambiguityFinding(rows []SSHDirective, indexes []int) Finding {
	parts := make([]string, 0, len(indexes))
	for _, i := range indexes {
		parts = append(parts, fmt.Sprintf("%s at %s:%d", rows[i].Value, rows[i].File, rows[i].Line))
	}
	return newFinding(severityWarning, "ssh",
		fmt.Sprintf("ssh: %s is ambiguous", rows[indexes[0]].Name),
		"conflicting values: "+strings.Join(parts, ", ")+"; the effective value is not guessed",
		rows[indexes[0]].File)
}

// valueFindings evaluates one directive occurrence outside a Match block.
func valueFindings(row SSHDirective) []Finding {
	value := strings.ToLower(row.Value)
	detail := fmt.Sprintf("%s %s at %s:%d", row.Name, row.Value, row.File, row.Line)
	switch row.Name {
	case "passwordauthentication":
		if value == "yes" {
			return []Finding{newFinding(severityWarning, "ssh", "ssh: password authentication enabled", detail, row.File)}
		}
	case "permitrootlogin":
		switch value {
		case "yes":
			return []Finding{newFinding(severityWarning, "ssh", "ssh: root login enabled", detail, row.File)}
		case "prohibit-password", "without-password":
			return []Finding{newFinding(severityInfo, "ssh", "ssh: root login restricted to key authentication", detail, row.File)}
		}
	case "permitemptypasswords":
		if value == "yes" {
			return []Finding{newFinding(severityCritical, "ssh", "ssh: empty passwords permitted", detail, row.File)}
		}
	case "pubkeyauthentication":
		if value == "no" {
			return []Finding{newFinding(severityWarning, "ssh", "ssh: public key authentication disabled", detail, row.File)}
		}
	case "port":
		if value != "22" {
			return []Finding{newFinding(severityInfo, "ssh", "ssh: non-default port "+row.Value, detail, row.File)}
		}
	}
	return nil
}

// parseMAC parses the AppArmor and SELinux outputs into the MAC state, its
// findings, the two evaluated checks and warnings. A missing source is
// "unknown" with a warning, never a guess.
func parseMAC(appArmorOut, selinuxOut string, appArmorErr, selinuxErr error) (MACState, []Finding, int, []string) {
	mac := MACState{AppArmor: macUnknown, SELinux: macUnknown}
	warnings := make([]string, 0)

	switch strings.ToUpper(strings.TrimSpace(appArmorOut)) {
	case "Y":
		mac.AppArmor = macEnabled
	case "N":
		mac.AppArmor = macDisabled
	}
	if appArmorErr != nil {
		warnings = append(warnings, fmt.Sprintf("mac: apparmor read failed: %v", appArmorErr))
	} else if mac.AppArmor == macUnknown {
		warnings = append(warnings, "mac: apparmor state unknown")
	}

	enforce := ""
	config := ""
	for _, raw := range strings.Split(selinuxOut, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if enforce == "" && (line == "0" || line == "1") {
			enforce = line
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.ToUpper(strings.TrimSpace(key)) {
		case "SELINUX":
			config = strings.ToLower(strings.TrimSpace(value))
		case "SELINUXTYPE":
			mac.SELinuxPolicy = strings.TrimSpace(value)
		}
	}
	switch enforce {
	case "1":
		mac.SELinux = macEnforcing
	case "0":
		mac.SELinux = macPermissive
	default:
		// Without the enforce flag only a definite "disabled" is trusted.
		if config == macDisabled {
			mac.SELinux = macDisabled
		}
	}
	if selinuxErr != nil {
		warnings = append(warnings, fmt.Sprintf("mac: selinux read failed: %v", selinuxErr))
	} else if mac.SELinux == macUnknown {
		warnings = append(warnings, "mac: selinux state unknown")
	}

	findings := make([]Finding, 0)
	if mac.SELinux == macPermissive && mac.AppArmor == macEnabled {
		findings = append(findings, newFinding(severityWarning, "mac", "mac: selinux is permissive", "selinux enforce is 0 while AppArmor is enabled", "selinux"))
	}
	// An unknown state is already a warning and is not evidence that no MAC is
	// enforced, so the finding needs at least one confirmed non-enforcing
	// component.
	confirmed := mac.AppArmor == macDisabled || mac.SELinux == macDisabled || mac.SELinux == macPermissive
	if confirmed && mac.AppArmor != macEnabled && mac.SELinux != macEnforcing {
		findings = append(findings, newFinding(severityWarning, "mac", "mac: no mandatory access control enforced",
			fmt.Sprintf("appArmor %s, selinux %s", mac.AppArmor, mac.SELinux), "mac"))
	}
	return mac, findings, 2, warnings
}

// parseSysctls parses the "<name>\t<value>" hardening output. A missing value
// is a warning and no row; every other row is assessed and counted.
func parseSysctls(out string, runErr error) ([]Sysctl, []Finding, int, []string) {
	rows := make([]Sysctl, 0)
	findings := make([]Finding, 0)
	warnings := make([]string, 0)
	if runErr != nil {
		warnings = append(warnings, fmt.Sprintf("sysctl: read failed: %v", runErr))
	}
	lines := 0
	for _, raw := range strings.Split(out, "\n") {
		name, value, ok := strings.Cut(raw, "\t")
		if !ok {
			continue
		}
		lines++
		name = strings.TrimSpace(name)
		value = strings.TrimSpace(value)
		if name == "" {
			continue
		}
		if value == "" {
			warnings = append(warnings, fmt.Sprintf("sysctl: %s unavailable", name))
			continue
		}
		row := Sysctl{Name: name, Value: value, Assessment: assessmentOK}
		n, err := strconv.Atoi(value)
		if err != nil {
			row.Assessment = assessmentUnknown
			warnings = append(warnings, fmt.Sprintf("sysctl: %s has non-numeric value %q", name, value))
			rows = append(rows, row)
			continue
		}
		switch name {
		case "randomize_va_space":
			switch {
			case n >= 2: // full randomization
			case n == 1:
				row.Assessment = assessmentWarning
				findings = append(findings, newFinding(severityWarning, "sysctl", "sysctl: partial address space randomization", fmt.Sprintf("%s=%d", name, n), name))
			default:
				row.Assessment = assessmentWarning
				findings = append(findings, newFinding(severityWarning, "sysctl", "sysctl: address space randomization disabled", fmt.Sprintf("%s=%d", name, n), name))
			}
		case "kptr_restrict":
			if n == 0 {
				row.Assessment = assessmentInfo
				findings = append(findings, newFinding(severityInfo, "sysctl", "sysctl: kernel pointers are not restricted", fmt.Sprintf("%s=%d", name, n), name))
			}
		case "dmesg_restrict":
			if n == 0 {
				row.Assessment = assessmentInfo
				findings = append(findings, newFinding(severityInfo, "sysctl", "sysctl: dmesg readable by unprivileged users", fmt.Sprintf("%s=%d", name, n), name))
			}
		case "perf_event_paranoid":
			if n <= 1 {
				row.Assessment = assessmentWarning
				findings = append(findings, newFinding(severityWarning, "sysctl", "sysctl: perf events permitted for unprivileged users", fmt.Sprintf("%s=%d", name, n), name))
			}
		default:
			row.Assessment = assessmentUnknown
		}
		rows = append(rows, row)
	}
	if lines == 0 && runErr == nil {
		warnings = append(warnings, "sysctl: no kernel hardening values read")
	}
	return rows, findings, len(rows), warnings
}

// parseFiles parses the stat output. The file contents are never read, only
// mode, owner and group.
func parseFiles(out string, runErr error) ([]SensitiveFile, []Finding, int, []string) {
	rows := make([]SensitiveFile, 0)
	findings := make([]Finding, 0)
	warnings := make([]string, 0)
	if runErr != nil {
		warnings = append(warnings, fmt.Sprintf("file: stat read failed: %v", runErr))
	}
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 {
			warnings = append(warnings, "file: skipped malformed stat line: "+line)
			continue
		}
		owner, group, ok := strings.Cut(fields[1], ":")
		if !ok {
			warnings = append(warnings, "file: skipped stat line without owner:group: "+line)
			continue
		}
		row := SensitiveFile{Path: fields[2], Mode: fields[0], Owner: owner, Group: group}
		mode, err := strconv.ParseUint(row.Mode, 8, 32)
		if err != nil {
			row.Assessment = assessmentUnknown
			warnings = append(warnings, fmt.Sprintf("file: %s has unparseable mode %q", row.Path, row.Mode))
			rows = append(rows, row)
			continue
		}
		row.Assessment, findings = assessFile(row, uint32(mode), findings)
		rows = append(rows, row)
	}
	return rows, findings, len(rows), warnings
}

// assessFile rates one file and appends its finding when it is not ok.
func assessFile(row SensitiveFile, mode uint32, findings []Finding) (string, []Finding) {
	assessment := assessmentOK
	title := ""
	switch row.Path {
	case "/etc/shadow":
		switch {
		case row.Owner != "root":
			assessment, title = severityCritical, "file: /etc/shadow is not owned by root"
		case mode&0o002 != 0:
			assessment, title = severityCritical, "file: /etc/shadow is world-writable"
		case mode&0o004 != 0:
			assessment, title = severityCritical, "file: /etc/shadow is world-readable"
		case mode&0o020 != 0:
			assessment, title = severityWarning, "file: /etc/shadow is group-writable"
		}
	case "/etc/ssh/ssh_host_ed25519_key", "/etc/ssh/ssh_host_rsa_key":
		switch {
		case row.Owner != "root":
			assessment, title = severityCritical, "file: "+row.Path+" is not owned by root"
		case mode&0o004 != 0:
			assessment, title = severityCritical, "file: "+row.Path+" is world-readable"
		case mode&0o077 != 0:
			assessment, title = severityWarning, "file: "+row.Path+" is accessible by group or others"
		}
	default:
		switch {
		case mode&0o002 != 0:
			assessment, title = severityCritical, "file: "+row.Path+" is world-writable"
		case row.Owner != "root":
			assessment, title = severityWarning, "file: "+row.Path+" is not owned by root"
		}
	}
	if assessment == assessmentOK {
		return assessment, findings
	}
	findings = append(findings, newFinding(assessment, "file", title,
		fmt.Sprintf("mode %s owner %s:%s", row.Mode, row.Owner, row.Group), row.Path))
	return assessment, findings
}

// severityRank orders the most urgent severity first.
func severityRank(severity string) int {
	switch severity {
	case severityCritical:
		return 0
	case severityWarning:
		return 1
	}
	return 2
}

// sortFindings orders findings by severity, category, title and source so the
// payload is deterministic.
func sortFindings(findings []Finding) {
	sort.SliceStable(findings, func(i, j int) bool {
		a, b := findings[i], findings[j]
		if ra, rb := severityRank(a.Severity), severityRank(b.Severity); ra != rb {
			return ra < rb
		}
		if a.Category != b.Category {
			return a.Category < b.Category
		}
		if a.Title != b.Title {
			return a.Title < b.Title
		}
		return a.Source < b.Source
	})
}

// summarize counts findings by severity and records the evaluated checks.
func summarize(findings []Finding, checks int) Summary {
	summary := Summary{Findings: len(findings), Checks: checks}
	for _, finding := range findings {
		switch finding.Severity {
		case severityCritical:
			summary.Critical++
		case severityWarning:
			summary.Warning++
		case severityInfo:
			summary.Info++
		}
	}
	return summary
}

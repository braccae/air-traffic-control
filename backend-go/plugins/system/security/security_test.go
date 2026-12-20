package security

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// Exact command strings, duplicated from the package on purpose: a typo in a
// constant must fail the tests, not be hidden by sharing the constant.
const (
	wantProbe    = "test -d /proc/sys/kernel"
	wantSSH      = `for f in /etc/ssh/sshd_config /etc/ssh/sshd_config.d/*.conf; do if [ -r "$f" ]; then printf '== %s\n' "$f"; nl -ba "$f"; fi; done 2>/dev/null`
	wantAppArmor = `cat /sys/module/apparmor/parameters/enabled 2>/dev/null`
	wantSELinux  = `cat /sys/fs/selinux/enforce 2>/dev/null; cat /etc/selinux/config 2>/dev/null`
	wantSysctl   = `for f in randomize_va_space kptr_restrict dmesg_restrict perf_event_paranoid; do printf '%s\t' "$f"; cat "/proc/sys/kernel/$f" 2>/dev/null; done`
	wantStat     = `stat -c '%a %U:%G %n' /etc/shadow /etc/ssh/ssh_host_ed25519_key /etc/ssh/ssh_host_rsa_key 2>/dev/null`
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

// healthyResults is a fully clean host: no findings and no warnings. Tests
// override only the command they exercise.
func healthyResults() map[string]fakeResult {
	return map[string]fakeResult{
		wantSSH:      {out: sshFile("/etc/ssh/sshd_config", sshLine(1, "PasswordAuthentication no"))},
		wantAppArmor: {out: "Y\n"},
		wantSELinux:  {out: "1\n# comment\nSELINUX=enforcing\nSELINUXTYPE=targeted\n"},
		wantSysctl:   {out: healthySysctl()},
		wantStat:     {out: ""},
	}
}

func readState(t *testing.T, overrides map[string]fakeResult) State {
	t.Helper()
	results := healthyResults()
	for cmd, res := range overrides {
		results[cmd] = res
	}
	data, err := New().Read(context.Background(), newFakeRunner(results), plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	state, ok := data.(State)
	if !ok {
		t.Fatalf("unexpected payload type %T", data)
	}
	state.CollectedAt = "" // the timestamp is checked separately
	return state
}

func hasWarningContaining(warnings []string, substr string) bool {
	for _, warning := range warnings {
		if strings.Contains(warning, substr) {
			return true
		}
	}
	return false
}

func findingWithTitle(findings []Finding, substr string) *Finding {
	for i, finding := range findings {
		if strings.Contains(finding.Title, substr) {
			return &findings[i]
		}
	}
	return nil
}

func sshLine(n int, text string) string {
	return fmt.Sprintf("%6d\t%s", n, text)
}

func sshFile(path string, lines ...string) string {
	return "== " + path + "\n" + strings.Join(lines, "\n") + "\n"
}

func sshConfig(files ...string) string { return strings.Join(files, "") }

func sysctlLine(name, value string) string { return name + "\t" + value }

func healthySysctl() string {
	return strings.Join([]string{
		sysctlLine("randomize_va_space", "2"),
		sysctlLine("kptr_restrict", "2"),
		sysctlLine("dmesg_restrict", "1"),
		sysctlLine("perf_event_paranoid", "3"),
	}, "\n")
}

// sysctlWith replaces one healthy value (an empty value removes it).
func sysctlWith(name, value string) string {
	lines := []string{
		sysctlLine("randomize_va_space", "2"),
		sysctlLine("kptr_restrict", "2"),
		sysctlLine("dmesg_restrict", "1"),
		sysctlLine("perf_event_paranoid", "3"),
	}
	for i, line := range lines {
		if strings.HasPrefix(line, name+"\t") {
			lines[i] = sysctlLine(name, value)
		}
	}
	return strings.Join(lines, "\n")
}

func sysctlRow(rows []Sysctl, name string) *Sysctl {
	for i, row := range rows {
		if row.Name == name {
			return &rows[i]
		}
	}
	return nil
}

func fileRow(rows []SensitiveFile, path string) *SensitiveFile {
	for i, row := range rows {
		if row.Path == path {
			return &rows[i]
		}
	}
	return nil
}

func TestMetaAndContract(t *testing.T) {
	p := New()
	meta := p.Meta()
	if meta.ID != PluginID || meta.Kind != plugin.KindSystem || meta.Name != "security" ||
		meta.Label != "Security" || meta.Icon != "shield" || meta.Order != 28 {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	for _, family := range []string{"windows", "router_switch"} {
		if p.Compatible(plugin.HostFacts{OSFamily: family}) {
			t.Errorf("os family %q should be incompatible", family)
		}
	}
	for _, family := range []string{"linux", "freebsd", ""} {
		if !p.Compatible(plugin.HostFacts{OSFamily: family}) {
			t.Errorf("os family %q should be compatible", family)
		}
	}
	if req := p.Requirements(); len(req.HostPackages) != 0 || len(req.ControllerCollections) != 0 {
		t.Errorf("requirements = %+v, want none", req)
	}
	if got, want := p.CollectionSchedule(), newapi.DefaultScheduleForKind(plugin.KindSystem); got != want {
		t.Errorf("schedule = %+v, want %+v", got, want)
	}
	schema := p.CollectionSchema()
	if schema.RootKey != "security" || schema.Version != "v2" || schema.Description != meta.Description {
		t.Errorf("schema = %+v, want rootKey security, version v2 and the plugin description", schema)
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

	t.Run("proc sysctl present", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{wantProbe: {}})
		det, err := p.Probe(ctx, r, h)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !det.Detected || det.Status != "ONLINE" || !strings.Contains(det.Details, "sshd") {
			t.Fatalf("unexpected detection: %+v", det)
		}
		if calls := r.callList(); !reflect.DeepEqual(calls, []string{wantProbe}) {
			t.Fatalf("calls = %v, want the probe command", calls)
		}
	})

	t.Run("proc sysctl absent", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{wantProbe: {err: errors.New("exit status 1")}})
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

func TestSSHPasswordAuthentication(t *testing.T) {
	state := readState(t, map[string]fakeResult{
		wantSSH: {out: sshConfig(sshFile("/etc/ssh/sshd_config", sshLine(63, "PasswordAuthentication yes")))},
	})
	if len(state.SSH) != 1 {
		t.Fatalf("ssh rows = %+v, want one", state.SSH)
	}
	wantRow := SSHDirective{Name: "passwordauthentication", Value: "yes", File: "/etc/ssh/sshd_config", Line: 63}
	if !reflect.DeepEqual(state.SSH[0], wantRow) {
		t.Errorf("row = %+v, want %+v", state.SSH[0], wantRow)
	}
	if len(state.Findings) != 1 || state.Findings[0].Severity != severityWarning ||
		state.Findings[0].Title != "ssh: password authentication enabled" {
		t.Fatalf("findings = %+v, want one password-authentication warning", state.Findings)
	}

	state = readState(t, map[string]fakeResult{
		wantSSH: {out: sshConfig(sshFile("/etc/ssh/sshd_config", sshLine(63, "PasswordAuthentication no")))},
	})
	if len(state.SSH) != 1 || len(state.Findings) != 0 {
		t.Fatalf("ssh no: rows %+v findings %+v, want the row kept and no finding", state.SSH, state.Findings)
	}
}

func TestSSHKeywordFindings(t *testing.T) {
	tests := []struct {
		name         string
		directive    string
		wantSeverity string // empty means no finding
		wantTitle    string
	}{
		{name: "root login yes", directive: "PermitRootLogin yes", wantSeverity: severityWarning, wantTitle: "ssh: root login enabled"},
		{name: "root login prohibit-password", directive: "PermitRootLogin prohibit-password", wantSeverity: severityInfo, wantTitle: "ssh: root login restricted to key authentication"},
		{name: "root login without-password", directive: "PermitRootLogin without-password", wantSeverity: severityInfo, wantTitle: "ssh: root login restricted to key authentication"},
		{name: "root login no", directive: "PermitRootLogin no"},
		{name: "empty passwords yes", directive: "PermitEmptyPasswords yes", wantSeverity: severityCritical, wantTitle: "ssh: empty passwords permitted"},
		{name: "empty passwords no", directive: "PermitEmptyPasswords no"},
		{name: "pubkey no", directive: "PubkeyAuthentication no", wantSeverity: severityWarning, wantTitle: "ssh: public key authentication disabled"},
		{name: "pubkey yes", directive: "PubkeyAuthentication yes"},
		{name: "non-default port", directive: "Port 2222", wantSeverity: severityInfo, wantTitle: "ssh: non-default port 2222"},
		{name: "default port", directive: "Port 22"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			state := readState(t, map[string]fakeResult{
				wantSSH: {out: sshConfig(sshFile("/etc/ssh/sshd_config", sshLine(1, tc.directive)))},
			})
			if len(state.SSH) != 1 {
				t.Fatalf("rows = %+v, want the directive kept", state.SSH)
			}
			if tc.wantSeverity == "" {
				if len(state.Findings) != 0 {
					t.Fatalf("findings = %+v, want none", state.Findings)
				}
				return
			}
			finding := findingWithTitle(state.Findings, tc.wantTitle)
			if finding == nil || finding.Severity != tc.wantSeverity {
				t.Fatalf("findings = %+v, want %s %q", state.Findings, tc.wantSeverity, tc.wantTitle)
			}
		})
	}
}

func TestSSHConflictAcrossFiles(t *testing.T) {
	main := "/etc/ssh/sshd_config"
	dropIn := "/etc/ssh/sshd_config.d/50-cloud-init.conf"
	state := readState(t, map[string]fakeResult{
		wantSSH: {out: sshConfig(
			sshFile(main, sshLine(63, "PasswordAuthentication yes")),
			sshFile(dropIn, sshLine(5, "PasswordAuthentication no")),
		)},
	})
	if len(state.SSH) != 2 {
		t.Fatalf("rows = %+v, want both occurrences", state.SSH)
	}
	for _, row := range state.SSH {
		if !strings.Contains(row.Note, main) || !strings.Contains(row.Note, dropIn) {
			t.Errorf("row %+v note must name both files", row)
		}
	}
	if len(state.Findings) != 1 {
		t.Fatalf("findings = %+v, want exactly one ambiguity finding", state.Findings)
	}
	finding := state.Findings[0]
	if finding.Severity != severityWarning || !strings.Contains(finding.Title, "ambiguous") {
		t.Errorf("finding = %+v, want a warning about the ambiguous value", finding)
	}
	if !strings.Contains(finding.Detail, main) || !strings.Contains(finding.Detail, dropIn) {
		t.Errorf("detail = %q, want both files named", finding.Detail)
	}
	if findingWithTitle(state.Findings, "password authentication enabled") != nil {
		t.Errorf("findings = %+v, must not guess an effective value", state.Findings)
	}
}

func TestSSHRepeatablePort(t *testing.T) {
	state := readState(t, map[string]fakeResult{
		wantSSH: {out: sshConfig(sshFile("/etc/ssh/sshd_config",
			sshLine(1, "Port 22"),
			sshLine(2, "Port 2222"),
		))},
	})
	if len(state.SSH) != 2 {
		t.Fatalf("rows = %+v, want both port occurrences kept", state.SSH)
	}
	for _, row := range state.SSH {
		if row.Note != "" {
			t.Errorf("row %+v must not carry a conflict note", row)
		}
	}
	if findingWithTitle(state.Findings, "ambiguous") != nil {
		t.Errorf("findings = %+v, a repeatable port must not be ambiguous", state.Findings)
	}
	if len(state.Findings) != 1 {
		t.Fatalf("findings = %+v, want exactly one non-default port info", state.Findings)
	}
	finding := state.Findings[0]
	if finding.Severity != severityInfo || finding.Title != "ssh: non-default port 2222" {
		t.Errorf("finding = %+v, want the info finding for port 2222", finding)
	}
}

func TestSSHPermitRootLoginAliases(t *testing.T) {
	state := readState(t, map[string]fakeResult{
		wantSSH: {out: sshConfig(sshFile("/etc/ssh/sshd_config",
			sshLine(1, "PermitRootLogin prohibit-password"),
			sshLine(2, "PermitRootLogin without-password"),
		))},
	})
	if len(state.SSH) != 2 {
		t.Fatalf("rows = %+v, want both occurrences kept", state.SSH)
	}
	if state.SSH[0].Value != "prohibit-password" || state.SSH[1].Value != "without-password" {
		t.Errorf("rows = %+v, want the verbatim values", state.SSH)
	}
	for _, row := range state.SSH {
		if row.Note != "" {
			t.Errorf("row %+v must not carry a conflict note", row)
		}
	}
	if findingWithTitle(state.Findings, "ambiguous") != nil {
		t.Errorf("findings = %+v, aliases are the same setting", state.Findings)
	}
	if len(state.Findings) != 2 {
		t.Fatalf("findings = %+v, want one info per row", state.Findings)
	}
	for _, finding := range state.Findings {
		if finding.Severity != severityInfo || finding.Title != "ssh: root login restricted to key authentication" {
			t.Errorf("finding = %+v, want the key-authentication info", finding)
		}
	}
}

func TestSSHMatchBlock(t *testing.T) {
	state := readState(t, map[string]fakeResult{
		wantSSH: {out: sshConfig(sshFile("/etc/ssh/sshd_config",
			sshLine(1, "Match User backup"),
			sshLine(2, "PasswordAuthentication yes"),
		))},
	})
	if len(state.SSH) != 1 || !state.SSH[0].Conditional {
		t.Fatalf("rows = %+v, want one conditional row", state.SSH)
	}
	if len(state.Findings) != 0 {
		t.Fatalf("findings = %+v, a Match row must not drive the plain finding", state.Findings)
	}

	// "Match all" ends the conditional block.
	state = readState(t, map[string]fakeResult{
		wantSSH: {out: sshConfig(sshFile("/etc/ssh/sshd_config",
			sshLine(1, "Match User backup"),
			sshLine(2, "PasswordAuthentication yes"),
			sshLine(3, "Match all"),
			sshLine(4, "PubkeyAuthentication no"),
		))},
	})
	if len(state.SSH) != 2 || !state.SSH[0].Conditional || state.SSH[1].Conditional {
		t.Fatalf("rows = %+v, want one conditional and one global row", state.SSH)
	}
	if len(state.Findings) != 1 || !strings.Contains(state.Findings[0].Title, "public key") {
		t.Fatalf("findings = %+v, want only the global pubkey finding", state.Findings)
	}
}

func TestSSHCommentsBlankLinesAndCase(t *testing.T) {
	state := readState(t, map[string]fakeResult{
		wantSSH: {out: sshConfig(sshFile("/etc/ssh/sshd_config",
			"",
			sshLine(1, ""),
			sshLine(2, "# comment"),
			sshLine(3, "   # indented comment"),
			sshLine(4, "PASSWORDauthentication YES"),
		))},
	})
	if len(state.SSH) != 1 {
		t.Fatalf("rows = %+v, want only the directive", state.SSH)
	}
	row := state.SSH[0]
	if row.Name != "passwordauthentication" || row.Value != "YES" {
		t.Errorf("row = %+v, want the keyword lowercased and the value verbatim", row)
	}
	if findingWithTitle(state.Findings, "password authentication enabled") == nil {
		t.Errorf("findings = %+v, want the case-insensitive value evaluated", state.Findings)
	}
}

func TestSSHMalformedAndUncheckedLines(t *testing.T) {
	state := readState(t, map[string]fakeResult{
		wantSSH: {out: sshConfig(sshFile("/etc/ssh/sshd_config",
			"no-tab-here",
			"\tnot a number",
			sshLine(4, "UsePAM yes"),
			sshLine(5, "PasswordAuthentication"),
			sshLine(6, "Port\t2222"),
		))},
	})
	if len(state.SSH) != 2 {
		t.Fatalf("rows = %+v, want the bare directive and the tab-separated port", state.SSH)
	}
	if state.SSH[0].Name != "passwordauthentication" || state.SSH[0].Value != "" {
		t.Errorf("row = %+v, want a bare keyword with an empty value", state.SSH[0])
	}
	if state.SSH[1].Name != "port" || state.SSH[1].Value != "2222" {
		t.Errorf("row = %+v, want the tab-separated port", state.SSH[1])
	}
}

func TestSSHNoReadableFile(t *testing.T) {
	state := readState(t, map[string]fakeResult{wantSSH: {out: ""}})
	if state.SSH == nil || len(state.SSH) != 0 {
		t.Fatalf("rows = %v, want a non-nil empty slice", state.SSH)
	}
	if !hasWarningContaining(state.Warnings, "no readable sshd configuration") {
		t.Errorf("warnings = %v, want the no-readable-file warning", state.Warnings)
	}
}

func TestSSHReadFailure(t *testing.T) {
	state := readState(t, map[string]fakeResult{
		wantSSH: {err: errors.New("permission denied")},
	})
	if !hasWarningContaining(state.Warnings, "ssh: read failed") || !hasWarningContaining(state.Warnings, "permission denied") {
		t.Errorf("warnings = %v, want the failure and its error text", state.Warnings)
	}
}

func TestSSHOrdering(t *testing.T) {
	state := readState(t, map[string]fakeResult{
		wantSSH: {out: sshConfig(
			sshFile("/etc/ssh/sshd_config.d/50-cloud-init.conf", sshLine(1, "PasswordAuthentication no")),
			sshFile("/etc/ssh/sshd_config", sshLine(9, "Port 2222"), sshLine(3, "PasswordAuthentication no")),
		)},
	})
	if len(state.SSH) != 3 {
		t.Fatalf("rows = %+v, want three", state.SSH)
	}
	want := []SSHDirective{
		{Name: "passwordauthentication", Value: "no", File: "/etc/ssh/sshd_config", Line: 3},
		{Name: "port", Value: "2222", File: "/etc/ssh/sshd_config", Line: 9},
		{Name: "passwordauthentication", Value: "no", File: "/etc/ssh/sshd_config.d/50-cloud-init.conf", Line: 1},
	}
	if !reflect.DeepEqual(state.SSH, want) {
		t.Errorf("rows = %+v, want file then line order %+v", state.SSH, want)
	}
}

func TestSSHCap(t *testing.T) {
	lines := make([]string, 0, 300)
	for i := 1; i <= 300; i++ {
		lines = append(lines, sshLine(i, "PasswordAuthentication yes"))
	}
	state := readState(t, map[string]fakeResult{
		wantSSH: {out: sshConfig(sshFile("/etc/ssh/sshd_config", lines...))},
	})
	if len(state.SSH) != maxSSHDirectives {
		t.Fatalf("rows = %d, want %d", len(state.SSH), maxSSHDirectives)
	}
	if !state.Truncated {
		t.Error("truncated = false, want true")
	}
	if state.SSH[0].Line != 1 || state.SSH[maxSSHDirectives-1].Line != maxSSHDirectives {
		t.Errorf("kept lines = %d..%d, want the first %d", state.SSH[0].Line, state.SSH[maxSSHDirectives-1].Line, maxSSHDirectives)
	}
	// Findings and the summary are computed over all 300 rows, before the cap.
	if len(state.Findings) != 300 || state.Summary.Findings != 300 || state.Summary.Warning != 300 {
		t.Errorf("findings = %d summary = %+v, want all 300 evaluated", len(state.Findings), state.Summary)
	}
	// 300 SSH checks + the two MAC checks + four sysctls from the healthy defaults.
	if state.Summary.Checks != 306 {
		t.Errorf("checks = %d, want 306", state.Summary.Checks)
	}
	if !hasWarningContaining(state.Warnings, "truncated") {
		t.Errorf("warnings = %v, want the truncation warning", state.Warnings)
	}
}

func TestMACState(t *testing.T) {
	tests := []struct {
		name         string
		appArmor     fakeResult
		selinux      fakeResult
		wantMAC      MACState
		wantFindings []string
		wantWarnings []string
	}{
		{
			name:     "apparmor enabled selinux enforcing",
			appArmor: fakeResult{out: "Y\n"},
			selinux:  fakeResult{out: "1\nSELINUX=enforcing\nSELINUXTYPE=targeted\n"},
			wantMAC:  MACState{AppArmor: "enabled", SELinux: "enforcing", SELinuxPolicy: "targeted"},
		},
		{
			name:         "apparmor disabled selinux disabled",
			appArmor:     fakeResult{out: "N\n"},
			selinux:      fakeResult{out: "SELINUX=disabled\n"},
			wantMAC:      MACState{AppArmor: "disabled", SELinux: "disabled"},
			wantFindings: []string{"mac: no mandatory access control enforced"},
		},
		{
			name:         "apparmor unknown selinux disabled",
			appArmor:     fakeResult{out: ""},
			selinux:      fakeResult{out: "SELINUX=disabled\n"},
			wantMAC:      MACState{AppArmor: "unknown", SELinux: "disabled"},
			wantFindings: []string{"mac: no mandatory access control enforced"},
			wantWarnings: []string{"mac: apparmor state unknown"},
		},
		{
			name:         "selinux permissive with apparmor",
			appArmor:     fakeResult{out: "Y\n"},
			selinux:      fakeResult{out: "0\n"},
			wantMAC:      MACState{AppArmor: "enabled", SELinux: "permissive"},
			wantFindings: []string{"mac: selinux is permissive"},
		},
		{
			name:         "selinux permissive without apparmor",
			appArmor:     fakeResult{out: "N\n"},
			selinux:      fakeResult{out: "0\n"},
			wantMAC:      MACState{AppArmor: "disabled", SELinux: "permissive"},
			wantFindings: []string{"mac: no mandatory access control enforced"},
		},
		{
			name:         "both unknown",
			appArmor:     fakeResult{out: ""},
			selinux:      fakeResult{out: ""},
			wantMAC:      MACState{AppArmor: "unknown", SELinux: "unknown"},
			wantWarnings: []string{"mac: apparmor state unknown", "mac: selinux state unknown"},
		},
		{
			name:         "config without enforce flag is not trusted",
			appArmor:     fakeResult{out: "Y\n"},
			selinux:      fakeResult{out: "SELINUX=enforcing\ngarbage\n"},
			wantMAC:      MACState{AppArmor: "enabled", SELinux: "unknown"},
			wantWarnings: []string{"mac: selinux state unknown"},
		},
		{
			name:     "enforce flag wins over config",
			appArmor: fakeResult{out: "Y\n"},
			selinux:  fakeResult{out: "1\nSELINUX=disabled\n"},
			wantMAC:  MACState{AppArmor: "enabled", SELinux: "enforcing"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			state := readState(t, map[string]fakeResult{
				wantAppArmor: tc.appArmor,
				wantSELinux:  tc.selinux,
			})
			if state.MAC != tc.wantMAC {
				t.Errorf("mac = %+v, want %+v", state.MAC, tc.wantMAC)
			}
			gotTitles := make([]string, 0, len(state.Findings))
			for _, finding := range state.Findings {
				gotTitles = append(gotTitles, finding.Title)
			}
			if len(gotTitles) != len(tc.wantFindings) {
				t.Errorf("findings = %v, want %v", gotTitles, tc.wantFindings)
			} else {
				for i := range tc.wantFindings {
					if gotTitles[i] != tc.wantFindings[i] {
						t.Errorf("findings = %v, want %v", gotTitles, tc.wantFindings)
						break
					}
				}
			}
			for _, want := range tc.wantWarnings {
				if !hasWarningContaining(state.Warnings, want) {
					t.Errorf("warnings = %v, want %q", state.Warnings, want)
				}
			}
		})
	}
}

func TestMACReadFailures(t *testing.T) {
	state := readState(t, map[string]fakeResult{
		wantAppArmor: {err: errors.New("apparmor boom")},
		wantSELinux:  {err: errors.New("selinux boom")},
	})
	if !hasWarningContaining(state.Warnings, "apparmor read failed") || !hasWarningContaining(state.Warnings, "apparmor boom") {
		t.Errorf("warnings = %v, want the apparmor failure", state.Warnings)
	}
	if !hasWarningContaining(state.Warnings, "selinux read failed") || !hasWarningContaining(state.Warnings, "selinux boom") {
		t.Errorf("warnings = %v, want the selinux failure", state.Warnings)
	}
	if state.MAC.AppArmor != macUnknown || state.MAC.SELinux != macUnknown {
		t.Errorf("mac = %+v, want both unknown", state.MAC)
	}
	if len(state.Findings) != 0 {
		t.Errorf("findings = %+v, unknown state must not claim a missing MAC", state.Findings)
	}
}

func TestSysctlAssessment(t *testing.T) {
	tests := []struct {
		name           string
		value          string
		wantAssessment string
		wantFinding    string
	}{
		{name: "randomize_va_space", value: "2", wantAssessment: assessmentOK},
		{name: "randomize_va_space", value: "1", wantAssessment: assessmentWarning, wantFinding: "partial address space randomization"},
		{name: "randomize_va_space", value: "0", wantAssessment: assessmentWarning, wantFinding: "address space randomization disabled"},
		{name: "kptr_restrict", value: "0", wantAssessment: assessmentInfo, wantFinding: "kernel pointers are not restricted"},
		{name: "kptr_restrict", value: "1", wantAssessment: assessmentOK},
		{name: "kptr_restrict", value: "2", wantAssessment: assessmentOK},
		{name: "dmesg_restrict", value: "0", wantAssessment: assessmentInfo, wantFinding: "dmesg readable"},
		{name: "dmesg_restrict", value: "1", wantAssessment: assessmentOK},
		{name: "perf_event_paranoid", value: "1", wantAssessment: assessmentWarning, wantFinding: "perf events permitted"},
		{name: "perf_event_paranoid", value: "2", wantAssessment: assessmentOK},
		{name: "perf_event_paranoid", value: "3", wantAssessment: assessmentOK},
	}
	for _, tc := range tests {
		t.Run(tc.name+"="+tc.value, func(t *testing.T) {
			state := readState(t, map[string]fakeResult{
				wantSysctl: {out: sysctlWith(tc.name, tc.value)},
			})
			row := sysctlRow(state.Sysctls, tc.name)
			if row == nil {
				t.Fatalf("rows = %+v, want %s", state.Sysctls, tc.name)
			}
			if row.Value != tc.value || row.Assessment != tc.wantAssessment {
				t.Errorf("row = %+v, want value %q assessment %q", row, tc.value, tc.wantAssessment)
			}
			if tc.wantFinding == "" {
				if len(state.Findings) != 0 {
					t.Errorf("findings = %+v, want none", state.Findings)
				}
				return
			}
			if findingWithTitle(state.Findings, tc.wantFinding) == nil {
				t.Errorf("findings = %+v, want %q", state.Findings, tc.wantFinding)
			}
		})
	}
}

func TestSysctlMissingAndMalformed(t *testing.T) {
	t.Run("missing file", func(t *testing.T) {
		state := readState(t, map[string]fakeResult{
			wantSysctl: {out: sysctlWith("randomize_va_space", "")},
		})
		if sysctlRow(state.Sysctls, "randomize_va_space") != nil {
			t.Errorf("rows = %+v, a missing value must not become a row", state.Sysctls)
		}
		if !hasWarningContaining(state.Warnings, "randomize_va_space unavailable") {
			t.Errorf("warnings = %v, want the missing-file warning", state.Warnings)
		}
	})

	t.Run("non-numeric value", func(t *testing.T) {
		state := readState(t, map[string]fakeResult{
			wantSysctl: {out: sysctlWith("randomize_va_space", "x")},
		})
		row := sysctlRow(state.Sysctls, "randomize_va_space")
		if row == nil || row.Assessment != assessmentUnknown {
			t.Fatalf("row = %+v, want an unknown assessment", row)
		}
		if !hasWarningContaining(state.Warnings, "non-numeric") {
			t.Errorf("warnings = %v, want the non-numeric warning", state.Warnings)
		}
	})

	t.Run("unknown name and junk lines", func(t *testing.T) {
		state := readState(t, map[string]fakeResult{
			wantSysctl: {out: healthySysctl() + "\nfoo\t1\n\t5\njunk"},
		})
		row := sysctlRow(state.Sysctls, "foo")
		if row == nil || row.Assessment != assessmentUnknown {
			t.Fatalf("row = %+v, want foo kept as unknown", row)
		}
		if len(state.Sysctls) != 5 {
			t.Errorf("rows = %+v, want the four healthy rows plus foo", state.Sysctls)
		}
	})

	t.Run("command failure", func(t *testing.T) {
		state := readState(t, map[string]fakeResult{
			wantSysctl: {err: errors.New("sysctl boom")},
		})
		if !hasWarningContaining(state.Warnings, "sysctl: read failed") || !hasWarningContaining(state.Warnings, "sysctl boom") {
			t.Errorf("warnings = %v, want the failure and its error text", state.Warnings)
		}
		if state.Sysctls == nil || len(state.Sysctls) != 0 {
			t.Errorf("rows = %v, want a non-nil empty slice", state.Sysctls)
		}
	})

	t.Run("empty output", func(t *testing.T) {
		state := readState(t, map[string]fakeResult{wantSysctl: {out: ""}})
		if !hasWarningContaining(state.Warnings, "no kernel hardening values read") {
			t.Errorf("warnings = %v, want the empty-output warning", state.Warnings)
		}
	})
}

func TestFileAssessment(t *testing.T) {
	tests := []struct {
		name           string
		line           string
		wantAssessment string
		wantSeverity   string
		wantTitle      string
	}{
		{name: "shadow expected", line: "640 root:shadow /etc/shadow", wantAssessment: assessmentOK},
		{name: "shadow world readable", line: "644 root:root /etc/shadow", wantAssessment: severityCritical, wantSeverity: severityCritical, wantTitle: "world-readable"},
		{name: "shadow world writable", line: "642 root:shadow /etc/shadow", wantAssessment: severityCritical, wantSeverity: severityCritical, wantTitle: "world-writable"},
		{name: "shadow group and world writable", line: "662 root:shadow /etc/shadow", wantAssessment: severityCritical, wantSeverity: severityCritical, wantTitle: "world-writable"},
		{name: "shadow not root", line: "600 user:user /etc/shadow", wantAssessment: severityCritical, wantSeverity: severityCritical, wantTitle: "not owned by root"},
		{name: "shadow group writable", line: "660 root:shadow /etc/shadow", wantAssessment: severityWarning, wantSeverity: severityWarning, wantTitle: "group-writable"},
		{name: "ed25519 expected", line: "600 root:root /etc/ssh/ssh_host_ed25519_key", wantAssessment: assessmentOK},
		{name: "ed25519 world readable", line: "644 root:root /etc/ssh/ssh_host_ed25519_key", wantAssessment: severityCritical, wantSeverity: severityCritical, wantTitle: "world-readable"},
		{name: "ed25519 group readable", line: "640 root:root /etc/ssh/ssh_host_ed25519_key", wantAssessment: severityWarning, wantSeverity: severityWarning, wantTitle: "group or others"},
		{name: "rsa not root", line: "600 user:root /etc/ssh/ssh_host_rsa_key", wantAssessment: severityCritical, wantSeverity: severityCritical, wantTitle: "not owned by root"},
		{name: "other world writable", line: "666 root:root /etc/other", wantAssessment: severityCritical, wantSeverity: severityCritical, wantTitle: "world-writable"},
		{name: "other not root", line: "644 user:user /etc/other", wantAssessment: severityWarning, wantSeverity: severityWarning, wantTitle: "not owned by root"},
		{name: "other expected", line: "600 root:root /etc/other", wantAssessment: assessmentOK},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			state := readState(t, map[string]fakeResult{wantStat: {out: tc.line}})
			if len(state.Files) != 1 {
				t.Fatalf("rows = %+v, want one", state.Files)
			}
			row := state.Files[0]
			if row.Assessment != tc.wantAssessment {
				t.Errorf("assessment = %q, want %q", row.Assessment, tc.wantAssessment)
			}
			if tc.wantTitle == "" {
				if len(state.Findings) != 0 {
					t.Errorf("findings = %+v, want none", state.Findings)
				}
				return
			}
			finding := findingWithTitle(state.Findings, tc.wantTitle)
			if finding == nil || finding.Severity != tc.wantSeverity {
				t.Errorf("findings = %+v, want %s %q", state.Findings, tc.wantSeverity, tc.wantTitle)
			}
		})
	}
}

func TestFileParsingProblems(t *testing.T) {
	t.Run("empty output", func(t *testing.T) {
		state := readState(t, map[string]fakeResult{wantStat: {out: "\n"}})
		if state.Files == nil || len(state.Files) != 0 || len(state.Findings) != 0 || len(state.Warnings) != 0 {
			t.Errorf("state = files %v findings %v warnings %v, want empty with no warning", state.Files, state.Findings, state.Warnings)
		}
	})

	t.Run("command failure", func(t *testing.T) {
		state := readState(t, map[string]fakeResult{wantStat: {err: errors.New("stat boom")}})
		if !hasWarningContaining(state.Warnings, "stat read failed") || !hasWarningContaining(state.Warnings, "stat boom") {
			t.Errorf("warnings = %v, want the failure and its error text", state.Warnings)
		}
	})

	t.Run("malformed line", func(t *testing.T) {
		state := readState(t, map[string]fakeResult{wantStat: {out: "640 root:shadow"}})
		if !hasWarningContaining(state.Warnings, "malformed stat line") {
			t.Errorf("warnings = %v, want the malformed-line warning", state.Warnings)
		}
	})

	t.Run("missing owner group separator", func(t *testing.T) {
		state := readState(t, map[string]fakeResult{wantStat: {out: "640 root /etc/shadow"}})
		if !hasWarningContaining(state.Warnings, "without owner:group") {
			t.Errorf("warnings = %v, want the owner:group warning", state.Warnings)
		}
	})

	t.Run("unparseable mode", func(t *testing.T) {
		state := readState(t, map[string]fakeResult{wantStat: {out: "abc root:root /etc/shadow"}})
		if len(state.Files) != 1 || state.Files[0].Assessment != assessmentUnknown {
			t.Fatalf("rows = %+v, want one unknown row", state.Files)
		}
		if !hasWarningContaining(state.Warnings, "unparseable mode") {
			t.Errorf("warnings = %v, want the mode warning", state.Warnings)
		}
	})
}

func TestAllSourcesEmpty(t *testing.T) {
	state := readState(t, map[string]fakeResult{
		wantSSH:      {},
		wantAppArmor: {},
		wantSELinux:  {},
		wantSysctl:   {},
		wantStat:     {},
	})
	if state.Findings == nil || len(state.Findings) != 0 {
		t.Errorf("findings = %v, want a non-nil empty slice", state.Findings)
	}
	if state.SSH == nil || state.Sysctls == nil || state.Files == nil {
		t.Errorf("arrays = ssh %v sysctls %v files %v, want non-nil", state.SSH, state.Sysctls, state.Files)
	}
	for _, want := range []string{
		"no readable sshd configuration",
		"apparmor state unknown",
		"selinux state unknown",
		"no kernel hardening values read",
	} {
		if !hasWarningContaining(state.Warnings, want) {
			t.Errorf("warnings = %v, want %q", state.Warnings, want)
		}
	}
	if state.Summary.Findings != 0 {
		t.Errorf("summary = %+v, want no findings", state.Summary)
	}
	if !state.ReadOnly {
		t.Error("readOnly = false, want true")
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
	if !hasWarningContaining(state.Warnings, "runner is nil") {
		t.Errorf("warnings = %v, want the nil-runner warning", state.Warnings)
	}
	if state.MAC.AppArmor != macUnknown || state.MAC.SELinux != macUnknown {
		t.Errorf("mac = %+v, want unknown", state.MAC)
	}
	if state.SSH == nil || state.Findings == nil || state.Sysctls == nil || state.Files == nil {
		t.Errorf("arrays must never be nil: %+v", state)
	}
	if !state.ReadOnly {
		t.Error("readOnly = false, want true")
	}
}

func TestReadContextCanceledBeforeCommand(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	r := newFakeRunner(healthyResults())
	_, err := New().Read(ctx, r, plugin.HostFacts{OSFamily: "linux"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if calls := r.callList(); len(calls) != 0 {
		t.Errorf("calls = %v, want none for a canceled context", calls)
	}
}

func TestReadContextCanceledAfterEachCommand(t *testing.T) {
	for n := 1; n <= 5; n++ {
		t.Run(fmt.Sprintf("after command %d", n), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			r := newFakeRunner(healthyResults())
			r.hook = func() {
				calls++
				if calls == n {
					cancel()
				}
			}
			_, err := New().Read(ctx, r, plugin.HostFacts{OSFamily: "linux"})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("error = %v, want context.Canceled", err)
			}
			if got := len(r.callList()); got != n {
				t.Errorf("calls = %d, want %d", got, n)
			}
		})
	}
}

func TestSummaryCounts(t *testing.T) {
	state := readState(t, map[string]fakeResult{
		wantSSH: {out: sshConfig(sshFile("/etc/ssh/sshd_config",
			sshLine(1, "PasswordAuthentication yes"),
			sshLine(2, "PermitEmptyPasswords yes"),
			sshLine(3, "Port 2222"),
		))},
	})
	// 3 SSH checks + 2 MAC checks + 4 sysctls from the healthy defaults.
	want := Summary{Findings: 3, Critical: 1, Warning: 1, Info: 1, Checks: 9}
	if state.Summary != want {
		t.Errorf("summary = %+v, want %+v", state.Summary, want)
	}
}

func TestFindingOrdering(t *testing.T) {
	state := readState(t, map[string]fakeResult{
		wantSSH: {out: sshConfig(
			sshFile("/etc/ssh/sshd_config.d/50-cloud-init.conf", sshLine(1, "PasswordAuthentication yes")),
			sshFile("/etc/ssh/sshd_config",
				sshLine(1, "PubkeyAuthentication no"),
				sshLine(2, "Port 2222"),
				sshLine(3, "PasswordAuthentication yes"),
				sshLine(4, "PermitEmptyPasswords yes"),
			),
		)},
		wantSELinux: {out: "0\n"},
		wantSysctl:  {out: sysctlWith("kptr_restrict", "0")},
	})
	want := []string{
		"ssh: empty passwords permitted",
		"mac: selinux is permissive",
		"ssh: password authentication enabled",
		"ssh: password authentication enabled",
		"ssh: public key authentication disabled",
		"ssh: non-default port 2222",
		"sysctl: kernel pointers are not restricted",
	}
	got := make([]string, 0, len(state.Findings))
	for _, finding := range state.Findings {
		got = append(got, finding.Title)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("titles = %v, want %v", got, want)
	}
	if state.Findings[2].Source != "/etc/ssh/sshd_config" || state.Findings[3].Source != "/etc/ssh/sshd_config.d/50-cloud-init.conf" {
		t.Errorf("same-title findings must be ordered by source: %+v", state.Findings[2:4])
	}
}

func TestReadDeterministic(t *testing.T) {
	results := map[string]fakeResult{
		wantSSH: {out: sshConfig(sshFile("/etc/ssh/sshd_config",
			sshLine(1, "PasswordAuthentication yes"),
			sshLine(2, "Port 2222"),
		))},
		wantAppArmor: {out: "N\n"},
		wantSELinux:  {out: "SELINUX=disabled\n"},
		wantSysctl:   {out: sysctlWith("randomize_va_space", "0")},
		wantStat:     {out: "644 root:root /etc/shadow"},
	}
	first := readState(t, results)
	second := readState(t, results)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("payloads differ between identical runs:\nfirst  = %+v\nsecond = %+v", first, second)
	}
}

func TestJSONShape(t *testing.T) {
	state := readState(t, map[string]fakeResult{
		wantSSH: {out: sshConfig(sshFile("/etc/ssh/sshd_config", sshLine(1, "PasswordAuthentication yes")))},
	})
	payload, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	text := string(payload)
	for _, want := range []string{
		`"summary":`, `"findings":[`, `"ssh":[`, `"mac":{"appArmor":"enabled","selinux":"enforcing"`,
		`"sysctls":[`, `"files":[]`, `"readOnly":true`, `"collectedAt":"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("payload = %s, want %s", text, want)
		}
	}
	if strings.Contains(text, `"warnings"`) {
		t.Errorf("payload = %s, want warnings omitted when empty", text)
	}

	empty, err := json.Marshal(readState(t, map[string]fakeResult{
		wantSSH: {}, wantAppArmor: {}, wantSELinux: {}, wantSysctl: {}, wantStat: {},
	}))
	if err != nil {
		t.Fatalf("marshal empty: %v", err)
	}
	for _, want := range []string{`"findings":[]`, `"ssh":[]`, `"sysctls":[]`, `"files":[]`} {
		if !strings.Contains(string(empty), want) {
			t.Errorf("payload = %s, want %s", empty, want)
		}
	}
}

func TestCollectedAt(t *testing.T) {
	data, err := New().Read(context.Background(), newFakeRunner(healthyResults()), plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	state := data.(State)
	stamp, err := time.Parse(time.RFC3339, state.CollectedAt)
	if err != nil {
		t.Fatalf("collectedAt %q is not RFC 3339: %v", state.CollectedAt, err)
	}
	if !strings.HasSuffix(state.CollectedAt, "Z") || stamp.Location() != time.UTC {
		t.Errorf("collectedAt = %q, want UTC", state.CollectedAt)
	}
}

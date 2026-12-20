// Package security reports the security posture of a host without changing
// anything: the authentication knobs configured in sshd_config, the mandatory
// access control state (AppArmor and SELinux), the kernel hardening sysctls and
// the permissions of sensitive files.
//
// Every source is world-readable and needs no package and no elevation on
// Linux, so the plugin declares no requirement. It is read-only: it never edits
// sshd_config, loads a MAC policy, writes a sysctl or changes a file mode.
//
// Read policy: the probe and read commands are fixed constant strings. Nothing
// read from the host is ever put back into a command, no host state is
// mutated, and a failed or malformed source becomes a warning instead of an
// error.
package security

import (
	"context"
	"fmt"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// PluginID is the canonical plugin identifier.
const PluginID = "system/security"

// Commands run by Probe and Read. They are fixed strings: nothing read from
// the host is ever interpolated into a command.
const (
	// probeCommand succeeds when the kernel exposes its sysctl tree.
	probeCommand = "test -d /proc/sys/kernel"
	// sshCommand prints every readable sshd config file with file markers and
	// line numbers ("== <file>" then nl -ba output), main config first.
	sshCommand = `for f in /etc/ssh/sshd_config /etc/ssh/sshd_config.d/*.conf; do if [ -r "$f" ]; then printf '== %s\n' "$f"; nl -ba "$f"; fi; done 2>/dev/null`
	// appArmorCommand prints "Y" or "N" for the AppArmor module.
	appArmorCommand = `cat /sys/module/apparmor/parameters/enabled 2>/dev/null`
	// selinuxCommand prints the SELinux enforce flag and the boot config.
	selinuxCommand = `cat /sys/fs/selinux/enforce 2>/dev/null; cat /etc/selinux/config 2>/dev/null`
	// sysctlCommand prints "<name>\t<value>" for each hardening sysctl; an
	// unreadable file leaves the value empty.
	sysctlCommand = `for f in randomize_va_space kptr_restrict dmesg_restrict perf_event_paranoid; do printf '%s\t' "$f"; cat "/proc/sys/kernel/$f" 2>/dev/null; done`
	// statCommand prints "<mode> <owner>:<group> <path>" for sensitive files.
	statCommand = `stat -c '%a %U:%G %n' /etc/shadow /etc/ssh/ssh_host_ed25519_key /etc/ssh/ssh_host_rsa_key 2>/dev/null`
)

func init() { _ = plugin.Register(New()) }

var (
	_ plugin.Plugin               = (*Plugin)(nil)
	_ plugin.Reader               = (*Plugin)(nil)
	_ newapi.DataCollectionPlugin = (*Plugin)(nil)
)

// Finding is one security observation. Severity is exactly "critical",
// "warning" or "info".
type Finding struct {
	Severity string `json:"severity"`
	Category string `json:"category"` // ssh, mac, sysctl or file
	Title    string `json:"title"`
	Detail   string `json:"detail"`
	Source   string `json:"source"`
}

// SSHDirective is one checked keyword occurrence in an sshd config file.
// Value is reported verbatim per occurrence: when files disagree the effective
// value is never guessed, and Note names the conflicting occurrences instead.
type SSHDirective struct {
	Name        string `json:"name"` // lowercased keyword
	Value       string `json:"value"`
	File        string `json:"file"`
	Line        int    `json:"line"`
	Conditional bool   `json:"conditional,omitempty"` // inside a Match block
	Note        string `json:"note,omitempty"`
}

// MACState is the mandatory access control state of the host.
type MACState struct {
	AppArmor      string `json:"appArmor"` // enabled, disabled or unknown
	SELinux       string `json:"selinux"`  // enforcing, permissive, disabled or unknown
	SELinuxPolicy string `json:"selinuxPolicy,omitempty"`
}

// Sysctl is one kernel hardening knob with its assessment.
type Sysctl struct {
	Name       string `json:"name"`
	Value      string `json:"value"`
	Assessment string `json:"assessment"` // ok, warning, info or unknown
}

// SensitiveFile is one sensitive path with the permissions stat reported.
type SensitiveFile struct {
	Path       string `json:"path"`
	Mode       string `json:"mode"`
	Owner      string `json:"owner"`
	Group      string `json:"group"`
	Assessment string `json:"assessment"` // ok, critical, warning or unknown
}

// Summary aggregates every finding and check evaluated, before any list cap.
type Summary struct {
	Findings int `json:"findings"`
	Critical int `json:"critical"`
	Warning  int `json:"warning"`
	Info     int `json:"info"`
	Checks   int `json:"checks"`
}

// State is the structured payload returned by Read.
type State struct {
	Summary     Summary         `json:"summary"`
	Findings    []Finding       `json:"findings"` // always [], never null
	SSH         []SSHDirective  `json:"ssh"`      // always [], never null
	MAC         MACState        `json:"mac"`
	Sysctls     []Sysctl        `json:"sysctls"` // always [], never null
	Files       []SensitiveFile `json:"files"`   // always [], never null
	Truncated   bool            `json:"truncated"`
	Warnings    []string        `json:"warnings,omitempty"`
	ReadOnly    bool            `json:"readOnly"`
	CollectedAt string          `json:"collectedAt"`
}

// Plugin implements the read-only host security posture inventory.
type Plugin struct{}

// New returns a new security plugin.
func New() *Plugin { return &Plugin{} }

// Meta returns metadata for the security posture inventory.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindSystem,
		Name:        "security",
		Label:       "Security",
		Icon:        "shield",
		Order:       28,
		Description: "Host security posture: sshd authentication, MAC state, kernel hardening sysctls and sensitive file permissions",
	}
}

// Compatible reports whether the host can expose the security sources. Windows
// and router/switch hosts have no sshd_config, SELinux/AppArmor or /proc/sys,
// so they are excluded; Probe decides real availability on everything else.
func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	return h.OSFamily != "windows" && h.OSFamily != "router_switch"
}

// Requirements is empty on purpose: every source is world-readable and
// baseline on Linux, so no host package is installed and nothing is written.
func (p *Plugin) Requirements() plugin.Requirements {
	return plugin.Requirements{}
}

// CollectionSchedule returns the standard system-kind polling cadence.
func (p *Plugin) CollectionSchedule() newapi.CollectionSchedule {
	return newapi.DefaultScheduleForKind(plugin.KindSystem)
}

// CollectionSchema documents the v2 payload emitted by Read.
func (p *Plugin) CollectionSchema() newapi.CollectionSchema {
	return newapi.CollectionSchema{
		Version:     "v2",
		RootKey:     "security",
		Description: p.Meta().Description,
	}
}

// Probe checks that /proc/sys/kernel exists. It never returns an error.
func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	if r == nil {
		return plugin.Detection{Detected: false, Status: "OFFLINE", Error: "runner is nil"}, nil
	}
	if _, err := r.RunCommand(ctx, probeCommand); err != nil {
		return plugin.Detection{
			Detected: false,
			Status:   "UNAVAILABLE",
			Error:    fmt.Sprintf("proc sysctl tree not available: %v", err),
		}, nil
	}
	return plugin.Detection{Detected: true, Status: "ONLINE", Details: "sshd config, AppArmor/SELinux, kernel sysctls, sensitive file modes"}, nil
}

// Read collects the security posture. A command failure is a warning with an
// honest partial payload; only context cancellation or deadline expiry is an
// error.
func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	state := State{
		Findings: []Finding{},
		SSH:      []SSHDirective{},
		Sysctls:  []Sysctl{},
		Files:    []SensitiveFile{},
		ReadOnly: true,
	}
	if r == nil {
		state.MAC = MACState{AppArmor: macUnknown, SELinux: macUnknown}
		state.Warnings = append(state.Warnings, "runner is nil")
		state.CollectedAt = collectedAt()
		return state, nil
	}
	checks := 0

	sshOut, sshErr := r.RunCommand(ctx, sshCommand)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sshRows, sshFindings, sshChecks, sshWarnings := parseSSH(sshOut, sshErr)
	if len(sshRows) > maxSSHDirectives {
		sshWarnings = append(sshWarnings, fmt.Sprintf("ssh: directive list truncated to %d entries: %d dropped", maxSSHDirectives, len(sshRows)-maxSSHDirectives))
		sshRows = sshRows[:maxSSHDirectives]
		state.Truncated = true
	}
	state.SSH = sshRows
	state.Findings = append(state.Findings, sshFindings...)
	state.Warnings = append(state.Warnings, sshWarnings...)
	checks += sshChecks

	appArmorOut, appArmorErr := r.RunCommand(ctx, appArmorCommand)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	selinuxOut, selinuxErr := r.RunCommand(ctx, selinuxCommand)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	mac, macFindings, macChecks, macWarnings := parseMAC(appArmorOut, selinuxOut, appArmorErr, selinuxErr)
	state.MAC = mac
	state.Findings = append(state.Findings, macFindings...)
	state.Warnings = append(state.Warnings, macWarnings...)
	checks += macChecks

	sysctlOut, sysctlErr := r.RunCommand(ctx, sysctlCommand)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sysctls, sysctlFindings, sysctlChecks, sysctlWarnings := parseSysctls(sysctlOut, sysctlErr)
	state.Sysctls = sysctls
	state.Findings = append(state.Findings, sysctlFindings...)
	state.Warnings = append(state.Warnings, sysctlWarnings...)
	checks += sysctlChecks

	statOut, statErr := r.RunCommand(ctx, statCommand)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	files, fileFindings, fileChecks, fileWarnings := parseFiles(statOut, statErr)
	state.Files = files
	state.Findings = append(state.Findings, fileFindings...)
	state.Warnings = append(state.Warnings, fileWarnings...)
	checks += fileChecks

	sortFindings(state.Findings)
	state.Summary = summarize(state.Findings, checks)
	state.CollectedAt = collectedAt()
	return state, nil
}

// collectedAt is the RFC 3339 UTC timestamp of the read.
func collectedAt() string { return time.Now().UTC().Format(time.RFC3339) }

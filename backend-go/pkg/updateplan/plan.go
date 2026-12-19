// Package updateplan turns cached per-host package data into a read-only,
// cross-host OS update plan. It is deliberately pure: it performs no I/O, runs
// no commands, stages no Ansible tasks and mutates nothing. The HTTP handler in
// handler.go only reads the host cache and renders this plan.
package updateplan

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// StepKind identifies one phase of a host's update plan.
type StepKind string

const (
	// StepDrain stops or migrates running workloads before disruptive work.
	StepDrain StepKind = "drain"
	// StepUpdate applies (or stages) pending package updates.
	StepUpdate StepKind = "update"
	// StepReboot reboots the host or activates a staged image.
	StepReboot StepKind = "reboot"
	// StepVerify checks the post-conditions after the other steps.
	StepVerify StepKind = "verify"
)

// RiskLevel ranks a host plan by how disruptive it is.
type RiskLevel string

const (
	// RiskHigh marks security updates and any plan that needs a reboot.
	RiskHigh RiskLevel = "high"
	// RiskMedium marks ordinary pending updates.
	RiskMedium RiskLevel = "medium"
	// RiskLow marks hosts that are current (or have no usable data).
	RiskLow RiskLevel = "low"
)

// Update is one normalized pending package update.
type Update struct {
	Name           string `json:"name"`
	CurrentVersion string `json:"currentVersion,omitempty"`
	NewVersion     string `json:"newVersion,omitempty"`
	Security       bool   `json:"security"`
}

// HostUpdateState is the normalized per-host input to the planner. It is built
// from the host inventory, the cached package payload and the cached container
// state; the planner itself never reads them.
type HostUpdateState struct {
	HostID           string   `json:"hostId"`
	Hostname         string   `json:"hostname"`
	Manager          string   `json:"manager"`
	Immutable        bool     `json:"immutable"`
	Updates          []Update `json:"updates"`
	RebootRequired   bool     `json:"rebootRequired"`
	RunningWorkloads int      `json:"runningWorkloads"`
	// HasData is false when the host has no usable cached package payload
	// (missing section, malformed JSON, or a read error). The planner then
	// emits a blocker instead of pretending the host is current.
	HasData bool `json:"hasData"`
}

// Step is one ordered action in a host plan.
type Step struct {
	Kind   StepKind `json:"kind"`
	Title  string   `json:"title"`
	Detail string   `json:"detail"`
}

// HostPlan is the deterministic plan for a single host.
type HostPlan struct {
	HostID   string    `json:"hostId"`
	Hostname string    `json:"hostname"`
	Manager  string    `json:"manager"`
	Risk     RiskLevel `json:"risk"`
	Steps    []Step    `json:"steps"`
	Blockers []string  `json:"blockers"`
	Warnings []string  `json:"warnings"`
}

// Totals aggregates the fleet-wide plan.
type Totals struct {
	Hosts           int `json:"hosts"`
	Updates         int `json:"updates"`
	SecurityUpdates int `json:"securityUpdates"`
	Reboots         int `json:"reboots"`
	Drains          int `json:"drains"`
	BlockedHosts    int `json:"blockedHosts"`
	HighRiskHosts   int `json:"highRiskHosts"`
	MediumRiskHosts int `json:"mediumRiskHosts"`
	LowRiskHosts    int `json:"lowRiskHosts"`
}

// Plan is the cross-host update plan returned by the API.
type Plan struct {
	Hosts       []HostPlan `json:"hosts"`
	Totals      Totals     `json:"totals"`
	OverallRisk RiskLevel  `json:"overallRisk"`
	GeneratedAt string     `json:"generatedAt"`
}

// Options tunes plan generation.
type Options struct {
	// DrainEnabled inserts a drain step before disruptive work when the host
	// has running workloads. The zero value is false; use DefaultOptions for
	// the default (true).
	DrainEnabled bool
	// Now is the injectable clock used for Plan.GeneratedAt. nil means
	// time.Now.
	Now func() time.Time
}

// DefaultOptions returns Options with draining enabled and the system clock.
func DefaultOptions() Options {
	return Options{DrainEnabled: true, Now: time.Now}
}

// knownManagers lists the package managers ATC's package plugins report.
var knownManagers = map[string]bool{
	"apt":        true,
	"dnf":        true,
	"yum":        true,
	"apk":        true,
	"bootc":      true,
	"rpm-ostree": true,
	"rpm_ostree": true,
	"ostree":     true,
}

// isImmutableManager reports whether the manager ships an immutable OS image
// whose update only takes effect after a reboot.
func isImmutableManager(manager string) bool {
	switch manager {
	case "bootc", "rpm-ostree", "rpm_ostree", "ostree":
		return true
	default:
		return false
	}
}

// normalizeManager lower-cases and trims a manager name, defaulting to
// "unknown" so the plan never carries an empty manager.
func normalizeManager(manager string) string {
	m := strings.ToLower(strings.TrimSpace(manager))
	if m == "" {
		return "unknown"
	}
	return m
}

// normalizeUpdates trims, drops empty entries and sorts updates by name and
// version so identical inputs always produce identical plans.
func normalizeUpdates(updates []Update) []Update {
	out := make([]Update, 0, len(updates))
	for _, u := range updates {
		u.Name = strings.TrimSpace(u.Name)
		u.CurrentVersion = strings.TrimSpace(u.CurrentVersion)
		u.NewVersion = strings.TrimSpace(u.NewVersion)
		if u.Name == "" && u.CurrentVersion == "" && u.NewVersion == "" {
			continue
		}
		if u.Name == "" {
			u.Name = "unknown package"
		}
		out = append(out, u)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		if out[i].NewVersion != out[j].NewVersion {
			return out[i].NewVersion < out[j].NewVersion
		}
		return out[i].CurrentVersion < out[j].CurrentVersion
	})
	return out
}

// countSecurity returns how many updates are security relevant.
func countSecurity(updates []Update) int {
	n := 0
	for _, u := range updates {
		if u.Security {
			n++
		}
	}
	return n
}

// plural returns the English plural suffix for n.
func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// BuildHostPlan applies the deterministic planning rules to one host.
//
//   - No cached data -> a blocker and no steps.
//   - Nothing pending and no reboot required -> a single verify step.
//   - Pending updates -> drain (optional), update, reboot (immutable image or
//     reboot required) and verify steps.
//   - Reboot required without pending updates -> reboot and verify steps.
//
// Risk is high for security updates or any reboot, medium for other updates,
// and low otherwise.
func BuildHostPlan(state HostUpdateState, opts Options) HostPlan {
	hostname := strings.TrimSpace(state.Hostname)
	if hostname == "" {
		hostname = strings.TrimSpace(state.HostID)
	}
	manager := normalizeManager(state.Manager)
	plan := HostPlan{
		HostID:   state.HostID,
		Hostname: hostname,
		Manager:  manager,
		Risk:     RiskLow,
		Steps:    []Step{},
		Blockers: []string{},
		Warnings: []string{},
	}

	if !state.HasData {
		plan.Blockers = append(plan.Blockers, "no cached package data for this host")
		return plan
	}

	if manager == "unknown" {
		plan.Warnings = append(plan.Warnings, "no package manager reported by the cached data; planning generic update steps")
	} else if !knownManagers[manager] {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("unknown package manager %q; planning generic update steps", manager))
	}

	updates := normalizeUpdates(state.Updates)
	immutable := state.Immutable || isImmutableManager(manager)
	rebootRequired := state.RebootRequired

	if len(updates) == 0 && !rebootRequired {
		plan.Steps = append(plan.Steps, Step{
			Kind:   StepVerify,
			Title:  "Host is already current",
			Detail: "No pending package updates and no reboot required.",
		})
		return plan
	}

	if state.RunningWorkloads > 0 && opts.DrainEnabled {
		plan.Steps = append(plan.Steps, Step{
			Kind:   StepDrain,
			Title:  "Drain running workloads",
			Detail: fmt.Sprintf("Stop or migrate %d running workload%s before touching this host.", state.RunningWorkloads, plural(state.RunningWorkloads)),
		})
	}

	if len(updates) > 0 {
		plan.Steps = append(plan.Steps, buildUpdateStep(manager, immutable, updates))
	}

	rebooted := false
	if rebootRequired || (immutable && len(updates) > 0) {
		plan.Steps = append(plan.Steps, buildRebootStep(manager, immutable))
		plan.Risk = RiskHigh
		rebooted = true
	}

	plan.Steps = append(plan.Steps, buildVerifyStep(len(updates) > 0, rebooted))

	if countSecurity(updates) > 0 {
		plan.Risk = RiskHigh
	} else if plan.Risk != RiskHigh && len(updates) > 0 {
		plan.Risk = RiskMedium
	}

	return plan
}

// buildUpdateStep describes the update phase for one host.
func buildUpdateStep(manager string, immutable bool, updates []Update) Step {
	security := countSecurity(updates)
	if immutable {
		return Step{
			Kind:  StepUpdate,
			Title: fmt.Sprintf("Stage %d OS image update%s", len(updates), plural(len(updates))),
			Detail: fmt.Sprintf(
				"Stage the new image with %s; the running system stays unchanged until reboot. %d item%s staged (%d security).",
				manager, len(updates), plural(len(updates)), security,
			),
		}
	}
	return Step{
		Kind:  StepUpdate,
		Title: fmt.Sprintf("Apply %d package update%s", len(updates), plural(len(updates))),
		Detail: fmt.Sprintf(
			"Apply pending updates with %s: %d package%s (%d security).",
			manager, len(updates), plural(len(updates)), security,
		),
	}
}

// buildRebootStep describes the reboot phase for one host.
func buildRebootStep(manager string, immutable bool) Step {
	if immutable {
		return Step{
			Kind:   StepReboot,
			Title:  "Reboot into the staged image",
			Detail: fmt.Sprintf("Reboot to activate the %s deployment, then confirm the expected image is booted.", manager),
		}
	}
	return Step{
		Kind:   StepReboot,
		Title:  "Reboot the host",
		Detail: "Reboot to finish kernel or system updates, then confirm the host is back online.",
	}
}

// buildVerifyStep describes the post-conditions checked after a run.
func buildVerifyStep(hadUpdates, rebooted bool) Step {
	detail := "Expect 0 pending updates"
	if rebooted {
		detail += ", reboot-required cleared"
	}
	detail += " and the host reachable."
	title := "Verify updates applied"
	if !hadUpdates {
		title = "Verify reboot completed"
	}
	return Step{Kind: StepVerify, Title: title, Detail: detail}
}

// riskRank orders risk levels from low to high.
func riskRank(risk RiskLevel) int {
	switch risk {
	case RiskHigh:
		return 3
	case RiskMedium:
		return 2
	default:
		return 1
	}
}

// maxRisk returns the higher of two risk levels.
func maxRisk(a, b RiskLevel) RiskLevel {
	if riskRank(b) > riskRank(a) {
		return b
	}
	return a
}

// BuildPlan aggregates per-host plans into a fleet plan. Hosts are ordered by
// risk (highest first), then hostname, then host ID, so the same input always
// marshals to the same JSON regardless of input order.
func BuildPlan(states []HostUpdateState, opts Options) Plan {
	hosts := make([]HostPlan, 0, len(states))
	totals := Totals{}
	overall := RiskLow

	for _, state := range states {
		host := BuildHostPlan(state, opts)
		hosts = append(hosts, host)

		updates := normalizeUpdates(state.Updates)
		if state.HasData {
			totals.Updates += len(updates)
			totals.SecurityUpdates += countSecurity(updates)
		}
		for _, step := range host.Steps {
			switch step.Kind {
			case StepReboot:
				totals.Reboots++
			case StepDrain:
				totals.Drains++
			}
		}
		if len(host.Blockers) > 0 {
			totals.BlockedHosts++
		}
		switch host.Risk {
		case RiskHigh:
			totals.HighRiskHosts++
		case RiskMedium:
			totals.MediumRiskHosts++
		default:
			totals.LowRiskHosts++
		}
		overall = maxRisk(overall, host.Risk)
	}
	totals.Hosts = len(hosts)

	sort.SliceStable(hosts, func(i, j int) bool {
		ri, rj := riskRank(hosts[i].Risk), riskRank(hosts[j].Risk)
		if ri != rj {
			return ri > rj
		}
		if hosts[i].Hostname != hosts[j].Hostname {
			return hosts[i].Hostname < hosts[j].Hostname
		}
		return hosts[i].HostID < hosts[j].HostID
	})

	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}

	return Plan{
		Hosts:       hosts,
		Totals:      totals,
		OverallRisk: overall,
		GeneratedAt: now().UTC().Format(time.RFC3339),
	}
}

// Package cron inventories scheduled jobs on a host: systemd timers plus the
// cron entries from /etc/crontab, /etc/cron.d and the connecting user's
// crontab. It is read-only and never executes a parsed command.
package cron

import (
	"context"
	"fmt"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// PluginID is the canonical plugin identifier.
const PluginID = "system/cron"

// Commands run by Probe and Read. Every source is optional, so each Read
// command suppresses stderr and a failure becomes a warning.
const (
	probeCommand         = "command -v systemctl >/dev/null 2>&1 || test -r /etc/crontab"
	timersCommand        = "systemctl list-timers --all --no-pager --no-legend 2>/dev/null"
	systemCrontabCommand = "cat /etc/crontab 2>/dev/null"
	cronDCommand         = `for f in /etc/cron.d/*; do echo "== $f"; cat "$f"; done 2>/dev/null`
	userCrontabCommand   = "crontab -l 2>/dev/null"
)

func init() { _ = plugin.Register(New()) }

var (
	_ plugin.Plugin               = (*Plugin)(nil)
	_ plugin.Reader               = (*Plugin)(nil)
	_ newapi.DataCollectionPlugin = (*Plugin)(nil)
)

// Timer is one systemd timer row from `systemctl list-timers --all`. The
// timestamp fields are kept verbatim, including "n/a".
type Timer struct {
	Unit      string `json:"unit"`
	Activates string `json:"activates"`
	Next      string `json:"next"`
	Left      string `json:"left"`
	Last      string `json:"last"`
	Passed    string `json:"passed"`
}

// CronJob is one active entry from a cron file or the user crontab. Command is
// display-only: ATC never executes it.
type CronJob struct {
	Origin   string `json:"origin"`
	Line     int    `json:"line"`
	User     string `json:"user,omitempty"`
	Schedule string `json:"schedule"`
	Command  string `json:"command"`
}

// State is the structured payload returned by Read.
type State struct {
	Source   string    `json:"source"`
	Timers   []Timer   `json:"timers"`
	CronJobs []CronJob `json:"cronJobs"`
	Warnings []string  `json:"warnings,omitempty"`
}

// Plugin implements the read-only scheduled-jobs inventory.
type Plugin struct{}

// New returns a new cron plugin.
func New() *Plugin { return &Plugin{} }

// Meta returns metadata for the scheduled-jobs inventory.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindSystem,
		Name:        "cron",
		Label:       "Scheduled Jobs",
		Icon:        "schedule",
		Order:       35,
		Description: "Lists cron entries and systemd timers",
	}
}

// Compatible reports whether the host can expose systemd timers or cron files.
func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	return h.OSFamily != "windows" && h.OSFamily != "router_switch"
}

// Requirements is empty on purpose: systemd and cron are base system tools, so
// no host package is needed and nothing is installed.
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
		RootKey:     "cron",
		Description: "Scheduled jobs from systemd timers and cron files: units, schedules, commands and per-source warnings",
	}
}

// Probe checks for systemctl or a readable /etc/crontab with one command. It
// never returns an error.
func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	if r == nil {
		return plugin.Detection{Detected: false, Status: "OFFLINE", Error: "runner is nil"}, nil
	}
	if _, err := r.RunCommand(ctx, probeCommand); err != nil {
		return plugin.Detection{
			Detected: false,
			Status:   "UNAVAILABLE",
			Error:    fmt.Sprintf("systemctl and /etc/crontab are both unavailable: %v", err),
		}, nil
	}
	return plugin.Detection{Detected: true, Status: "ONLINE", Details: "systemctl or /etc/crontab"}, nil
}

// Read collects systemd timers and cron entries. A command failure is a
// warning with the other sources still collected; only context cancellation or
// deadline expiry is an error.
func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	state := State{Source: "cron", Timers: []Timer{}, CronJobs: []CronJob{}}
	if r == nil {
		state.Warnings = append(state.Warnings, "runner is nil")
		return state, nil
	}

	out, ok, err := runSource(ctx, r, timersCommand, "systemctl list-timers", &state.Warnings)
	if err != nil {
		return nil, err
	}
	if ok {
		timers, warnings := parseTimers(out)
		state.Timers = append(state.Timers, timers...)
		state.Warnings = append(state.Warnings, warnings...)
	}

	out, ok, err = runSource(ctx, r, systemCrontabCommand, "cat /etc/crontab", &state.Warnings)
	if err != nil {
		return nil, err
	}
	if ok {
		jobs, warnings := parseCronFile(out, "/etc/crontab", true)
		state.CronJobs = append(state.CronJobs, jobs...)
		state.Warnings = append(state.Warnings, warnings...)
	}

	out, ok, err = runSource(ctx, r, cronDCommand, "/etc/cron.d inventory", &state.Warnings)
	if err != nil {
		return nil, err
	}
	if ok {
		jobs, warnings := parseCronD(out)
		state.CronJobs = append(state.CronJobs, jobs...)
		state.Warnings = append(state.Warnings, warnings...)
	}

	out, ok, err = runSource(ctx, r, userCrontabCommand, "crontab -l", &state.Warnings)
	if err != nil {
		return nil, err
	}
	if ok {
		jobs, warnings := parseCronFile(out, "crontab", false)
		state.CronJobs = append(state.CronJobs, jobs...)
		state.Warnings = append(state.Warnings, warnings...)
	}

	state.Timers = finalizeTimers(state.Timers, &state.Warnings)
	state.CronJobs = finalizeCronJobs(state.CronJobs, &state.Warnings)
	if len(state.Timers) == 0 && len(state.CronJobs) == 0 {
		state.Warnings = append(state.Warnings, "no scheduled jobs reported")
	}
	return state, nil
}

// runSource runs one optional inventory command. A command failure is recorded
// as a warning and reports ok=false; only context cancellation or deadline
// expiry is returned as an error.
func runSource(ctx context.Context, r plugin.Runner, command, label string, warnings *[]string) (string, bool, error) {
	out, err := r.RunCommand(ctx, command)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", false, ctxErr
	}
	if err != nil {
		*warnings = append(*warnings, fmt.Sprintf("%s failed: %v", label, err))
		return "", false, nil
	}
	return out, true, nil
}

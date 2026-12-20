// Package processes reports the processes running on a host: one row per
// process with its PID, parent PID, owner, state, CPU and memory percentages,
// resident and virtual memory, elapsed seconds and command name, plus a
// summary with per-state counts and the load average.
//
// The only data sources are `ps` (procps) and /proc/loadavg, both
// world-readable and baseline on Linux, so the plugin needs no package, no
// elevation and no root. It is read-only: it never signals, renices or
// otherwise changes a process.
//
// Read policy: the probe and read commands are fixed constant strings.
// Nothing read from the host is ever put back into a command, no host state is
// mutated, and a failed or malformed source becomes a warning instead of an
// error.
package processes

import (
	"context"
	"fmt"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// PluginID is the canonical plugin identifier.
const PluginID = "system/processes"

// Commands run by Probe and Read. They are fixed strings: nothing read from
// the host is ever interpolated into a command.
const (
	// probeCommand succeeds when procps is installed.
	probeCommand = "command -v ps >/dev/null 2>&1"
	// listCommand prints every process, one per line, with a stable column
	// order and no header:
	//   pid ppid user stat pcpu pmem rss vsz etimes comm
	// rss and vsz are KiB, pcpu and pmem are percentages, etimes is elapsed
	// seconds and comm is the executable name (it may contain spaces).
	// --sort=-pcpu asks ps for the heaviest processes first, but the parser
	// sorts again so a different ps implementation cannot change the payload.
	listCommand = "ps -eo pid=,ppid=,user=,stat=,pcpu=,pmem=,rss=,vsz=,etimes=,comm= --sort=-pcpu"
	// loadCommand reads the 1/5/15 minute load averages.
	loadCommand = "cat /proc/loadavg"
)

func init() { _ = plugin.Register(New()) }

var (
	_ plugin.Plugin               = (*Plugin)(nil)
	_ plugin.Reader               = (*Plugin)(nil)
	_ newapi.DataCollectionPlugin = (*Plugin)(nil)
)

// Process is one running process as printed by ps.
type Process struct {
	PID            int     `json:"pid"`
	PPID           int     `json:"ppid"`
	User           string  `json:"user"`
	Stat           string  `json:"stat"`  // raw ps state code, e.g. "Sl+"
	State          string  `json:"state"` // decoded first letter of Stat
	CPUPercent     float64 `json:"cpuPercent"`
	MemPercent     float64 `json:"memPercent"`
	RSSBytes       int64   `json:"rssBytes"`       // resident set size, rss KiB * 1024
	VirtualBytes   int64   `json:"virtualBytes"`   // virtual memory size, vsz KiB * 1024
	ElapsedSeconds int64   `json:"elapsedSeconds"` // etimes: seconds since the process started
	Command        string  `json:"command"`        // comm, possibly containing spaces
}

// Summary aggregates every row seen before the visible-list cap, so it stays
// meaningful when the list is truncated.
type Summary struct {
	Total     int     `json:"total"`
	Running   int     `json:"running"`
	Sleeping  int     `json:"sleeping"`
	Zombie    int     `json:"zombie"`
	Stopped   int     `json:"stopped"`
	Load1     float64 `json:"load1"`
	Load5     float64 `json:"load5"`
	Load15    float64 `json:"load15"`
	Truncated bool    `json:"truncated"`
}

// State is the structured payload returned by Read.
type State struct {
	Source    string    `json:"source"`    // "ps"
	Processes []Process `json:"processes"` // always [], never null
	Summary   Summary   `json:"summary"`
	Warnings  []string  `json:"warnings,omitempty"`
}

// Plugin implements the read-only running-process inventory.
type Plugin struct{}

// New returns a new processes plugin.
func New() *Plugin { return &Plugin{} }

// Meta returns metadata for the process inventory.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindSystem,
		Name:        "processes",
		Label:       "Processes",
		Icon:        "memory",
		Order:       26,
		Description: "Running processes with CPU/memory usage, state counts and load average",
	}
}

// Compatible reports whether the host can expose procps and /proc. Windows
// and router/switch hosts have neither, so they are excluded; Probe decides
// real availability on everything else.
func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	return h.OSFamily != "windows" && h.OSFamily != "router_switch"
}

// Requirements is empty on purpose: procps is baseline on Linux, so no host
// package is installed and nothing is written. A host without ps is a clean
// UNAVAILABLE from Probe.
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
		RootKey:     "processes",
		Description: p.Meta().Description,
	}
}

// Probe checks that ps exists. It never returns an error.
func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	if r == nil {
		return plugin.Detection{Detected: false, Status: "OFFLINE", Error: "runner is nil"}, nil
	}
	if _, err := r.RunCommand(ctx, probeCommand); err != nil {
		return plugin.Detection{
			Detected: false,
			Status:   "UNAVAILABLE",
			Error:    fmt.Sprintf("ps command not available: %v", err),
		}, nil
	}
	return plugin.Detection{Detected: true, Status: "ONLINE", Details: "procps ps"}, nil
}

// Read collects the running-process inventory. A command failure is a warning
// with an honest empty payload (for ps) or the process list kept (for the load
// average); only context cancellation or deadline expiry is an error.
func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	state := State{Source: "ps", Processes: []Process{}}
	if r == nil {
		state.Warnings = append(state.Warnings, "runner is nil")
		return state, nil
	}

	out, err := r.RunCommand(ctx, listCommand)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		// ps itself failed: report its error text and no rows rather than a
		// partial or invented list.
		state.Warnings = append(state.Warnings, fmt.Sprintf("%s failed: %v", listCommand, err))
		return state, nil
	}

	state.Processes, state.Summary, state.Warnings = parseProcesses(out)

	loadOut, err := r.RunCommand(ctx, loadCommand)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		state.Warnings = append(state.Warnings, fmt.Sprintf("%s failed: %v", loadCommand, err))
		return state, nil
	}
	load1, load5, load15, loadWarnings := parseLoadAverage(loadOut)
	state.Summary.Load1, state.Summary.Load5, state.Summary.Load15 = load1, load5, load15
	state.Warnings = append(state.Warnings, loadWarnings...)
	return state, nil
}

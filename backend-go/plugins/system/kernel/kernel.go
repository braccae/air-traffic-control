// Package kernel reports read-only kernel state of a host: the running
// release and architecture, loaded modules, taint flags, uptime, boot cmdline,
// and whether a reboot or kernel update is pending. Every source is
// world-readable /proc or /boot content, so the plugin needs no package, no
// elevation and no root.
package kernel

import (
	"context"
	"fmt"
	"strings"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// PluginID is the canonical plugin identifier.
const PluginID = "system/kernel"

// Commands run by Probe and Read. They are fixed strings: nothing read from the
// host is ever interpolated into a command.
const (
	probeCommand            = "test -r /proc/version && test -r /proc/modules"
	releaseCommand          = "uname -r"
	archCommand             = "uname -m"
	versionCommand          = "cat /proc/version"
	cmdlineCommand          = "cat /proc/cmdline"
	modulesCommand          = "cat /proc/modules"
	taintCommand            = "cat /proc/sys/kernel/tainted"
	uptimeCommand           = "cat /proc/uptime"
	bootIDCommand           = "cat /proc/sys/kernel/random/boot_id"
	rebootFlagCommand       = "cat /var/run/reboot-required 2>/dev/null || true"
	rebootPackagesCommand   = "cat /var/run/reboot-required.pkgs 2>/dev/null || true"
	installedKernelsCommand = "ls -1 /boot/vmlinuz-* 2>/dev/null | sort -V 2>/dev/null || true"
)

func init() { _ = plugin.Register(New()) }

var (
	_ plugin.Plugin               = (*Plugin)(nil)
	_ plugin.Reader               = (*Plugin)(nil)
	_ newapi.DataCollectionPlugin = (*Plugin)(nil)
)

// Module is one loaded kernel module from /proc/modules.
type Module struct {
	Name         string   `json:"name"`
	SizeBytes    int64    `json:"sizeBytes"`
	RefCount     int      `json:"refCount"`
	Dependencies []string `json:"dependencies"`    // always [], never null
	State        string   `json:"state,omitempty"` // Live, Loading, Unloading
}

// State is the structured payload returned by Read.
type State struct {
	Source                string   `json:"source"` // "proc"
	Release               string   `json:"release"`
	Arch                  string   `json:"arch,omitempty"`
	Version               string   `json:"version,omitempty"` // raw /proc/version line
	BootID                string   `json:"bootId,omitempty"`
	UptimeSeconds         float64  `json:"uptimeSeconds"`
	Cmdline               string   `json:"cmdline,omitempty"`
	CmdlineArgs           []string `json:"cmdlineArgs"` // always []
	Modules               []Module `json:"modules"`     // always []
	Tainted               int      `json:"tainted"`
	TaintedFlags          []string `json:"taintedFlags"` // always []
	RebootRequired        bool     `json:"rebootRequired"`
	RebootPackages        []string `json:"rebootPackages"` // always []
	BootKernels           []string `json:"bootKernels"`    // version suffixes, always []
	NewestInstalledKernel string   `json:"newestInstalledKernel,omitempty"`
	KernelUpdatePending   bool     `json:"kernelUpdatePending"`
	Summary               Summary  `json:"summary"`
	Warnings              []string `json:"warnings,omitempty"`
}

// Summary aggregates the kernel state for quick display.
type Summary struct {
	Modules             int  `json:"modules"`
	Tainted             bool `json:"tainted"`
	RebootRequired      bool `json:"rebootRequired"`
	KernelUpdatePending bool `json:"kernelUpdatePending"`
}

// Plugin implements the read-only kernel-state capability.
type Plugin struct{}

// New returns a new kernel plugin.
func New() *Plugin { return &Plugin{} }

// Meta returns metadata for kernel state.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindSystem,
		Name:        "kernel",
		Label:       "Kernel",
		Icon:        "memory",
		Order:       25,
		Description: "Running kernel, loaded modules, taint, boot cmdline and pending reboot",
	}
}

// Compatible reports whether the host can expose Linux kernel state. Windows
// and router/switch hosts have no /proc.
func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	return h.OSFamily != "windows" && h.OSFamily != "router_switch"
}

// Requirements is empty on purpose: the kernel provides /proc and /boot, so no
// host package is needed and nothing is installed.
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
		RootKey:     "kernel",
		Description: "Kernel release, architecture, loaded modules, taint flags, uptime, boot cmdline, installed kernels and pending reboot/update state",
	}
}

// Probe checks that /proc/version and /proc/modules are readable. It never
// returns an error.
func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	if r == nil {
		return plugin.Detection{Detected: false, Status: "OFFLINE", Error: "runner is nil"}, nil
	}
	if _, err := r.RunCommand(ctx, probeCommand); err != nil {
		return plugin.Detection{
			Detected: false,
			Status:   "UNAVAILABLE",
			Error:    fmt.Sprintf("/proc/version or /proc/modules is not readable: %v", err),
		}, nil
	}
	return plugin.Detection{Detected: true, Status: "ONLINE", Details: "/proc/version and /proc/modules"}, nil
}

// kernelSource is one fixed read command and how its output fills State.
type kernelSource struct {
	command string
	label   string
	apply   func(*State, string)
}

// sources returns the ordered read plan. Order matters: the running release is
// recorded before the /boot list so the update check can compare them.
func sources() []kernelSource {
	return []kernelSource{
		{releaseCommand, "uname -r", func(s *State, out string) { s.Release = strings.TrimSpace(out) }},
		{archCommand, "uname -m", func(s *State, out string) { s.Arch = strings.TrimSpace(out) }},
		{versionCommand, "cat /proc/version", func(s *State, out string) { s.Version = strings.TrimSpace(out) }},
		{bootIDCommand, "cat /proc/sys/kernel/random/boot_id", func(s *State, out string) { s.BootID = strings.TrimSpace(out) }},
		{uptimeCommand, "cat /proc/uptime", func(s *State, out string) {
			seconds, warnings := parseUptime(out)
			s.UptimeSeconds = seconds
			s.Warnings = append(s.Warnings, warnings...)
		}},
		{cmdlineCommand, "cat /proc/cmdline", func(s *State, out string) {
			cmdline, args, warnings := parseCmdline(out)
			s.Cmdline, s.CmdlineArgs = cmdline, args
			s.Warnings = append(s.Warnings, warnings...)
		}},
		{modulesCommand, "cat /proc/modules", func(s *State, out string) {
			modules, warnings := parseModules(out)
			s.Modules = modules
			s.Warnings = append(s.Warnings, warnings...)
		}},
		{taintCommand, "cat /proc/sys/kernel/tainted", func(s *State, out string) {
			tainted, flags, warnings := parseTaint(out)
			s.Tainted, s.TaintedFlags = tainted, flags
			s.Warnings = append(s.Warnings, warnings...)
		}},
		{rebootFlagCommand, "/var/run/reboot-required", func(s *State, out string) {
			s.RebootRequired = strings.TrimSpace(out) != ""
		}},
		{rebootPackagesCommand, "/var/run/reboot-required.pkgs", func(s *State, out string) {
			s.RebootPackages = parseRebootPackages(out)
		}},
		{installedKernelsCommand, "/boot kernel list", func(s *State, out string) {
			s.BootKernels = parseBootKernels(out)
		}},
	}
}

// Read collects kernel state. A command failure is a warning that keeps the
// zero value for that source; only context cancellation or deadline expiry is
// an error.
func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	state := State{
		Source:         "proc",
		CmdlineArgs:    []string{},
		Modules:        []Module{},
		TaintedFlags:   []string{},
		RebootPackages: []string{},
		BootKernels:    []string{},
	}
	if r == nil {
		state.Warnings = append(state.Warnings, "runner is nil")
		return state, nil
	}

	for _, source := range sources() {
		out, err := r.RunCommand(ctx, source.command)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if err != nil {
			state.Warnings = append(state.Warnings, fmt.Sprintf("%s failed: %v", source.label, err))
			continue
		}
		source.apply(&state, out)
	}

	finalizeKernels(&state)
	state.Summary = summarize(state)
	return state, nil
}

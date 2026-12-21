// Package sensors reports the hardware sensors the kernel exposes through
// hwmon: chip names (coretemp, k10temp, nvme, amdgpu, a PSU, a chassis fan
// controller) and their temperature, fan, voltage, power and current readings
// with the thresholds and alarm flags hwmon publishes.
//
// The only data source is /sys/class/hwmon, which is world-readable and needs
// no package and no elevation on Linux, so the plugin declares no requirement.
// It is read-only: it never writes a sysfs attribute, changes a fan curve or
// resets an alarm.
//
// Read policy: the probe and read commands are fixed constant strings. Nothing
// read from the host is ever put back into a command, no host state is
// mutated, and a failed or malformed source becomes a warning instead of an
// error.
package sensors

import (
	"context"
	"fmt"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// PluginID is the canonical plugin identifier.
const PluginID = "system/sensors"

// Commands run by Probe and Read. They are fixed strings: nothing read from
// the host is ever interpolated into a command.
const (
	// probeCommand succeeds when the kernel exposes the hwmon class.
	probeCommand = "test -d /sys/class/hwmon"
	// readCommand prints every hwmon attribute the plugin understands as
	// "<path>\t<value>": the chip name plus the input, label, threshold and
	// alarm files of each sensor. Every /sys/class/hwmon/hwmonN entry is a
	// symlink to ../../devices/.../hwmon/hwmonN, and find does not follow
	// symlinks by default, so -L is required to descend into a chip directory
	// (without it the command prints nothing on real hardware). -maxdepth still
	// bounds it to two levels (a chip directory and its attribute files), the
	// output is sorted so the payload is deterministic, and unreadable files are
	// silently skipped.
	readCommand = `find -L /sys/class/hwmon -maxdepth 2 -type f \( -name 'name' -o -name 'temp*' -o -name 'fan*' -o -name 'in*' -o -name 'power*' -o -name 'curr*' \) 2>/dev/null | sort | while IFS= read -r f; do printf '%s\t%s\n' "$f" "$(cat "$f" 2>/dev/null)"; done`
)

func init() { _ = plugin.Register(New()) }

var (
	_ plugin.Plugin               = (*Plugin)(nil)
	_ plugin.Reader               = (*Plugin)(nil)
	_ newapi.DataCollectionPlugin = (*Plugin)(nil)
)

// Sensor is one hwmon reading. Value and the thresholds are already scaled to
// Unit (milli-degrees, millivolts, milliamps and microwatts are divided out);
// a zero threshold means the chip did not publish it.
type Sensor struct {
	Kind   string  `json:"kind"` // temperature, fan, voltage, power or current
	Label  string  `json:"label,omitempty"`
	Value  float64 `json:"value"`
	Unit   string  `json:"unit"`
	Max    float64 `json:"max,omitempty"`
	Crit   float64 `json:"crit,omitempty"`
	Min    float64 `json:"min,omitempty"`
	Alarm  bool    `json:"alarm,omitempty"`
	Status string  `json:"status"` // critical, warning or ok
	Path   string  `json:"path"`   // input file the value was read from
}

// Chip is one hwmon device and its sensors.
type Chip struct {
	Name    string   `json:"name"`
	Path    string   `json:"path"`
	Sensors []Sensor `json:"sensors"` // always [], never null
}

// Summary aggregates every sensor seen before the visible-list cap, so it
// stays meaningful when the list is truncated. Critical and Warning count the
// sensors whose status is critical or warning, over the whole host, so a
// truncated list still yields an honest severity count.
type Summary struct {
	Chips          int     `json:"chips"`
	Sensors        int     `json:"sensors"`
	Temperatures   int     `json:"temperatures"`
	Fans           int     `json:"fans"`
	Voltages       int     `json:"voltages"`
	Powers         int     `json:"powers"`
	Currents       int     `json:"currents"`
	Critical       int     `json:"critical"`
	Warning        int     `json:"warning"`
	MaxTemperature float64 `json:"maxTemperature"`
	HottestSensor  string  `json:"hottestSensor,omitempty"`
	Truncated      bool    `json:"truncated"`
}

// State is the structured payload returned by Read.
type State struct {
	Source   string   `json:"source"` // "hwmon"
	Chips    []Chip   `json:"chips"`  // always [], never null
	Summary  Summary  `json:"summary"`
	Warnings []string `json:"warnings,omitempty"`
}

// Plugin implements the read-only hwmon sensor inventory.
type Plugin struct{}

// New returns a new sensors plugin.
func New() *Plugin { return &Plugin{} }

// Meta returns metadata for the hwmon sensor inventory.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindSystem,
		Name:        "sensors",
		Label:       "Sensors",
		Icon:        "device_thermostat",
		Order:       27,
		Description: "Hardware sensors from hwmon: temperatures, fans, voltages, power and current",
	}
}

// Compatible reports whether the host can expose hwmon. Windows and
// router/switch hosts have no sysfs, so they are excluded; Probe decides real
// availability on everything else.
func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	return h.OSFamily != "windows" && h.OSFamily != "router_switch"
}

// Requirements is empty on purpose: hwmon is kernel-provided and
// world-readable, so no host package is installed and nothing is written.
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
		RootKey:     "sensors",
		Description: p.Meta().Description,
	}
}

// Probe checks that /sys/class/hwmon exists. It never returns an error.
func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	if r == nil {
		return plugin.Detection{Detected: false, Status: "OFFLINE", Error: "runner is nil"}, nil
	}
	if _, err := r.RunCommand(ctx, probeCommand); err != nil {
		return plugin.Detection{
			Detected: false,
			Status:   "UNAVAILABLE",
			Error:    fmt.Sprintf("hwmon not available: %v", err),
		}, nil
	}
	return plugin.Detection{Detected: true, Status: "ONLINE", Details: "hwmon sysfs sensors"}, nil
}

// Read collects the hwmon sensor inventory. A command failure is a warning
// with an honest empty payload; only context cancellation or deadline expiry
// is an error.
func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	state := State{Source: "hwmon", Chips: []Chip{}}
	if r == nil {
		state.Warnings = append(state.Warnings, "runner is nil")
		return state, nil
	}

	out, err := r.RunCommand(ctx, readCommand)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		// The read itself failed: report its error text and no rows rather
		// than a partial or invented inventory.
		state.Warnings = append(state.Warnings, fmt.Sprintf("%s failed: %v", readCommand, err))
		return state, nil
	}

	state.Chips, state.Summary, state.Warnings = parseHwmon(out)
	return state, nil
}

package ups

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

const (
	// PluginID is the canonical plugin identifier.
	PluginID = "system/ups"
	// defaultDeviceName is the NUT default UPS name used when upsc -l lists nothing.
	defaultDeviceName = "ups"
	// maxDevices bounds the number of UPS devices queried per collection cycle.
	maxDevices = 8
	// maxCommands bounds the instant-command inventory kept per device.
	maxCommands = 32
)

var (
	_ plugin.Plugin               = (*Plugin)(nil)
	_ plugin.Reader               = (*Plugin)(nil)
	_ plugin.Actor                = (*Plugin)(nil)
	_ newapi.DataCollectionPlugin = (*Plugin)(nil)
	_ newapi.ManagementPlugin     = (*Plugin)(nil)

	// deviceNamePattern is the allowlist guarding device names interpolated
	// into upsc command strings.
	deviceNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

	// commandNamePattern is the allowlist guarding instant-command names: a
	// command name reaches a shell string when a command is executed later.
	commandNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

	// nutHostPattern is the allowlist for a per-host NUT server host:
	// hostnames, IPv4 and bare IPv6 only. Zone IDs, spaces and shell
	// metacharacters are rejected.
	nutHostPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)
)

func init() {
	_ = plugin.Register(New())
}

// Device is one UPS as reported by upsc, with the variables ATC understands.
type Device struct {
	Name           string    `json:"name"`
	Manufacturer   string    `json:"manufacturer,omitempty"`
	Model          string    `json:"model,omitempty"`
	Serial         string    `json:"serial,omitempty"`
	Status         []string  `json:"status"` // ups.status split, e.g. ["OL","CHRG"]
	OnBattery      bool      `json:"onBattery"`
	LowBattery     bool      `json:"lowBattery"`
	Overloaded     bool      `json:"overloaded"`
	BatteryCharge  float64   `json:"batteryCharge"`  // battery.charge %
	BatteryRuntime int       `json:"batteryRuntime"` // battery.runtime seconds
	Load           float64   `json:"load"`           // ups.load %
	InputVoltage   float64   `json:"inputVoltage,omitempty"`
	OutputVoltage  float64   `json:"outputVoltage,omitempty"`
	BatteryVoltage float64   `json:"batteryVoltage,omitempty"`
	TemperatureC   float64   `json:"temperatureC,omitempty"`
	Commands       []Command `json:"commands,omitempty"` // upscmd -l inventory
}

// Command is one instant command a UPS supports. The inventory is read-only
// metadata: ATC never executes a command from it.
type Command struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// State is the structured payload returned by Read.
type State struct {
	Devices  []Device `json:"devices"`
	Source   string   `json:"source"` // "upsc"
	Warnings []string `json:"warnings,omitempty"`
}

// Plugin implements NUT UPS status collection and staging-only graceful
// shutdown actions.
type Plugin struct{}

// New returns a new UPS plugin.
func New() *Plugin { return &Plugin{} }

// Meta returns metadata for UPS and power monitoring.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindSystem,
		Name:        "ups",
		Label:       "UPS & Power",
		Icon:        "battery",
		Order:       30,
		Description: "NUT UPS status, battery charge, runtime and load",
	}
}

// Compatible reports whether the host OS can run the NUT client.
func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	return h.OSFamily != "windows"
}

// Requirements lists the NUT client package per package manager.
func (p *Plugin) Requirements() plugin.Requirements {
	return plugin.Requirements{
		HostPackages: map[string][]string{
			"apt": {"nut-client"},
			"dnf": {"nut-client"},
			"apk": {"nut"},
		},
	}
}

// CollectionSchedule returns the standard system-kind polling cadence.
func (p *Plugin) CollectionSchedule() newapi.CollectionSchedule {
	return newapi.DefaultScheduleForKind(plugin.KindSystem)
}

// CollectionSchema documents the v2 payload emitted by Read.
func (p *Plugin) CollectionSchema() newapi.CollectionSchema {
	return newapi.CollectionSchema{
		Version:     "v2",
		RootKey:     "ups",
		Description: "NUT UPS devices with status words, battery charge, runtime and load",
	}
}

// Probe checks for the upsc client binary. It never returns an error.
func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	if r == nil {
		return plugin.Detection{Detected: false, Status: "OFFLINE", Error: "runner is nil"}, nil
	}
	out, err := r.RunCommand(ctx, "command -v upsc")
	if err == nil && strings.TrimSpace(out) != "" {
		return plugin.Detection{Detected: true, Status: "ONLINE", Details: strings.TrimSpace(out)}, nil
	}
	return plugin.Detection{
		Detected: false,
		Status:   "UNAVAILABLE",
		Error:    "upsc command not found",
	}, nil
}

// Read collects UPS state through upsc. Command failures are reported as
// warnings; only context cancellation or deadline expiry is an error.
func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	state := State{Source: "upsc", Devices: []Device{}}
	if r == nil {
		state.Warnings = append(state.Warnings, "runner is nil")
		return state, nil
	}

	target := nutServerTarget(h, &state.Warnings)
	names := listDevices(ctx, r, target, &state.Warnings)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	for _, name := range names {
		query := name + nutServerSuffix(target)
		out, err := r.RunCommand(ctx, "upsc "+query+" 2>/dev/null")
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if err != nil {
			state.Warnings = append(state.Warnings, fmt.Sprintf("upsc %s failed: %v", query, err))
			continue
		}
		device := parseDevice(name, out, &state.Warnings)
		commands, err := listCommands(ctx, r, query, &state.Warnings)
		if err != nil {
			return nil, err
		}
		device.Commands = commands
		state.Devices = append(state.Devices, device)
	}

	if len(state.Devices) == 0 && len(state.Warnings) == 0 {
		state.Warnings = append(state.Warnings, "no UPS devices reported by upsc")
	}
	return state, nil
}

// nutServerTarget validates the per-host NUT server overrides - nut_host, the
// hostname or IP of the remote upsd, and nut_port, its TCP port - and returns
// the positional upsc target host[:port], or "" for the local default.
// upsc has no -h/-p options: it addresses the server positionally as
// [hostname[:port]] after -l, or as upsname[@hostname[:port]]. Rejected values
// are recorded as warnings and ignored; an override is never interpolated raw.
func nutServerTarget(h plugin.HostFacts, warnings *[]string) string {
	host := strings.TrimSpace(h.Overrides["nut_host"])
	port := strings.TrimSpace(h.Overrides["nut_port"])

	validHost := ""
	if host != "" {
		if nutHostPattern.MatchString(host) {
			validHost = host
		} else {
			*warnings = append(*warnings, fmt.Sprintf("ignoring NUT server host %q: contains unsupported characters", host))
		}
	}

	validPort := 0
	if port != "" {
		if n, err := strconv.Atoi(port); err == nil && n >= 1 && n <= 65535 {
			validPort = n
		} else {
			*warnings = append(*warnings, fmt.Sprintf("ignoring NUT server port %q: must be an integer in 1..65535", port))
		}
	}

	if validHost == "" {
		// upsc's default host is localhost; a port on its own keeps that host.
		if validPort != 0 {
			return "localhost:" + strconv.Itoa(validPort)
		}
		return ""
	}
	if validPort == 0 {
		return validHost
	}
	if strings.Contains(validHost, ":") {
		// host:port is ambiguous for IPv6, and upsc has no documented
		// bracket syntax, so the host is kept and the port dropped.
		*warnings = append(*warnings, fmt.Sprintf("ignoring NUT server port %q for IPv6 host %q: host:port is ambiguous", port, validHost))
		return validHost
	}
	return validHost + ":" + strconv.Itoa(validPort)
}

// nutServerSuffix renders a validated target as the @host[:port] suffix used by
// the device query form, or "" for the local default.
func nutServerSuffix(target string) string {
	if target == "" {
		return ""
	}
	return "@" + target
}

// listDevices resolves the UPS names to query: upsc -l output, falling back to
// the default device when that query works. target carries any validated NUT
// server override. Names are validated, deduplicated, sorted and capped for
// deterministic output.
func listDevices(ctx context.Context, r plugin.Runner, target string, warnings *[]string) []string {
	listCommand := "upsc -l"
	if target != "" {
		listCommand += " " + target
	}
	out, err := r.RunCommand(ctx, listCommand+" 2>/dev/null")
	seen := make(map[string]struct{})
	var names []string
	if err == nil {
		for _, line := range strings.Split(out, "\n") {
			name := strings.TrimSpace(line)
			if name == "" {
				continue
			}
			if !deviceNamePattern.MatchString(name) {
				*warnings = append(*warnings, fmt.Sprintf("skipping UPS device %q: name contains unsupported characters", name))
				continue
			}
			if _, ok := seen[name]; ok {
				continue
			}
			seen[name] = struct{}{}
			names = append(names, name)
		}
	} else {
		*warnings = append(*warnings, fmt.Sprintf("upsc -l failed: %v", err))
	}

	if len(names) == 0 {
		// Bare upsc is not a valid invocation; name the default device.
		fallback := defaultDeviceName + nutServerSuffix(target)
		if defOut, defErr := r.RunCommand(ctx, "upsc "+fallback+" 2>/dev/null"); defErr == nil && strings.TrimSpace(defOut) != "" {
			names = append(names, defaultDeviceName)
		} else {
			*warnings = append(*warnings, "no UPS devices found: upsc -l and upsc default query both failed")
		}
	}

	sort.Strings(names)
	if len(names) > maxDevices {
		names = names[:maxDevices]
		*warnings = append(*warnings, fmt.Sprintf("UPS device list truncated to %d entries", maxDevices))
	}
	return names
}

// listCommands inventories the instant commands a device supports with
// `upscmd -l`. It is strictly read-only: no other upscmd form is ever run and
// no credentials are passed. The target is the same validated positional
// device[@host[:port]] query as upsc. A failed query is a warning, never a
// device failure; only context cancellation or deadline expiry is an error.
func listCommands(ctx context.Context, r plugin.Runner, query string, warnings *[]string) ([]Command, error) {
	out, err := r.RunCommand(ctx, "upscmd -l "+query+" 2>/dev/null")
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		*warnings = append(*warnings, fmt.Sprintf("upscmd -l %s failed: %v", query, err))
		return nil, nil
	}

	seen := make(map[string]struct{})
	commands := make([]Command, 0, maxCommands)
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "Instant commands supported on UPS") {
			continue
		}
		name, description, _ := strings.Cut(line, " - ")
		name = strings.TrimSpace(name)
		description = strings.TrimSpace(description)
		if !commandNamePattern.MatchString(name) {
			*warnings = append(*warnings, fmt.Sprintf("skipping UPS command %q: name contains unsupported characters", name))
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		commands = append(commands, Command{Name: name, Description: description})
	}

	sort.Slice(commands, func(i, j int) bool { return commands[i].Name < commands[j].Name })
	if len(commands) > maxCommands {
		commands = commands[:maxCommands]
		*warnings = append(*warnings, fmt.Sprintf("UPS command list for %s truncated to %d entries", query, maxCommands))
	}
	return commands, nil
}

// parseDevice turns one upsc <name> output into a Device, tolerating unknown
// variables and malformed numeric values.
func parseDevice(name, out string, warnings *[]string) Device {
	device := Device{Name: name, Status: []string{}}
	for _, line := range strings.Split(out, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		switch key {
		case "device.mfr":
			device.Manufacturer = value
		case "device.model":
			device.Model = value
		case "device.serial":
			device.Serial = value
		case "ups.status":
			device.Status = strings.Fields(value)
			for _, word := range device.Status {
				switch strings.ToUpper(word) {
				case "OB":
					device.OnBattery = true
				case "LB":
					device.LowBattery = true
				case "OVER":
					device.Overloaded = true
				}
			}
		case "battery.charge":
			device.BatteryCharge = parseFloatValue(name, key, value, warnings)
		case "battery.runtime":
			device.BatteryRuntime = parseIntValue(name, key, value, warnings)
		case "ups.load":
			device.Load = parseFloatValue(name, key, value, warnings)
		case "input.voltage":
			device.InputVoltage = parseFloatValue(name, key, value, warnings)
		case "output.voltage":
			device.OutputVoltage = parseFloatValue(name, key, value, warnings)
		case "battery.voltage":
			device.BatteryVoltage = parseFloatValue(name, key, value, warnings)
		case "ups.temperature":
			device.TemperatureC = parseFloatValue(name, key, value, warnings)
		}
	}
	return device
}

func parseFloatValue(device, variable, raw string, warnings *[]string) float64 {
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		*warnings = append(*warnings, fmt.Sprintf("%s: ignoring non-numeric %s value %q", device, variable, raw))
		return 0
	}
	return value
}

func parseIntValue(device, variable, raw string, warnings *[]string) int {
	value, err := strconv.Atoi(raw)
	if err != nil {
		*warnings = append(*warnings, fmt.Sprintf("%s: ignoring non-numeric %s value %q", device, variable, raw))
		return 0
	}
	return value
}

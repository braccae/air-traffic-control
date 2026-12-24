// Package bmc is the compile-time `system/bmc` plugin: it reads out-of-band
// controller state (BMC / IPMI) from a physical server over ipmitool or
// Redfish. Reads stay read-only: they expose chassis power state, controller
// firmware identity, the sensor list and a FRU summary.
//
// The only declared action is `power`, which COMPILES a declarative
// `ansible.builtin.command` task (`ipmitool power <state>`) for the operator to
// stage in the mutation queue and confirm. Nothing in this package executes the
// action itself, and the Redfish transport remains GET-only.
package bmc

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// PluginID is the canonical identifier of the BMC / out-of-band plugin.
const PluginID = "system/bmc"

// Power state values reported for `ipmitool power status`.
const (
	PowerOn      = "on"
	PowerOff     = "off"
	PowerUnknown = "unknown"
)

// Section markers echoed between the batched ipmitool invocations so one
// round trip returns every section. They are fixed constants, never built
// from host input.
const (
	markerPower    = "===BMC_POWER==="
	markerMC       = "===BMC_MC==="
	markerSensors  = "===BMC_SENSORS==="
	markerFRU      = "===BMC_FRU==="
	ipmitoolBinary = "ipmitool"
)

// sectionMarkers is the fixed order the batched read command emits.
var sectionMarkers = []string{markerPower, markerMC, markerSensors, markerFRU}

// ipmiCommand is one fixed ipmitool argv. Commands are package constants and
// are only ever rendered by joining the argv with single spaces; no host or
// user input is interpolated into a shell string.
type ipmiCommand []string

// String renders the argv for the shell runner.
func (c ipmiCommand) String() string { return strings.Join(c, " ") }

var (
	cmdPowerStatus = ipmiCommand{ipmitoolBinary, "power", "status"}
	cmdMCInfo      = ipmiCommand{ipmitoolBinary, "mc", "info"}
	cmdSensorList  = ipmiCommand{ipmitoolBinary, "sensor", "list"}
	cmdFRUPrint    = ipmiCommand{ipmitoolBinary, "fru", "print"}
)

var (
	_ plugin.Plugin           = (*Plugin)(nil)
	_ plugin.Reader           = (*Plugin)(nil)
	_ newapi.ManagementPlugin = (*Plugin)(nil)
)

func init() {
	_ = plugin.Register(New())
}

// Plugin implements BMC/IPMI inventory and gated power control.
type Plugin struct {
	// getenv reads process environment variables for Redfish credentials.
	// Tests replace it so no process environment is touched.
	getenv func(string) string
}

// New returns a new BMC plugin.
func New() *Plugin { return &Plugin{} }

// PowerState is the parsed chassis power state.
type PowerState struct {
	State string `json:"state"` // on, off or unknown
	Raw   string `json:"raw,omitempty"`
}

// ControllerInfo is the parsed `ipmitool mc info` identity block.
type ControllerInfo struct {
	FirmwareRevision string `json:"firmwareRevision,omitempty"`
	Manufacturer     string `json:"manufacturer,omitempty"`
	ManufacturerID   string `json:"manufacturerId,omitempty"`
	Product          string `json:"product,omitempty"`
	ProductID        string `json:"productId,omitempty"`
	IPMIVersion      string `json:"ipmiVersion,omitempty"`
	DeviceID         string `json:"deviceId,omitempty"`
	DeviceRevision   string `json:"deviceRevision,omitempty"`
}

// empty reports whether no identity field was parsed.
func (c ControllerInfo) empty() bool { return c == ControllerInfo{} }

// summary renders a short probe badge such as
// "BMC firmware 4.10 · Super Micro Computer Inc. · X12 AST2600 BMC".
func (c ControllerInfo) summary() string {
	parts := make([]string, 0, 3)
	if c.FirmwareRevision != "" {
		parts = append(parts, "firmware "+c.FirmwareRevision)
	}
	if c.Manufacturer != "" {
		parts = append(parts, c.Manufacturer)
	}
	if c.Product != "" {
		parts = append(parts, c.Product)
	}
	if len(parts) == 0 {
		return ""
	}
	return "BMC " + strings.Join(parts, " · ")
}

// Sensor is one parsed `ipmitool sensor list` row. Rows reported as `na` or
// `disabled` are kept with Available=false instead of being dropped.
type Sensor struct {
	Name      string   `json:"name"`
	Reading   string   `json:"reading"`
	Unit      string   `json:"unit,omitempty"`
	Status    string   `json:"status"`
	Available bool     `json:"available"`
	Value     *float64 `json:"value,omitempty"`
}

// FRUSummary is the cheap product/board identity extracted from `ipmitool fru print`.
type FRUSummary struct {
	ChassisType         string `json:"chassisType,omitempty"`
	ProductManufacturer string `json:"productManufacturer,omitempty"`
	ProductName         string `json:"productName,omitempty"`
	ProductPartNumber   string `json:"productPartNumber,omitempty"`
	ProductSerial       string `json:"productSerial,omitempty"`
	BoardManufacturer   string `json:"boardManufacturer,omitempty"`
	BoardProduct        string `json:"boardProduct,omitempty"`
	BoardSerial         string `json:"boardSerial,omitempty"`
}

// ReadPayload is the JSON-serializable snapshot returned by Read.
type ReadPayload struct {
	Tool        string         `json:"tool"`
	Power       PowerState     `json:"power"`
	Controller  ControllerInfo `json:"controller"`
	Sensors     []Sensor       `json:"sensors"`
	FRU         *FRUSummary    `json:"fru,omitempty"`
	Warnings    []string       `json:"warnings,omitempty"`
	CollectedAt string         `json:"collectedAt"`
	ReadOnly    bool           `json:"readOnly"`
}

// Meta returns metadata for the BMC / out-of-band plugin.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindSystem,
		Name:        "bmc",
		Label:       "BMC / Out-of-band",
		Icon:        "server",
		Description: "BMC inventory and power control over Redfish or IPMI: chassis power, controller firmware, sensors and FRU",
		Order:       30,
	}
}

// Compatible reports whether the node is a Linux host able to reach a BMC.
func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	return h.OSFamily == "linux"
}

// Requirements lists the host package that provides ipmitool. No Galaxy
// collection is needed because the power action uses the builtin
// ansible.builtin.command module.
func (p *Plugin) Requirements() plugin.Requirements {
	return plugin.Requirements{
		HostPackages: map[string][]string{
			"apt": {"ipmitool"},
			"dnf": {"ipmitool"},
		},
	}
}

// Probe selects the transport: a configured Redfish endpoint is tried first,
// then the unchanged ipmitool probe. Without a Redfish override the ipmitool
// path runs exactly as before.
func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	cfg, cfgErr := p.redfishConfig(h)
	if cfgErr == nil && !cfg.enabled() {
		return probeIPMITool(ctx, r), nil
	}

	redfishErr := cfgErr
	if redfishErr == nil {
		det, err := p.probeRedfish(ctx, h)
		if err == nil {
			return det, nil
		}
		redfishErr = err
	}

	det := probeIPMITool(ctx, r)
	if det.Detected {
		return det, nil
	}
	return plugin.Detection{
		Detected: false,
		Status:   "UNAVAILABLE",
		Error:    fmt.Sprintf("redfish: %v; ipmitool: %s", redfishErr, det.Error),
	}, nil
}

// probeIPMITool is the original local-IPMI probe, unchanged apart from being a
// helper so Probe can report both transports' reasons.
func probeIPMITool(ctx context.Context, r plugin.Runner) plugin.Detection {
	if r == nil {
		return plugin.Detection{Detected: false, Status: "OFFLINE", Error: "runner is nil"}
	}

	out, err := r.RunCommand(ctx, "command -v "+ipmitoolBinary)
	if err != nil || strings.TrimSpace(out) == "" {
		return plugin.Detection{
			Detected: false,
			Status:   "UNAVAILABLE",
			Error:    "ipmitool not found on host",
		}
	}

	infoOut, err := r.RunCommand(ctx, cmdMCInfo.String())
	if err != nil {
		return plugin.Detection{
			Detected: false,
			Status:   "UNAVAILABLE",
			Error:    fmt.Sprintf("ipmitool present but no BMC answered: %v", err),
		}
	}
	if strings.TrimSpace(infoOut) == "" {
		return plugin.Detection{
			Detected: false,
			Status:   "UNAVAILABLE",
			Error:    "ipmitool present but no BMC answered: empty mc info",
		}
	}

	details := parseMCInfo(infoOut).summary()
	if details == "" {
		details = "BMC responded to ipmitool mc info"
	}
	return plugin.Detection{Detected: true, Status: "ONLINE", Details: details}
}

// readCommand batches the four read-only ipmitool invocations into one shell
// run with fixed sentinel separators, so a read costs one round trip.
func readCommand() string {
	var b strings.Builder
	b.WriteString(cmdPowerStatus.String())
	b.WriteString(" 2>&1")
	for _, section := range []struct {
		marker string
		cmd    ipmiCommand
	}{
		{markerMC, cmdMCInfo},
		{markerSensors, cmdSensorList},
		{markerFRU, cmdFRUPrint},
	} {
		fmt.Fprintf(&b, "; echo '%s'; %s 2>&1", section.marker, section.cmd.String())
	}
	return b.String()
}

// Read collects one read-only BMC snapshot, preferring Redfish when it is
// configured and answers. A failed Redfish read falls back to the unchanged
// ipmitool read with one honest warning; if both fail the error names both.
func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	cfg, cfgErr := p.redfishConfig(h)
	if cfgErr == nil && !cfg.enabled() {
		return readIPMITool(ctx, r)
	}

	redfishErr := cfgErr
	if redfishErr == nil {
		payload, err := p.readRedfish(ctx, h)
		if err == nil {
			return payload, nil
		}
		redfishErr = err
	}

	payload, ipmiErr := readIPMITool(ctx, r)
	if ipmiErr == nil {
		withWarning := payload.(ReadPayload)
		withWarning.Warnings = append(withWarning.Warnings, "redfish unavailable: "+firstNonEmptyLine(redfishErr.Error()))
		return withWarning, nil
	}
	return nil, fmt.Errorf("redfish: %v; ipmitool: %v", redfishErr, ipmiErr)
}

// readIPMITool is the original batched ipmitool read. The four commands run in
// a single invocation and each section is parsed independently; a section that
// fails is reported in Warnings with its real error text.
func readIPMITool(ctx context.Context, r plugin.Runner) (any, error) {
	if r == nil {
		return nil, fmt.Errorf("runner is nil")
	}

	out, err := r.RunCommand(ctx, readCommand())
	if err != nil {
		return nil, fmt.Errorf("ipmitool inventory: %w", err)
	}

	sections := splitSections(out)
	payload := ReadPayload{
		Tool:        ipmitoolBinary,
		Power:       parsePowerStatus(sections[markerPower]),
		Controller:  parseMCInfo(sections[markerMC]),
		Sensors:     parseSensorList(sections[markerSensors]),
		FRU:         parseFRUPrint(sections[markerFRU]),
		CollectedAt: time.Now().UTC().Format(time.RFC3339),
		ReadOnly:    true,
	}

	powerOK := payload.Power.State == PowerOn || payload.Power.State == PowerOff
	if !powerOK {
		if line := firstNonEmptyLine(sections[markerPower]); line != "" {
			payload.Warnings = append(payload.Warnings, "power status: "+line)
		}
	}
	if payload.Controller.empty() {
		if line := firstNonEmptyLine(sections[markerMC]); line != "" {
			payload.Warnings = append(payload.Warnings, "mc info: "+line)
		}
	}
	if len(payload.Sensors) == 0 {
		if line := firstNonEmptyLine(sections[markerSensors]); line != "" {
			payload.Warnings = append(payload.Warnings, "sensor list: "+line)
		}
	}
	if payload.FRU == nil {
		if line := firstNonEmptyLine(sections[markerFRU]); line != "" {
			payload.Warnings = append(payload.Warnings, "fru print: "+line)
		}
	}

	if !powerOK && payload.Controller.empty() && len(payload.Sensors) == 0 && payload.FRU == nil {
		reason := firstNonEmptyLine(out)
		if reason == "" {
			reason = "ipmitool returned no output"
		}
		return nil, fmt.Errorf("no BMC data readable: %s", reason)
	}

	return payload, nil
}

// splitSections cuts the batched output on whole-line sentinel markers. The
// first section (power) has no leading marker. A missing marker simply leaves
// that section empty instead of shifting later output into it.
func splitSections(out string) map[string]string {
	sections := make(map[string]string, len(sectionMarkers))
	current := markerPower
	var b strings.Builder
	flush := func() {
		sections[current] = strings.TrimSpace(b.String())
		b.Reset()
	}
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if isSectionMarker(trimmed) {
			flush()
			current = trimmed
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	flush()
	return sections
}

// isSectionMarker reports whether a trimmed line is one of the fixed sentinels.
func isSectionMarker(line string) bool {
	for _, marker := range sectionMarkers {
		if line == marker {
			return true
		}
	}
	return false
}

// firstNonEmptyLine returns the first non-blank line, used for honest error text.
func firstNonEmptyLine(out string) string {
	for _, line := range strings.Split(out, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// parsePowerStatus parses "Chassis Power is on/off".
func parsePowerStatus(out string) PowerState {
	state := PowerUnknown
	lower := strings.ToLower(out)
	switch {
	case strings.Contains(lower, "chassis power is on"):
		state = PowerOn
	case strings.Contains(lower, "chassis power is off"):
		state = PowerOff
	}
	return PowerState{State: state, Raw: firstNonEmptyLine(out)}
}

// parseMCInfo parses the `Key : Value` identity lines of `ipmitool mc info`.
func parseMCInfo(out string) ControllerInfo {
	var info ControllerInfo
	for _, line := range strings.Split(out, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		switch key {
		case "firmware revision":
			info.FirmwareRevision = value
		case "manufacturer name":
			info.Manufacturer = value
		case "manufacturer id":
			info.ManufacturerID = value
		case "product name":
			info.Product = value
		case "product id":
			info.ProductID = value
		case "ipmi version":
			info.IPMIVersion = value
		case "device id":
			info.DeviceID = value
		case "device revision":
			info.DeviceRevision = value
		}
	}
	if info.Manufacturer == "" {
		info.Manufacturer = info.ManufacturerID
	}
	if info.Product == "" {
		info.Product = info.ProductID
	}
	return info
}

// parseSensorList parses the pipe-separated `ipmitool sensor list` rows.
// Malformed rows are skipped; `na`/`disabled` readings are kept but marked
// unavailable rather than being mistaken for a numeric value.
func parseSensorList(out string) []Sensor {
	sensors := make([]Sensor, 0)
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		cols := strings.Split(line, "|")
		if len(cols) < 4 {
			continue
		}
		name := strings.TrimSpace(cols[0])
		if name == "" {
			continue
		}
		sensor := Sensor{
			Name:    name,
			Reading: strings.TrimSpace(cols[1]),
			Unit:    strings.TrimSpace(cols[2]),
			Status:  strings.TrimSpace(cols[3]),
		}
		if value, err := strconv.ParseFloat(sensor.Reading, 64); err == nil {
			sensor.Value = &value
			sensor.Available = true
		}
		sensors = append(sensors, sensor)
	}
	return sensors
}

// parseFRUPrint parses the product/board identity lines of `ipmitool fru print`.
// It returns nil when no known field is present so the payload omits it.
func parseFRUPrint(out string) *FRUSummary {
	var summary FRUSummary
	for _, line := range strings.Split(out, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		switch key {
		case "chassis type":
			summary.ChassisType = value
		case "product manufacturer":
			summary.ProductManufacturer = value
		case "product name":
			summary.ProductName = value
		case "product part number":
			summary.ProductPartNumber = value
		case "product serial":
			summary.ProductSerial = value
		case "board mfg":
			summary.BoardManufacturer = value
		case "board product":
			summary.BoardProduct = value
		case "board serial":
			summary.BoardSerial = value
		}
	}
	if summary == (FRUSummary{}) {
		return nil
	}
	return &summary
}

// --- Gated power control ---
//
// The action below only COMPILES a declarative task: this package never runs
// ipmitool power itself. The TaskSpec is staged in the mutation queue and run
// by the queue executor only after the operator confirms it.

// powerStates are the exact, case-sensitive values accepted by the power
// action. They are the only host-controlled fragment ever placed in the argv.
var powerStates = []string{"on", "off", "soft", "reset", "cycle"}

// ManagementActions returns the only mutation this plugin declares: power.
// It changes the server's chassis power state through the BMC.
func (p *Plugin) ManagementActions() []newapi.ManagementActionSpec {
	return []newapi.ManagementActionSpec{
		{
			ActionSpec: plugin.ActionSpec{
				Name:        "power",
				Label:       "Power Control",
				Description: "Change the server's power state through the BMC",
				Options: []plugin.OptionSchema{
					{
						Name:        "state",
						Type:        "select",
						Required:    true,
						Enum:        append([]string(nil), powerStates...),
						Description: "Power state passed to the ipmitool power subcommand (on, off, soft, reset, cycle)",
					},
				},
			},
			Category:         newapi.ActionCategoryLifecycle,
			Idempotent:       false,
			Dangerous:        true,
			ConfirmPrompt:    "Change this server's power state? off, reset and cycle interrupt everything running on it immediately.",
			InvalidatesKinds: []plugin.Kind{plugin.KindSystem},
		},
	}
}

// Actions projects the legacy ActionSpec slice from ManagementActions.
func (p *Plugin) Actions() []plugin.ActionSpec {
	mgmt := p.ManagementActions()
	specs := make([]plugin.ActionSpec, len(mgmt))
	for i, m := range mgmt {
		specs[i] = m.ActionSpec
	}
	return specs
}

// managementAction returns the declared spec for the exact action name.
func (p *Plugin) managementAction(action string) (newapi.ManagementActionSpec, bool) {
	for _, spec := range p.ManagementActions() {
		if spec.Name == action {
			return spec, true
		}
	}
	return newapi.ManagementActionSpec{}, false
}

// ValidateAction validates one power request: the action must be `power`, the
// only option may be `state`, its value must be a Go string and exactly one of
// the declared enum values. The error never echoes the rejected value.
func (p *Plugin) ValidateAction(h plugin.HostFacts, action string, opts map[string]any) error {
	spec, ok := p.managementAction(action)
	if !ok {
		return fmt.Errorf("unsupported bmc action: %s", action)
	}

	unknown := make([]string, 0)
	for key := range opts {
		if key != "state" {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return fmt.Errorf("unknown option %q for action %q", unknown[0], spec.Name)
	}

	raw := opts["state"]
	state, ok := raw.(string)
	if !ok {
		return fmt.Errorf("option %q for action %q must be a string, got %T", "state", spec.Name, raw)
	}
	if !slices.Contains(powerStates, state) {
		return fmt.Errorf("option %q for action %q must be one of %q", "state", spec.Name, powerStates)
	}
	return newapi.ValidateManagementOptions(spec, opts)
}

// Compile turns a validated power request into exactly one declarative
// ansible.builtin.command step with the fixed argv `ipmitool power <state>`.
// No shell is used, no become is requested and no other option is interpolated.
func (p *Plugin) Compile(h plugin.HostFacts, action string, opts map[string]any) (plugin.TaskSpec, error) {
	if err := p.ValidateAction(h, action, opts); err != nil {
		return plugin.TaskSpec{}, err
	}
	state, _ := opts["state"].(string) // ValidateAction proved the type and enum
	return plugin.TaskSpec{
		Name: fmt.Sprintf("BMC power %s", state),
		Steps: []plugin.TaskStep{
			{
				Name:   fmt.Sprintf("ipmitool power %s", state),
				Module: "ansible.builtin.command",
				Params: map[string]any{"argv": []string{ipmitoolBinary, "power", state}},
			},
		},
	}, nil
}

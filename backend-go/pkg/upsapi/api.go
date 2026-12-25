// Package upsapi exposes the read-only cross-host UPS & power overview over
// HTTP.
//
// It gathers input only from state the daemon already has: every host's cached
// "ups" section written by the read-only system/ups plugin. It never probes a
// host, opens SSH or runs a command, and it never fabricates a device: a host
// without a cached section is skipped silently, a malformed section becomes a
// per-host warning, and unknown fields are ignored.
package upsapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

const (
	// sectionName is the host_section_cache section written by system/ups.
	sectionName = "ups"
	// requestTimeout bounds one snapshot request; hostcache does not accept a
	// context, so the deadline is checked between store reads.
	requestTimeout = 5 * time.Second
)

// shutdownActions lists the staging-only graceful shutdown actions surfaced
// when a host reports at least one UPS device.
var shutdownActions = []string{"configure_shutdown", "graceful_shutdown"}

// Device is one UPS as reported by a host, with the fields ATC understands.
// Numeric fields are always present (zero when the host did not report them);
// the optional voltages/temperature are omitted when unknown.
type Device struct {
	Name           string    `json:"name"`
	Manufacturer   string    `json:"manufacturer,omitempty"`
	Model          string    `json:"model,omitempty"`
	Serial         string    `json:"serial,omitempty"`
	Status         []string  `json:"status"` // ups.status words, e.g. ["OL","CHRG"]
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
	Commands       []Command `json:"commands,omitempty"` // instant-command inventory
}

// Command is one instant command a UPS supports. It is display-only inventory:
// the aggregation API never executes a command.
type Command struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// Host is one host that has a cached UPS section.
type Host struct {
	HostID          string   `json:"hostId"`
	Hostname        string   `json:"hostname"`
	Datacenter      string   `json:"datacenter"`
	Devices         []Device `json:"devices"`
	Warnings        []string `json:"warnings"`
	ShutdownCapable bool     `json:"shutdownCapable"`
	ShutdownActions []string `json:"shutdownActions,omitempty"`
}

// Totals aggregates the hosts and devices in one snapshot. OnBattery,
// LowBattery and Overloaded count devices, not hosts.
type Totals struct {
	Hosts            int `json:"hosts"`
	HostsWithDevices int `json:"hostsWithDevices"`
	Devices          int `json:"devices"`
	OnBattery        int `json:"onBattery"`
	LowBattery       int `json:"lowBattery"`
	Overloaded       int `json:"overloaded"`
}

// Result is one aggregated snapshot. Slices are always non-nil so the wire
// payload is [] rather than null, and every list is sorted for deterministic
// output.
type Result struct {
	Hosts    []Host   `json:"hosts"`
	Totals   Totals   `json:"totals"`
	Warnings []string `json:"warnings"`
}

// Options configures the UPS API.
type Options struct {
	// Store is the shared hosts-cache.sqlite store.
	Store *hostcache.Store
}

// API serves the read-only UPS overview.
type API struct {
	store *hostcache.Store
}

// NewAPI builds the UPS API. A nil store is a configuration error so the
// daemon fails loudly at startup instead of serving an empty overview.
func NewAPI(opts Options) (*API, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("upsapi: store is required")
	}
	return &API{store: opts.Store}, nil
}

// Register mounts the UPS route on mux.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/ups", a.handleOverview)
}

// Snapshot builds the overview from the current cache contents. It is the same
// code path the HTTP handler serves, exported so tests and future consumers can
// reuse it without going through the wire.
func (a *API) Snapshot(ctx context.Context) (Result, error) {
	result := Result{Hosts: []Host{}, Warnings: []string{}}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	hosts, err := a.store.GetAllHosts()
	if err != nil {
		return Result{}, fmt.Errorf("read hosts: %w", err)
	}

	for _, h := range hosts {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		entry, ok, err := a.store.GetHostSection(h.ID, sectionName)
		if err != nil {
			return Result{}, fmt.Errorf("read ups section for %s: %w", h.ID, err)
		}
		if !ok {
			// No cached UPS data for this host: not a UPS host, skip silently.
			continue
		}

		payload, warnings := decodePayload(entry.DataJSON)
		sort.SliceStable(payload.Devices, func(i, j int) bool {
			return payload.Devices[i].Name < payload.Devices[j].Name
		})

		host := Host{
			HostID:     h.ID,
			Hostname:   firstNonEmpty(h.Name, h.ShortName, h.ID),
			Datacenter: datacenter(h.NodeJSON),
			Devices:    payload.Devices,
			Warnings:   append(warnings, payload.Warnings...),
		}
		if host.Devices == nil {
			host.Devices = []Device{}
		}
		sort.Strings(host.Warnings)

		result.Totals.Hosts++
		result.Totals.Devices += len(host.Devices)
		if len(host.Devices) > 0 {
			result.Totals.HostsWithDevices++
			host.ShutdownCapable = true
			host.ShutdownActions = append([]string(nil), shutdownActions...)
		}
		for _, device := range host.Devices {
			if device.OnBattery {
				result.Totals.OnBattery++
			}
			if device.LowBattery {
				result.Totals.LowBattery++
			}
			if device.Overloaded {
				result.Totals.Overloaded++
			}
		}
		result.Hosts = append(result.Hosts, host)
	}

	// Deterministic order: hostname, then host id.
	sort.SliceStable(result.Hosts, func(i, j int) bool {
		if result.Hosts[i].Hostname != result.Hosts[j].Hostname {
			return result.Hosts[i].Hostname < result.Hosts[j].Hostname
		}
		return result.Hosts[i].HostID < result.Hosts[j].HostID
	})

	// Flatten per-host warnings in host order so the summary list is stable.
	for _, host := range result.Hosts {
		for _, warning := range host.Warnings {
			result.Warnings = append(result.Warnings, host.Hostname+": "+warning)
		}
	}
	return result, nil
}

func (a *API) handleOverview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "Method not allowed"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
	defer cancel()

	result, err := a.Snapshot(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"success":  true,
		"hosts":    result.Hosts,
		"totals":   result.Totals,
		"warnings": result.Warnings,
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// payload is the decoded subset of one host's cached ups section.
type payload struct {
	Devices  []Device
	Source   string
	Warnings []string
}

// decodePayload tolerantly decodes a cached ups section. Accepted shapes:
//   - the plugin's direct payload {"devices":[...],"source":"upsc","warnings":[...]}
//   - an envelope {"ups":{...}} or {"data":{...}} (RootKey / CollectionEnvelope)
//   - a bare array of devices (legacy/foreign writer)
//
// Unknown fields are ignored. Anything undecodable yields a warning, never an
// error: one bad host must not take the whole overview down.
func decodePayload(raw json.RawMessage) (payload, []string) {
	out := payload{Devices: []Device{}}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return out, []string{"ups section is empty"}
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err == nil {
		// Unwrap a RootKey/CollectionEnvelope wrapper first, one level only.
		for _, key := range []string{"ups", "data"} {
			inner, ok := obj[key]
			if !ok {
				continue
			}
			inner = bytes.TrimSpace(inner)
			if len(inner) > 0 && inner[0] == '{' {
				var innerObj map[string]json.RawMessage
				if err := json.Unmarshal(inner, &innerObj); err == nil {
					return decodeObject(innerObj)
				}
			}
		}
		return decodeObject(obj)
	}

	var entries []json.RawMessage
	if err := json.Unmarshal(trimmed, &entries); err == nil {
		devices, warnings := decodeDevices(entries)
		out.Devices = devices
		return out, warnings
	}

	return out, []string{"ups section is not a JSON object or device list"}
}

// decodeObject reads the known keys of one UPS payload object.
func decodeObject(obj map[string]json.RawMessage) (payload, []string) {
	out := payload{Devices: []Device{}}
	warnings := []string{}

	devicesRaw, hasDevices := obj["devices"]
	if !hasDevices {
		return out, []string{"ups section has no devices list"}
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(devicesRaw, &entries); err != nil {
		return out, []string{"ups devices field is not a list"}
	}
	out.Devices, warnings = decodeDevices(entries)

	if sourceRaw, ok := obj["source"]; ok {
		if err := json.Unmarshal(sourceRaw, &out.Source); err != nil {
			warnings = append(warnings, "ups source is not a string")
		}
	}
	if warningsRaw, ok := obj["warnings"]; ok {
		if err := json.Unmarshal(warningsRaw, &out.Warnings); err != nil {
			warnings = append(warnings, "ups warnings field is not a list of strings")
		}
	}
	return out, warnings
}

// decodeDevices decodes each device entry independently so one malformed entry
// is skipped with a warning while its siblings survive.
func decodeDevices(entries []json.RawMessage) ([]Device, []string) {
	devices := make([]Device, 0, len(entries))
	warnings := []string{}
	for i, entry := range entries {
		var raw devicePayload
		if err := json.Unmarshal(entry, &raw); err != nil {
			warnings = append(warnings, fmt.Sprintf("device %d: %v", i, err))
			continue
		}
		device, deviceWarnings := raw.build()
		warnings = append(warnings, deviceWarnings...)
		if device.Name == "" {
			warnings = append(warnings, fmt.Sprintf("device %d: missing name, skipped", i))
			continue
		}
		devices = append(devices, device)
	}
	return devices, warnings
}

// devicePayload is the tolerant wire shape of one device. Numeric fields use
// json.Number so both JSON numbers and numeric strings decode; wrong types fail
// only this device.
type devicePayload struct {
	Name           string          `json:"name"`
	Manufacturer   string          `json:"manufacturer"`
	Model          string          `json:"model"`
	Serial         string          `json:"serial"`
	Status         statusWords     `json:"status"`
	OnBattery      bool            `json:"onBattery"`
	LowBattery     bool            `json:"lowBattery"`
	Overloaded     bool            `json:"overloaded"`
	BatteryCharge  json.RawMessage `json:"batteryCharge"`
	BatteryRuntime json.RawMessage `json:"batteryRuntime"`
	Load           json.RawMessage `json:"load"`
	InputVoltage   json.RawMessage `json:"inputVoltage"`
	OutputVoltage  json.RawMessage `json:"outputVoltage"`
	BatteryVoltage json.RawMessage `json:"batteryVoltage"`
	TemperatureC   json.RawMessage `json:"temperatureC"`
	Commands       json.RawMessage `json:"commands"`
}

// commandPayload is the tolerant wire shape of one instant command.
type commandPayload struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

func (d devicePayload) build() (Device, []string) {
	warnings := []string{}
	name := strings.TrimSpace(d.Name)
	label := name
	if label == "" {
		label = "unnamed device"
	}
	device := Device{
		Name:           name,
		Manufacturer:   strings.TrimSpace(d.Manufacturer),
		Model:          strings.TrimSpace(d.Model),
		Serial:         strings.TrimSpace(d.Serial),
		Status:         normalizeStatus(d.Status),
		OnBattery:      d.OnBattery,
		LowBattery:     d.LowBattery,
		Overloaded:     d.Overloaded,
		BatteryCharge:  parseNumber(label, "batteryCharge", d.BatteryCharge, &warnings),
		Load:           parseNumber(label, "load", d.Load, &warnings),
		InputVoltage:   parseNumber(label, "inputVoltage", d.InputVoltage, &warnings),
		OutputVoltage:  parseNumber(label, "outputVoltage", d.OutputVoltage, &warnings),
		BatteryVoltage: parseNumber(label, "batteryVoltage", d.BatteryVoltage, &warnings),
		TemperatureC:   parseNumber(label, "temperatureC", d.TemperatureC, &warnings),
		Commands:       normalizeCommands(label, d.Commands, &warnings),
	}
	device.BatteryRuntime = int(parseNumber(label, "batteryRuntime", d.BatteryRuntime, &warnings))

	// Derive the flags from the status words too, so a partial payload that
	// only carries ups.status still surfaces battery/overload conditions.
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
	return device, warnings
}

// normalizeCommands decodes the optional instant-command inventory of one
// device. It never fails the device: a non-list value is ignored with a
// warning, entries without a usable name are dropped, duplicates collapse and
// the host's order is preserved.
func normalizeCommands(device string, raw json.RawMessage, warnings *[]string) []Command {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		*warnings = append(*warnings, fmt.Sprintf("%s: ignoring commands: not a list", device))
		return nil
	}
	commands := make([]Command, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		var item commandPayload
		if err := json.Unmarshal(entry, &item); err != nil {
			continue
		}
		name := strings.TrimSpace(item.Name)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		commands = append(commands, Command{Name: name, Description: strings.TrimSpace(item.Description)})
	}
	return commands
}

// statusWords accepts a JSON array of strings or one whitespace/comma
// separated string ("OL CHRG").
type statusWords []string

func (s *statusWords) UnmarshalJSON(raw []byte) error {
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		*s = list
		return nil
	}
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		*s = strings.FieldsFunc(one, func(r rune) bool {
			return r == ' ' || r == '\t' || r == ','
		})
		return nil
	}
	return fmt.Errorf("status must be a string or a list of strings")
}

func normalizeStatus(words []string) []string {
	out := make([]string, 0, len(words))
	for _, word := range words {
		if w := strings.TrimSpace(word); w != "" {
			out = append(out, w)
		}
	}
	return out
}

// parseNumber tolerantly parses one numeric field, accepting a JSON number or
// a numeric string. An absent/null field is 0; anything else malformed or
// non-finite is 0 plus a warning.
func parseNumber(device, field string, raw json.RawMessage, warnings *[]string) float64 {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return 0
	}
	if strings.HasPrefix(text, `"`) {
		var quoted string
		if err := json.Unmarshal(raw, &quoted); err != nil {
			*warnings = append(*warnings, fmt.Sprintf("%s: ignoring malformed %s value %s", device, field, text))
			return 0
		}
		text = strings.TrimSpace(quoted)
		if text == "" {
			return 0
		}
	}
	value, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		*warnings = append(*warnings, fmt.Sprintf("%s: ignoring non-numeric %s value %q", device, field, text))
		return 0
	}
	return value
}

// datacenter extracts the datacenter from node_json. A malformed blob falls
// back to an empty field instead of failing the overview.
func datacenter(nodeJSON json.RawMessage) string {
	var meta struct {
		Datacenter string `json:"datacenter"`
	}
	if len(nodeJSON) > 0 {
		_ = json.Unmarshal(nodeJSON, &meta)
	}
	return strings.TrimSpace(meta.Datacenter)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if s := strings.TrimSpace(value); s != "" {
			return s
		}
	}
	return ""
}

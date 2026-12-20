// Package bmcapi exposes the read-only cross-host BMC / out-of-band overview
// over HTTP.
//
// It aggregates only state the daemon already has: every host's cached "bmc"
// section written by the read-only system/bmc plugin. It never probes a host,
// opens SSH, runs a command (ipmitool or anything else) and never mutates
// anything. A host without a cached section is skipped silently, a malformed
// section becomes a per-host warning instead of a failed request, and unknown
// fields are ignored.
package bmcapi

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
	// sectionName is the host_section_cache section written by system/bmc.
	sectionName = "bmc"
	// requestTimeout bounds one snapshot request; hostcache reads take no
	// context, so the deadline is checked between store reads instead.
	requestTimeout = 5 * time.Second
)

// Chassis power states. Power.State is always normalized to one of these.
const (
	powerOn      = "on"
	powerOff     = "off"
	powerUnknown = "unknown"
)

// Power is the chassis power state, normalized to on|off|unknown (lower-case,
// trimmed) with the original line kept when the host reported one.
type Power struct {
	State string `json:"state"`
	Raw   string `json:"raw,omitempty"`
}

// Controller is the BMC controller identity block.
type Controller struct {
	FirmwareRevision string `json:"firmwareRevision,omitempty"`
	Manufacturer     string `json:"manufacturer,omitempty"`
	Product          string `json:"product,omitempty"`
	IPMIVersion      string `json:"ipmiVersion,omitempty"`
	DeviceID         string `json:"deviceId,omitempty"`
	DeviceRevision   string `json:"deviceRevision,omitempty"`
}

// Sensor is one BMC sensor reading. Unavailable rows (na/disabled) are kept
// with Available=false; Value is set only for numeric readings.
type Sensor struct {
	Name      string   `json:"name"`
	Reading   string   `json:"reading"`
	Unit      string   `json:"unit"`
	Status    string   `json:"status"`
	Available bool     `json:"available"`
	Value     *float64 `json:"value,omitempty"`
}

// FRU is the product/board identity summary read from the BMC FRU area.
type FRU struct {
	ChassisType         string `json:"chassisType,omitempty"`
	ProductManufacturer string `json:"productManufacturer,omitempty"`
	ProductName         string `json:"productName,omitempty"`
	ProductPartNumber   string `json:"productPartNumber,omitempty"`
	ProductSerial       string `json:"productSerial,omitempty"`
	BoardManufacturer   string `json:"boardManufacturer,omitempty"`
	BoardProduct        string `json:"boardProduct,omitempty"`
	BoardSerial         string `json:"boardSerial,omitempty"`
}

// Host is one host that has a cached BMC section.
type Host struct {
	HostID     string     `json:"hostId"`
	Hostname   string     `json:"hostname"`
	Datacenter string     `json:"datacenter"`
	Power      Power      `json:"power"`
	Controller Controller `json:"controller"`
	Sensors    []Sensor   `json:"sensors"`
	FRU        *FRU       `json:"fru,omitempty"`
	Warnings   []string   `json:"warnings"`
}

// Totals aggregates the snapshot. Sensors counts sensors; the power counters
// count hosts, so PowerOn + PowerOff + PowerUnknown == Hosts.
type Totals struct {
	Hosts            int `json:"hosts"`
	HostsWithSensors int `json:"hostsWithSensors"`
	Sensors          int `json:"sensors"`
	SensorsAvailable int `json:"sensorsAvailable"`
	PowerOn          int `json:"powerOn"`
	PowerOff         int `json:"powerOff"`
	PowerUnknown     int `json:"powerUnknown"`
}

// Result is one aggregated snapshot. Slices are always non-nil so the wire
// payload is [] rather than null, and every list is deterministic.
type Result struct {
	Hosts    []Host   `json:"hosts"`
	Totals   Totals   `json:"totals"`
	Warnings []string `json:"warnings"`
}

// Options configures the BMC API.
type Options struct {
	// Store is the shared hosts-cache.sqlite store.
	Store *hostcache.Store
}

// API serves the read-only BMC overview.
type API struct {
	store *hostcache.Store
}

// NewAPI builds the BMC API. A nil store is a configuration error so the
// daemon fails loudly at startup instead of serving an empty overview.
func NewAPI(opts Options) (*API, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("bmcapi: store is required")
	}
	return &API{store: opts.Store}, nil
}

// Register mounts the BMC route on mux.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/bmc", a.handleOverview)
}

// Snapshot builds the overview from the current cache contents. It is the same
// code path the HTTP handler serves, exported so tests and future consumers can
// reuse it without going through the wire.
//
// A host without a cached section is skipped silently. A malformed or partial
// section becomes a per-host warning and never fails the whole snapshot.
func (a *API) Snapshot(ctx context.Context) (Result, error) {
	result := Result{Hosts: []Host{}, Warnings: []string{}}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	records, err := a.store.GetAllHosts()
	if err != nil {
		return Result{}, fmt.Errorf("read hosts: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	for _, record := range records {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		entry, ok, err := a.store.GetHostSection(record.ID, sectionName)
		if err != nil {
			return Result{}, fmt.Errorf("read bmc section for %s: %w", record.ID, err)
		}
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		if !ok {
			// No cached BMC data for this host: not a BMC host, skip silently.
			continue
		}

		decoded, warnings := decodePayload(entry.DataJSON)
		sort.SliceStable(decoded.Sensors, func(i, j int) bool {
			return decoded.Sensors[i].Name < decoded.Sensors[j].Name
		})

		host := Host{
			HostID:     record.ID,
			Hostname:   firstNonEmpty(record.Name, record.ShortName, record.ID),
			Datacenter: datacenter(record.NodeJSON),
			Power:      decoded.Power,
			Controller: decoded.Controller,
			Sensors:    decoded.Sensors,
			FRU:        decoded.FRU,
			Warnings:   append(warnings, decoded.Warnings...),
		}
		if host.Sensors == nil {
			host.Sensors = []Sensor{}
		}
		sort.Strings(host.Warnings)

		result.Totals.Hosts++
		result.Totals.Sensors += len(host.Sensors)
		for _, sensor := range host.Sensors {
			if sensor.Available {
				result.Totals.SensorsAvailable++
			}
		}
		switch host.Power.State {
		case powerOn:
			result.Totals.PowerOn++
		case powerOff:
			result.Totals.PowerOff++
		default:
			result.Totals.PowerUnknown++
		}
		if len(host.Sensors) > 0 {
			result.Totals.HostsWithSensors++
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

	writeJSON(w, http.StatusOK, struct {
		Success bool `json:"success"`
		Result
	}{Success: true, Result: result})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// payload is the decoded subset of one host's cached bmc section.
type payload struct {
	Power      Power
	Controller Controller
	Sensors    []Sensor
	FRU        *FRU
	Warnings   []string
}

// decodePayload tolerantly decodes a cached bmc section. Accepted shapes:
//   - the plugin's direct payload object (power, controller, sensors, fru, warnings)
//   - an envelope {"bmc":{...}} or {"data":{...}} (RootKey / CollectionEnvelope)
//
// Unknown fields are ignored. Anything undecodable yields a warning, never an
// error: one bad host must not take the whole overview down.
func decodePayload(raw json.RawMessage) (payload, []string) {
	out := payload{Power: Power{State: powerUnknown}}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || isNull(trimmed) {
		return out, []string{"bmc section is empty"}
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return out, []string{fmt.Sprintf("malformed bmc section: %v", err)}
	}

	// Unwrap one RootKey / CollectionEnvelope level.
	for _, key := range []string{"bmc", "data"} {
		inner, ok := obj[key]
		if !ok {
			continue
		}
		inner = bytes.TrimSpace(inner)
		var innerObj map[string]json.RawMessage
		if len(inner) > 0 && inner[0] == '{' && json.Unmarshal(inner, &innerObj) == nil {
			obj = innerObj
		} else {
			return out, []string{fmt.Sprintf("%s envelope is not an object", key)}
		}
		break
	}
	return decodeObject(obj)
}

// decodeObject reads the known keys of one BMC payload object, decoding every
// part independently so a malformed part cannot discard its siblings.
func decodeObject(obj map[string]json.RawMessage) (payload, []string) {
	out := payload{Power: Power{State: powerUnknown}}
	warnings := []string{}

	if raw, ok := obj["power"]; ok {
		power, powerWarnings := decodePower(raw)
		out.Power = power
		warnings = append(warnings, powerWarnings...)
	}
	if raw, ok := obj["controller"]; ok {
		controller, controllerWarnings := decodeController(raw)
		out.Controller = controller
		warnings = append(warnings, controllerWarnings...)
	}
	if raw, ok := obj["sensors"]; ok {
		sensors, sensorWarnings := decodeSensors(raw)
		out.Sensors = sensors
		warnings = append(warnings, sensorWarnings...)
	}
	if raw, ok := obj["fru"]; ok {
		fru, fruWarnings := decodeFRU(raw)
		out.FRU = fru
		warnings = append(warnings, fruWarnings...)
	}
	if raw, ok := obj["warnings"]; ok {
		list, warningWarnings := decodeWarnings(raw)
		out.Warnings = list
		warnings = append(warnings, warningWarnings...)
	}
	return out, warnings
}

// decodePower normalizes the chassis power state. A non-object power block or
// a state outside on|off|unknown becomes unknown with a warning naming the
// original value.
func decodePower(raw json.RawMessage) (Power, []string) {
	power := Power{State: powerUnknown}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || isNull(trimmed) {
		return power, nil
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return power, []string{"power is not an object, using unknown"}
	}

	if stateRaw, ok := obj["state"]; ok && !isNull(bytes.TrimSpace(stateRaw)) {
		var state string
		if err := json.Unmarshal(stateRaw, &state); err != nil {
			return power, []string{fmt.Sprintf("power state %s is not a string, using unknown", strings.TrimSpace(string(stateRaw)))}
		}
		switch normalized := strings.ToLower(strings.TrimSpace(state)); normalized {
		case powerOn:
			power.State = powerOn
		case powerOff:
			power.State = powerOff
		case powerUnknown:
			power.State = powerUnknown
		default:
			return power, []string{fmt.Sprintf("power state %q is not on/off/unknown, using unknown", state)}
		}
	}
	if rawRaw, ok := obj["raw"]; ok {
		if text := decodeString(rawRaw); text != "" {
			power.Raw = text
		}
	}
	return power, nil
}

// decodeSensors decodes each sensor entry independently. An entry that is not
// an object, has no name or carries a non-numeric value is skipped with one
// warning while its siblings survive; a null value is simply absent.
func decodeSensors(raw json.RawMessage) ([]Sensor, []string) {
	sensors := []Sensor{}
	warnings := []string{}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || isNull(trimmed) {
		return sensors, nil
	}

	var entries []json.RawMessage
	if err := json.Unmarshal(trimmed, &entries); err != nil {
		return sensors, []string{"sensors is not a list"}
	}
	for i, entry := range entries {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(entry, &obj); err != nil || obj == nil {
			warnings = append(warnings, fmt.Sprintf("sensor %d: not an object, skipped", i))
			continue
		}
		name := decodeString(obj["name"])
		if name == "" {
			warnings = append(warnings, fmt.Sprintf("sensor %d: missing name, skipped", i))
			continue
		}
		sensor := Sensor{
			Name:    name,
			Reading: decodeString(obj["reading"]),
			Unit:    decodeString(obj["unit"]),
			Status:  decodeString(obj["status"]),
		}
		if availableRaw, ok := obj["available"]; ok {
			_ = json.Unmarshal(availableRaw, &sensor.Available)
		}
		if valueRaw, ok := obj["value"]; ok && !isNull(valueRaw) {
			value, err := parseValue(valueRaw)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("sensor %q: ignoring non-numeric value %s, skipped", name, strings.TrimSpace(string(valueRaw))))
				continue
			}
			sensor.Value = &value
		}
		sensors = append(sensors, sensor)
	}
	return sensors, warnings
}

// parseValue accepts a JSON number or a numeric string.
func parseValue(raw json.RawMessage) (float64, error) {
	text := strings.TrimSpace(string(raw))
	if strings.HasPrefix(text, `"`) {
		var quoted string
		if err := json.Unmarshal(raw, &quoted); err != nil {
			return 0, err
		}
		text = strings.TrimSpace(quoted)
	}
	value, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return 0, err
	}
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, fmt.Errorf("value is not finite")
	}
	return value, nil
}

// decodeController decodes the controller identity. A non-object block is
// dropped with a warning; a wrong field type drops the block too rather than
// failing the host.
func decodeController(raw json.RawMessage) (Controller, []string) {
	var controller Controller
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || isNull(trimmed) {
		return controller, nil
	}
	if trimmed[0] != '{' {
		return controller, []string{"controller is not an object, dropped"}
	}
	if err := json.Unmarshal(trimmed, &controller); err != nil {
		return Controller{}, []string{fmt.Sprintf("controller: %v", err)}
	}
	return controller, nil
}

// decodeFRU decodes the FRU summary. A non-object block is dropped with a
// warning; an all-empty object is treated as absent.
func decodeFRU(raw json.RawMessage) (*FRU, []string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || isNull(trimmed) {
		return nil, nil
	}
	if trimmed[0] != '{' {
		return nil, []string{"fru is not an object, dropped"}
	}
	var fru FRU
	if err := json.Unmarshal(trimmed, &fru); err != nil {
		return nil, []string{fmt.Sprintf("fru: %v", err)}
	}
	if fru == (FRU{}) {
		return nil, nil
	}
	return &fru, nil
}

// decodeWarnings decodes the plugin's own warning list. A non-list field adds
// one warning instead of discarding the host.
func decodeWarnings(raw json.RawMessage) ([]string, []string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || isNull(trimmed) {
		return nil, nil
	}
	var list []string
	if err := json.Unmarshal(trimmed, &list); err != nil {
		return nil, []string{"warnings field is not a list of strings"}
	}
	return list, nil
}

// isNull reports whether a trimmed raw value is the JSON null literal.
func isNull(raw []byte) bool {
	return string(raw) == "null"
}

// decodeString decodes a JSON string, returning "" for an absent or non-string
// value; unknown fields and wrong types never fail the host.
func decodeString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return ""
	}
	return strings.TrimSpace(text)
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

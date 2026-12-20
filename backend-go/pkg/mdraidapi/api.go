// Package mdraidapi exposes the read-only cross-host Linux md software RAID
// overview over HTTP.
//
// It gathers input only from state the daemon already has: every host's cached
// "mdraid" section written by the read-only storage/mdraid plugin. It never
// probes a host, opens SSH, runs mdadm or a command, and it never fabricates an
// array: a host without a cached section is skipped silently, a malformed
// section becomes a per-host warning, and unknown fields are ignored.
package mdraidapi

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
	// sectionName is the host_section_cache section written by storage/mdraid.
	sectionName = "mdraid"
	// requestTimeout bounds one snapshot request; hostcache does not accept a
	// context, so the deadline is checked between store reads.
	requestTimeout = 5 * time.Second
)

// Member is one block device belonging to an md array.
type Member struct {
	Device      string `json:"device"`
	Slot        int    `json:"slot"`
	Failed      bool   `json:"failed,omitempty"`
	Spare       bool   `json:"spare,omitempty"`
	Replacement bool   `json:"replacement,omitempty"`
}

// Rebuild is the progress of an array that is resyncing, recovering,
// reshaping, checking or repairing.
type Rebuild struct {
	Action        string  `json:"action"`
	Percent       float64 `json:"percent,omitempty"`
	FinishMinutes float64 `json:"finishMinutes,omitempty"`
	Speed         string  `json:"speed,omitempty"`
}

// Array is one md array as reported by a host, with the fields ATC understands.
// Numeric fields are always present (zero when the host did not report them).
type Array struct {
	Name           string   `json:"name"`
	Level          string   `json:"level,omitempty"`
	State          []string `json:"state"`
	RaidDevices    int      `json:"raidDevices"`
	WorkingDevices int      `json:"workingDevices"`
	FailedDevices  int      `json:"failedDevices"`
	SpareDevices   int      `json:"spareDevices"`
	Degraded       bool     `json:"degraded"`
	SizeBlocks     int64    `json:"sizeBlocks"`
	Rebuild        *Rebuild `json:"rebuild,omitempty"`
	Devices        []Member `json:"devices"`
}

// Host is one host that has a cached mdraid section.
type Host struct {
	HostID     string   `json:"hostId"`
	Hostname   string   `json:"hostname"`
	Datacenter string   `json:"datacenter"`
	Arrays     []Array  `json:"arrays"`
	Warnings   []string `json:"warnings"`
}

// Totals is recomputed from the decoded arrays; the cached summary block is
// never trusted. Rebuilding counts arrays with a rebuild block, degraded counts
// arrays flagged degraded (or missing a working member), and healthy is
// arrays - degraded.
type Totals struct {
	Hosts           int `json:"hosts"`
	HostsWithArrays int `json:"hostsWithArrays"`
	Arrays          int `json:"arrays"`
	Degraded        int `json:"degraded"`
	Rebuilding      int `json:"rebuilding"`
	FailedDevices   int `json:"failedDevices"`
	Healthy         int `json:"healthy"`
}

// Result is one aggregated snapshot. Slices are always non-nil so the wire
// payload is [] rather than null, and every list is sorted for deterministic
// output.
type Result struct {
	Hosts    []Host   `json:"hosts"`
	Totals   Totals   `json:"totals"`
	Warnings []string `json:"warnings"`
}

// Options configures the mdraid API.
type Options struct {
	// Store is the shared hosts-cache.sqlite store.
	Store *hostcache.Store
}

// API serves the read-only mdraid overview.
type API struct {
	store *hostcache.Store
}

// NewAPI builds the mdraid API. A nil store is a configuration error so the
// daemon fails loudly at startup instead of serving an empty overview.
func NewAPI(opts Options) (*API, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("mdraidapi: store is required")
	}
	return &API{store: opts.Store}, nil
}

// Register mounts the mdraid route on mux.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/mdraid", a.handleOverview)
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
			return Result{}, fmt.Errorf("read mdraid section for %s: %w", h.ID, err)
		}
		if !ok {
			// No cached mdraid data for this host: not an md host, skip.
			continue
		}

		payload, warnings := decodePayload(entry.DataJSON)
		sort.SliceStable(payload.Arrays, func(i, j int) bool {
			return payload.Arrays[i].Name < payload.Arrays[j].Name
		})

		host := Host{
			HostID:     h.ID,
			Hostname:   firstNonEmpty(h.Name, h.ShortName, h.ID),
			Datacenter: datacenter(h.NodeJSON),
			Arrays:     payload.Arrays,
			Warnings:   append(warnings, payload.Warnings...),
		}
		if host.Arrays == nil {
			host.Arrays = []Array{}
		}
		sort.Strings(host.Warnings)

		// Totals are derived from the decoded arrays, never copied from the
		// payload's summary block: an array that lost a member is degraded even
		// when the cached flag says otherwise.
		result.Totals.Hosts++
		result.Totals.Arrays += len(host.Arrays)
		if len(host.Arrays) > 0 {
			result.Totals.HostsWithArrays++
		}
		for _, array := range host.Arrays {
			if array.Degraded {
				result.Totals.Degraded++
			}
			if array.Rebuild != nil {
				result.Totals.Rebuilding++
			}
			result.Totals.FailedDevices += array.FailedDevices
		}
		result.Hosts = append(result.Hosts, host)
	}

	result.Totals.Healthy = result.Totals.Arrays - result.Totals.Degraded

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

// payload is the decoded subset of one host's cached mdraid section.
type payload struct {
	Arrays   []Array
	Warnings []string
}

// decodePayload tolerantly decodes a cached mdraid section. The accepted shape
// is the plugin's direct payload:
//
//	{"source":"mdstat","arrays":[...],"summary":{...},"warnings":[...]}
//
// Unknown fields are ignored. Anything undecodable yields a warning, never an
// error: one bad host must not take the whole overview down.
func decodePayload(raw json.RawMessage) (payload, []string) {
	out := payload{Arrays: []Array{}}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return out, []string{"mdraid section is empty"}
	}
	if trimmed[0] != '{' {
		return out, []string{"mdraid section is not a JSON object"}
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return out, []string{fmt.Sprintf("mdraid section: %v", err)}
	}
	return decodeObject(obj)
}

// decodeObject reads the known keys of one mdraid payload object.
func decodeObject(obj map[string]json.RawMessage) (payload, []string) {
	out := payload{Arrays: []Array{}}
	warnings := []string{}

	arraysRaw, hasArrays := obj["arrays"]
	if !hasArrays {
		return out, []string{"mdraid section has no arrays list"}
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(arraysRaw, &entries); err != nil {
		return out, []string{"mdraid arrays field is not a list"}
	}
	out.Arrays, warnings = decodeArrays(entries)

	if warningsRaw, ok := obj["warnings"]; ok {
		var list []string
		if err := json.Unmarshal(warningsRaw, &list); err != nil {
			warnings = append(warnings, "mdraid warnings field is not a list of strings")
		} else {
			out.Warnings = normalizeStrings(list)
		}
	}
	return out, warnings
}

// decodeArrays decodes each array entry independently so one malformed entry is
// skipped with a warning while its siblings survive.
func decodeArrays(entries []json.RawMessage) ([]Array, []string) {
	arrays := make([]Array, 0, len(entries))
	warnings := []string{}
	for i, entry := range entries {
		var raw arrayPayload
		if err := json.Unmarshal(entry, &raw); err != nil {
			warnings = append(warnings, fmt.Sprintf("array %d: %v", i, err))
			continue
		}
		name := strings.TrimSpace(raw.Name)
		if name == "" {
			warnings = append(warnings, fmt.Sprintf("array %d: missing name, skipped", i))
			continue
		}
		array, arrayWarnings := raw.build(name)
		warnings = append(warnings, arrayWarnings...)
		arrays = append(arrays, array)
	}
	return arrays, warnings
}

// arrayPayload is the tolerant wire shape of one array. Numeric and structured
// fields stay raw so a wrong type only costs that field, never the entry.
type arrayPayload struct {
	Name           string          `json:"name"`
	Level          string          `json:"level"`
	State          json.RawMessage `json:"state"`
	RaidDevices    json.RawMessage `json:"raidDevices"`
	WorkingDevices json.RawMessage `json:"workingDevices"`
	FailedDevices  json.RawMessage `json:"failedDevices"`
	SpareDevices   json.RawMessage `json:"spareDevices"`
	Degraded       json.RawMessage `json:"degraded"`
	SizeBlocks     json.RawMessage `json:"sizeBlocks"`
	Rebuild        json.RawMessage `json:"rebuild"`
	Devices        json.RawMessage `json:"devices"`
}

func (r arrayPayload) build(name string) (Array, []string) {
	warnings := []string{}
	raid := parseInt(r.RaidDevices)
	working := parseInt(r.WorkingDevices)

	array := Array{
		Name:           name,
		Level:          strings.TrimSpace(r.Level),
		State:          textList(r.State),
		RaidDevices:    raid,
		WorkingDevices: working,
		FailedDevices:  parseInt(r.FailedDevices),
		SpareDevices:   parseInt(r.SpareDevices),
		// A payload flag can never hide a missing member.
		Degraded:   parseBool(r.Degraded) || working < raid,
		SizeBlocks: int64(parseNumber(r.SizeBlocks)),
		Devices:    decodeMembers(r.Devices),
	}

	rebuildText := strings.TrimSpace(string(r.Rebuild))
	if rebuildText != "" && rebuildText != "null" {
		var raw rebuildPayload
		if err := json.Unmarshal(r.Rebuild, &raw); err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: rebuild field is not an object", name))
		} else if rebuild := raw.build(); rebuild != nil {
			array.Rebuild = rebuild
		}
	}

	return array, warnings
}

// memberPayload is the wire shape of one array member.
type memberPayload struct {
	Device      string          `json:"device"`
	Slot        json.RawMessage `json:"slot"`
	Failed      bool            `json:"failed"`
	Spare       bool            `json:"spare"`
	Replacement bool            `json:"replacement"`
}

// decodeMembers decodes the member list, dropping entries without a usable
// device name, then sorts by slot and device for deterministic output.
func decodeMembers(raw json.RawMessage) []Member {
	members := []Member{}
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return members
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return members
	}
	for _, entry := range entries {
		var m memberPayload
		if err := json.Unmarshal(entry, &m); err != nil {
			continue
		}
		device := strings.TrimSpace(m.Device)
		if device == "" {
			continue
		}
		members = append(members, Member{
			Device:      device,
			Slot:        parseInt(m.Slot),
			Failed:      m.Failed,
			Spare:       m.Spare,
			Replacement: m.Replacement,
		})
	}
	sort.SliceStable(members, func(i, j int) bool {
		if members[i].Slot != members[j].Slot {
			return members[i].Slot < members[j].Slot
		}
		return members[i].Device < members[j].Device
	})
	return members
}

// rebuildPayload is the wire shape of one rebuild progress block.
type rebuildPayload struct {
	Action        string          `json:"action"`
	Percent       json.RawMessage `json:"percent"`
	FinishMinutes json.RawMessage `json:"finishMinutes"`
	Speed         string          `json:"speed"`
}

func (r rebuildPayload) build() *Rebuild {
	rebuild := Rebuild{
		Action:        strings.TrimSpace(r.Action),
		Percent:       parseNumber(r.Percent),
		FinishMinutes: parseNumber(r.FinishMinutes),
		Speed:         strings.TrimSpace(r.Speed),
	}
	if rebuild.Action == "" && rebuild.Percent == 0 && rebuild.FinishMinutes == 0 && rebuild.Speed == "" {
		return nil
	}
	return &rebuild
}

// parseNumber tolerantly parses one numeric field, accepting a JSON number or a
// numeric string. An absent/null/malformed field is 0.
func parseNumber(raw json.RawMessage) float64 {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return 0
	}
	if strings.HasPrefix(text, `"`) {
		var quoted string
		if err := json.Unmarshal(raw, &quoted); err != nil {
			return 0
		}
		text = strings.TrimSpace(quoted)
	}
	value, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	return value
}

func parseInt(raw json.RawMessage) int {
	return int(parseNumber(raw))
}

// parseBool accepts a JSON boolean (or the strings "true"/"false"); anything
// else is false.
func parseBool(raw json.RawMessage) bool {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return false
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err == nil {
		return value
	}
	var quoted string
	if err := json.Unmarshal(raw, &quoted); err == nil {
		return strings.EqualFold(strings.TrimSpace(quoted), "true")
	}
	return false
}

// textList accepts a JSON array of strings or one whitespace/comma separated
// string ("active resyncing").
func textList(raw json.RawMessage) []string {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return []string{}
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		return normalizeStrings(list)
	}
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		return normalizeStrings(strings.FieldsFunc(one, func(r rune) bool {
			return r == ' ' || r == '\t' || r == ','
		}))
	}
	return []string{}
}

func normalizeStrings(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if v := strings.TrimSpace(value); v != "" {
			out = append(out, v)
		}
	}
	return out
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

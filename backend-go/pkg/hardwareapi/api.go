// Package hardwareapi exposes the read-only cross-host hardware inventory over
// HTTP.
//
// It aggregates only state the daemon already has: the hosts table and the
// cached "hardware" section written by the read-only system/hardware plugin. It
// never probes a host, runs a command, opens SSH or mutates anything; every
// store read is bounded by the request context and the output is fully sorted
// so repeated requests over the same cache return identical JSON.
package hardwareapi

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
	// Section is the host_section_cache section written by system/hardware.
	Section = "hardware"

	// requestTimeout bounds one aggregation request. The hostcache reads are
	// synchronous SQLite calls that take no context, so the context is checked
	// before and after every store call instead.
	requestTimeout = 5 * time.Second
)

// Component kinds the inventory groups. A cached component with any other
// kind is surfaced as a per-host warning instead of being silently dropped.
const (
	KindCPU    = "cpu"
	KindMemory = "memory"
	KindGPU    = "gpu"
	KindDisk   = "disk"
	KindSystem = "system"
)

// Options configures the hardware inventory API.
type Options struct {
	// Store is the shared hosts-cache.sqlite store.
	Store *hostcache.Store
}

// API serves the read-only cross-host hardware inventory.
type API struct {
	store *hostcache.Store
	// now is the clock used for generatedAt; tests replace it so repeated
	// requests can be compared byte for byte.
	now func() time.Time
}

// NewAPI builds the hardware inventory API. A nil store is a configuration
// error so the daemon fails loudly at startup instead of serving an empty view.
func NewAPI(opts Options) (*API, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("hardwareapi: store is required")
	}
	return &API{store: opts.Store, now: time.Now}, nil
}

// Register mounts the hardware inventory route on mux.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/hardware", a.handleInventory)
}

// Component is one piece of discovered hardware with the same fields as the
// plugin's hardware.Component.
type Component struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Detail string `json:"detail,omitempty"`
	Serial string `json:"serial,omitempty"`
	Size   string `json:"size,omitempty"`
	Extra  string `json:"extra,omitempty"`
}

// Components groups one host's components by kind. Every list is always
// present ([] rather than null) and sorted by name.
type Components struct {
	CPU    []Component `json:"cpu"`
	Memory []Component `json:"memory"`
	GPU    []Component `json:"gpu"`
	Disk   []Component `json:"disk"`
	System []Component `json:"system"`
}

// Host is one inventory host that has a cached hardware section.
type Host struct {
	HostID      string     `json:"hostId"`
	Hostname    string     `json:"hostname"`
	CollectedAt string     `json:"collectedAt,omitempty"`
	Source      string     `json:"source,omitempty"`
	ReadOnly    bool       `json:"readOnly"`
	Components  Components `json:"components"`
	Warnings    []string   `json:"warnings"`
}

// Summary aggregates the whole inventory. The per-kind counts are component
// counts; GPU and Disk are repeated as their own fields for the view cards.
type Summary struct {
	Hosts       int    `json:"hosts"`
	Components  int    `json:"components"`
	CPU         int    `json:"cpu"`
	Memory      int    `json:"memory"`
	GPU         int    `json:"gpu"`
	Disk        int    `json:"disk"`
	System      int    `json:"system"`
	MemoryTotal string `json:"memoryTotal,omitempty"`
}

// Result is the payload of GET /api/hardware.
type Result struct {
	GeneratedAt string   `json:"generatedAt"`
	ReadOnly    bool     `json:"readOnly"`
	Summary     Summary  `json:"summary"`
	Hosts       []Host   `json:"hosts"`
	Warnings    []string `json:"warnings"`
}

// Snapshot builds the inventory from the current cache contents. It is the
// same code path the HTTP handler serves, exported so tests and future
// consumers can reuse it without going through the wire.
//
// A host without a cached section is skipped silently. A malformed or partial
// section becomes a per-host warning and never fails the whole response.
func (a *API) Snapshot(ctx context.Context) (Result, error) {
	result := Result{
		GeneratedAt: a.now().UTC().Format(time.RFC3339),
		ReadOnly:    true,
		Hosts:       []Host{},
		Warnings:    []string{},
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	hosts, err := a.store.GetAllHosts()
	if err != nil {
		return Result{}, fmt.Errorf("read hosts: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	for _, h := range hosts {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}

		entry, ok, err := a.store.GetHostSection(h.ID, Section)
		if err != nil {
			return Result{}, fmt.Errorf("read hardware section for %s: %w", h.ID, err)
		}
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		if !ok {
			continue
		}

		state, warnings := decodeSection(entry.DataJSON)
		result.Hosts = append(result.Hosts, Host{
			HostID:      h.ID,
			Hostname:    hostnameOf(h),
			CollectedAt: state.CollectedAt,
			Source:      state.Source,
			ReadOnly:    true,
			Components:  state.Components,
			Warnings:    cleanList(append(warnings, state.Warnings...)),
		})
	}

	sort.Slice(result.Hosts, func(i, j int) bool { return hostLess(result.Hosts[i], result.Hosts[j]) })
	result.Summary = summarize(result.Hosts)

	// Flatten the per-host warnings in sorted host order, each prefixed with the
	// host it came from, and sort the flattened list so it never depends on map
	// iteration or cache row order.
	for _, host := range result.Hosts {
		for _, warning := range host.Warnings {
			result.Warnings = append(result.Warnings, host.Hostname+": "+warning)
		}
	}
	sort.Strings(result.Warnings)
	return result, nil
}

func (a *API) handleInventory(w http.ResponseWriter, r *http.Request) {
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

// hostnameOf prefers the operator-visible name and falls back to the short
// name and finally the id so a host is never rendered nameless.
func hostnameOf(h hostcache.NodeRecord) string {
	if name := strings.TrimSpace(h.Name); name != "" {
		return name
	}
	if name := strings.TrimSpace(h.ShortName); name != "" {
		return name
	}
	return h.ID
}

func hostLess(a, b Host) bool {
	an, bn := strings.ToLower(a.Hostname), strings.ToLower(b.Hostname)
	if an != bn {
		return an < bn
	}
	if a.Hostname != b.Hostname {
		return a.Hostname < b.Hostname
	}
	return a.HostID < b.HostID
}

// state is the tolerant local shape of the plugin payload. It is deliberately
// a copy instead of the plugin type so this API keeps decoding older or newer
// payloads instead of inheriting the plugin's struct changes.
type state struct {
	Components  Components
	Source      string
	CollectedAt string
	Warnings    []string
}

// cachedComponent is the wire shape of one component entry. Unknown fields
// are ignored by encoding/json.
type cachedComponent struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Detail string `json:"detail"`
	Serial string `json:"serial"`
	Size   string `json:"size"`
	Extra  string `json:"extra"`
}

// emptyComponents returns the all-present grouping used for every host entry.
func emptyComponents() Components {
	return Components{
		CPU:    []Component{},
		Memory: []Component{},
		GPU:    []Component{},
		Disk:   []Component{},
		System: []Component{},
	}
}

// decodeSection decodes one cached hardware section defensively. Every
// top-level field is decoded independently so a malformed list does not
// discard the rest, and each failure becomes a warning instead of an error.
//
// Accepted shapes:
//   - the plugin's direct payload {"components":[...],"source":...,"collectedAt":...,"warnings":[...]}
//   - an envelope {"hardware":{...}} or {"data":{...}} (RootKey / CollectionEnvelope)
//   - a bare array of component entries (legacy/foreign writer)
func decodeSection(raw json.RawMessage) (state, []string) {
	out := state{Components: emptyComponents()}
	warnings := []string{}

	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return out, []string{"hardware section is empty"}
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		var entries []json.RawMessage
		if arrayErr := json.Unmarshal(trimmed, &entries); arrayErr == nil {
			components, componentWarnings := decodeComponents(entries)
			out.Components = components
			return out, componentWarnings
		}
		return out, []string{fmt.Sprintf("malformed hardware section: %v", err)}
	}

	// Unwrap one RootKey / CollectionEnvelope level. The inner value may be the
	// payload object or just the component list.
	haveComponents := false
	for _, key := range []string{"hardware", "data"} {
		inner, ok := obj[key]
		if !ok {
			continue
		}
		inner = bytes.TrimSpace(inner)
		if len(inner) == 0 {
			continue
		}
		switch inner[0] {
		case '{':
			var innerObj map[string]json.RawMessage
			if err := json.Unmarshal(inner, &innerObj); err == nil {
				obj = innerObj
			}
		case '[':
			var entries []json.RawMessage
			if err := json.Unmarshal(inner, &entries); err == nil {
				components, componentWarnings := decodeComponents(entries)
				out.Components = components
				warnings = append(warnings, componentWarnings...)
				haveComponents = true
			}
		}
	}

	if value, ok := obj["source"]; ok {
		if err := json.Unmarshal(value, &out.Source); err != nil {
			warnings = append(warnings, fmt.Sprintf("source: %v", err))
		} else {
			out.Source = strings.TrimSpace(out.Source)
		}
	}

	if value, ok := obj["collectedAt"]; ok {
		if err := json.Unmarshal(value, &out.CollectedAt); err != nil {
			warnings = append(warnings, fmt.Sprintf("collectedAt: %v", err))
		} else {
			out.CollectedAt = strings.TrimSpace(out.CollectedAt)
		}
	}

	if value, ok := obj["warnings"]; ok {
		if err := json.Unmarshal(value, &out.Warnings); err != nil {
			warnings = append(warnings, fmt.Sprintf("warnings: %v", err))
		}
	}

	if value, ok := obj["components"]; ok {
		var entries []json.RawMessage
		if err := json.Unmarshal(value, &entries); err != nil {
			warnings = append(warnings, fmt.Sprintf("components: %v", err))
		} else {
			components, componentWarnings := decodeComponents(entries)
			out.Components = components
			warnings = append(warnings, componentWarnings...)
			haveComponents = true
		}
	}
	if !haveComponents {
		warnings = append(warnings, "hardware section has no components list")
	}

	return out, warnings
}

// decodeComponents decodes each component entry independently, groups the
// known kinds and sorts every group so the payload is deterministic. One
// malformed entry is skipped with a warning while its siblings survive.
func decodeComponents(entries []json.RawMessage) (Components, []string) {
	grouped := emptyComponents()
	warnings := []string{}

	for i, entry := range entries {
		var raw cachedComponent
		if err := json.Unmarshal(entry, &raw); err != nil {
			warnings = append(warnings, fmt.Sprintf("component %d: %v", i, err))
			continue
		}

		component := Component{
			Kind:   strings.ToLower(strings.TrimSpace(raw.Kind)),
			Name:   strings.TrimSpace(raw.Name),
			Detail: strings.TrimSpace(raw.Detail),
			Serial: strings.TrimSpace(raw.Serial),
			Size:   strings.TrimSpace(raw.Size),
			Extra:  strings.TrimSpace(raw.Extra),
		}
		if component.Name == "" {
			warnings = append(warnings, fmt.Sprintf("component %d: missing name, skipped", i))
			continue
		}

		switch component.Kind {
		case KindCPU:
			grouped.CPU = append(grouped.CPU, component)
		case KindMemory:
			grouped.Memory = append(grouped.Memory, component)
		case KindGPU:
			grouped.GPU = append(grouped.GPU, component)
		case KindDisk:
			grouped.Disk = append(grouped.Disk, component)
		case KindSystem:
			grouped.System = append(grouped.System, component)
		case "":
			warnings = append(warnings, fmt.Sprintf("component %d: missing kind, skipped", i))
		default:
			warnings = append(warnings, fmt.Sprintf("component %d: unknown kind %q, skipped", i, component.Kind))
		}
	}

	for _, list := range [][]Component{grouped.CPU, grouped.Memory, grouped.GPU, grouped.Disk, grouped.System} {
		sort.Slice(list, func(i, j int) bool { return componentLess(list[i], list[j]) })
	}
	return grouped, warnings
}

func componentLess(a, b Component) bool {
	if a.Name != b.Name {
		return a.Name < b.Name
	}
	if a.Detail != b.Detail {
		return a.Detail < b.Detail
	}
	if a.Serial != b.Serial {
		return a.Serial < b.Serial
	}
	if a.Size != b.Size {
		return a.Size < b.Size
	}
	return a.Extra < b.Extra
}

// summarize counts components per kind and sums the reported memory sizes.
// MemoryTotal is only set when every memory component carries a parseable
// size: a partial total would be misleading, so it is left out instead.
func summarize(hosts []Host) Summary {
	summary := Summary{Hosts: len(hosts)}
	var memoryBytes int64
	memorySeen := true

	for _, host := range hosts {
		summary.CPU += len(host.Components.CPU)
		summary.Memory += len(host.Components.Memory)
		summary.GPU += len(host.Components.GPU)
		summary.Disk += len(host.Components.Disk)
		summary.System += len(host.Components.System)

		for _, component := range host.Components.Memory {
			bytes, ok := parseSize(component.Size)
			if !ok {
				memorySeen = false
				continue
			}
			memoryBytes += bytes
		}
	}

	summary.Components = summary.CPU + summary.Memory + summary.GPU + summary.Disk + summary.System
	if memorySeen && summary.Memory > 0 {
		summary.MemoryTotal = humanizeBytes(memoryBytes)
	}
	return summary
}

// sizeUnits maps a rendered size suffix to its byte multiplier. Binary units
// are what the hardware plugin emits; decimal units are accepted too so a
// foreign writer cannot lose the total.
var sizeUnits = []struct {
	suffix string
	scale  float64
}{
	{"KiB", 1 << 10},
	{"MiB", 1 << 20},
	{"GiB", 1 << 30},
	{"TiB", 1 << 40},
	{"PiB", 1 << 50},
	{"EiB", 1 << 60},
	{"KB", 1e3},
	{"MB", 1e6},
	{"GB", 1e9},
	{"TB", 1e12},
	{"PB", 1e15},
	{"EB", 1e18},
	{"B", 1},
}

// bareSuffixScale maps the bare lsblk suffix ("931.5G") to decimal bytes.
var bareSuffixScale = map[byte]float64{
	'K': 1e3,
	'M': 1e6,
	'G': 1e9,
	'T': 1e12,
	'P': 1e15,
	'E': 1e18,
}

// parseSize parses a rendered size such as "16 GiB" or "931.5G" back into
// bytes. It reports false for an empty or unparseable value.
func parseSize(size string) (int64, bool) {
	text := strings.TrimSpace(size)
	if text == "" {
		return 0, false
	}

	scale := float64(1)
	matched := false
	for _, unit := range sizeUnits {
		if strings.HasSuffix(text, unit.suffix) {
			scale = unit.scale
			text = strings.TrimSpace(strings.TrimSuffix(text, unit.suffix))
			matched = true
			break
		}
	}
	// lsblk also emits a bare "G"/"T" suffix without the trailing B.
	if !matched && text != "" {
		if bare, ok := bareSuffixScale[text[len(text)-1]]; ok {
			scale = bare
			text = strings.TrimSpace(text[:len(text)-1])
		}
	}

	value, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0, false
	}
	return int64(math.Round(value * scale)), true
}

// humanizeBytes renders a byte count with binary units, matching the plugin's
// rendering so the summed total is readable.
func humanizeBytes(n int64) string {
	if n <= 0 {
		return "0 B"
	}
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	value := float64(n)
	i := 0
	for value >= 1024 && i < len(units)-1 {
		value /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	rendered := strconv.FormatFloat(value, 'f', 1, 64)
	rendered = strings.TrimSuffix(rendered, ".0")
	return rendered + " " + units[i]
}

// cleanList trims, drops empties, dedupes and sorts a text list.
func cleanList(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, value := range in {
		v := strings.TrimSpace(value)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

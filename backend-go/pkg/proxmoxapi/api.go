// Package proxmoxapi exposes the read-only cross-host Proxmox VE cluster
// overview over HTTP.
//
// It aggregates only state the daemon already has: the hosts table and the
// cached "proxmox" section written by the read-only vm/proxmox plugin. It never
// contacts a Proxmox endpoint, opens SSH, runs a command or mutates a cluster;
// every store read is bounded by the request context and the output is fully
// sorted so repeated requests over the same cache return identical JSON.
package proxmoxapi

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
	// Section is the host_section_cache section written by vm/proxmox.
	Section = "proxmox"

	// requestTimeout bounds one aggregation request. The hostcache reads are
	// synchronous SQLite calls that take no context, so the context is checked
	// before and after every store call instead.
	requestTimeout = 5 * time.Second

	// Caps keep one response bounded even when many hosts watch many clusters.
	// The HA resource and migration caps are global to the snapshot; the node
	// cap applies per cluster.
	maxHosts           = 64
	maxClusters        = 8
	maxNodesPerCluster = 64
	maxHAResources     = 1000
	maxMigrations      = 500
)

// Node health levels reported in Node.Level.
const (
	levelOK      = "ok"
	levelWarning = "warning"
	levelError   = "error"
	levelOffline = "offline"
)

// Options configures the Proxmox overview API.
type Options struct {
	// Store is the shared hosts-cache.sqlite store.
	Store *hostcache.Store
}

// API serves the read-only cross-host Proxmox overview.
type API struct {
	store *hostcache.Store
	// now is the clock used for generatedAt; tests replace it so repeated
	// requests can be compared byte for byte.
	now func() time.Time
}

// NewAPI builds the Proxmox overview API. A nil store is a configuration error
// so the daemon fails loudly at startup instead of serving an empty overview.
func NewAPI(opts Options) (*API, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("proxmoxapi: store is required")
	}
	return &API{store: opts.Store, now: time.Now}, nil
}

// Register mounts the Proxmox overview route on mux.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/proxmox", a.handleOverview)
}

// Summary aggregates the whole snapshot. Hosts counts the ATC hosts merged
// into the response (one host contributes to one cluster); Nodes counts the
// merged cluster members and NodesOnline the online subset. Guests counts
// QEMU/KVM VMs plus LXC containers and GuestsRunning the running subset.
type Summary struct {
	Clusters      int `json:"clusters"`
	Hosts         int `json:"hosts"`
	Nodes         int `json:"nodes"`
	NodesOnline   int `json:"nodesOnline"`
	Guests        int `json:"guests"`
	GuestsRunning int `json:"guestsRunning"`
	HAResources   int `json:"haResources"`
	Migrations    int `json:"migrations"`
	Warnings      int `json:"warnings"`
}

// Node is one merged cluster member.
type Node struct {
	Name       string `json:"name"`
	Online     bool   `json:"online"`
	Level      string `json:"level"`
	HAState    string `json:"haState,omitempty"`
	CPUCores   int    `json:"cpuCores"`
	MemUsed    int64  `json:"memUsed"`
	MemTotal   int64  `json:"memTotal"`
	PVEVersion string `json:"pveVersion,omitempty"`
}

// Guests counts the guests of one cluster after merging duplicates by
// type+vmid: VMs are QEMU/KVM guests, Containers are LXC guests.
type Guests struct {
	VMs        int `json:"vms"`
	Containers int `json:"containers"`
	Running    int `json:"running"`
}

// HAResource is one merged HA resource.
type HAResource struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	State      string `json:"state"`
	ActiveNode string `json:"activeNode,omitempty"`
	StatusText string `json:"statusText,omitempty"`
	Error      bool   `json:"error"`
}

// Migration is one merged migration task.
type Migration struct {
	TaskID     string `json:"taskId"`
	Type       string `json:"type"`
	VMID       int    `json:"vmid"`
	VMName     string `json:"vmName,omitempty"`
	SourceNode string `json:"sourceNode,omitempty"`
	TargetNode string `json:"targetNode,omitempty"`
	Running    bool   `json:"running"`
	Failed     bool   `json:"failed"`
	OK         bool   `json:"ok"`
}

// Cluster is one Proxmox VE cluster (one API endpoint) merged from every ATC
// host that watches it.
type Cluster struct {
	Endpoint    string       `json:"endpoint"`
	Version     string       `json:"version,omitempty"`
	Release     string       `json:"release,omitempty"`
	HostIDs     []string     `json:"hostIds"`
	Hostnames   []string     `json:"hostnames"`
	Quorate     bool         `json:"quorate"`
	QuorumKnown bool         `json:"quorumKnown"`
	Nodes       []Node       `json:"nodes"`
	Guests      Guests       `json:"guests"`
	HAResources []HAResource `json:"haResources"`
	Migrations  []Migration  `json:"migrations"`
	Warnings    []string     `json:"warnings"`
}

// Result is the payload of GET /api/proxmox. Slices are always non-nil so the
// wire payload is [] rather than null, and every list is sorted.
type Result struct {
	GeneratedAt string    `json:"generatedAt"`
	ReadOnly    bool      `json:"readOnly"`
	Summary     Summary   `json:"summary"`
	Clusters    []Cluster `json:"clusters"`
	Warnings    []string  `json:"warnings"`
}

// Snapshot builds the overview from the current cache contents. It is the same
// code path the HTTP handler serves, exported so tests and future consumers can
// reuse it without going through the wire.
//
// A host without a cached section is skipped silently. A malformed or partial
// section becomes a per-host warning and never fails the whole response.
func (a *API) Snapshot(ctx context.Context) (Result, error) {
	result := Result{
		GeneratedAt: a.now().UTC().Format(time.RFC3339),
		ReadOnly:    true,
		Clusters:    []Cluster{},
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

	// Process hosts in a stable order so caps and merge tiebreaks never depend
	// on SQLite row order.
	sort.SliceStable(hosts, func(i, j int) bool {
		an, bn := strings.ToLower(hostnameOf(hosts[i])), strings.ToLower(hostnameOf(hosts[j]))
		if an != bn {
			return an < bn
		}
		return hosts[i].ID < hosts[j].ID
	})

	accs := map[string]*clusterAcc{}
	standalone := []string{}
	mergedHosts := 0
	skippedHosts := 0
	skippedClusters := 0

	for _, h := range hosts {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		entry, ok, err := a.store.GetHostSection(h.ID, Section)
		if err != nil {
			return Result{}, fmt.Errorf("read proxmox section for %s: %w", h.ID, err)
		}
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		if !ok {
			continue
		}

		hostname := hostnameOf(h)
		if mergedHosts >= maxHosts {
			skippedHosts++
			continue
		}

		state, warnings := decodeSection(entry.DataJSON)
		endpoint := normalizeEndpoint(state.Endpoint)
		if endpoint == "" {
			for _, warning := range append([]string{"proxmox section has no endpoint"}, warnings...) {
				if msg := withHost(hostname, warning); msg != "" {
					standalone = append(standalone, msg)
				}
			}
			continue
		}

		acc, exists := accs[endpoint]
		if !exists {
			if len(accs) >= maxClusters {
				skippedClusters++
				continue
			}
			acc = newClusterAcc(endpoint)
			accs[endpoint] = acc
		}
		acc.mergeHost(h.ID, hostname, entry.UpdatedAt, state, warnings)
		mergedHosts++
	}

	if skippedHosts > 0 {
		standalone = append(standalone, fmt.Sprintf("host limit reached (%d): %d host section(s) skipped", maxHosts, skippedHosts))
	}
	if skippedClusters > 0 {
		standalone = append(standalone, fmt.Sprintf("cluster limit reached (%d): %d host section(s) skipped", maxClusters, skippedClusters))
	}

	haBudget, migrationBudget := maxHAResources, maxMigrations
	for _, endpoint := range sortedKeys(accs) {
		cluster, usedHA, usedMigrations := accs[endpoint].toCluster(haBudget, migrationBudget)
		haBudget -= usedHA
		migrationBudget -= usedMigrations
		result.Clusters = append(result.Clusters, cluster)
	}

	result.Summary.Clusters = len(result.Clusters)
	for _, cluster := range result.Clusters {
		result.Summary.Hosts += len(cluster.HostIDs)
		result.Summary.Nodes += len(cluster.Nodes)
		for _, node := range cluster.Nodes {
			if node.Online {
				result.Summary.NodesOnline++
			}
		}
		result.Summary.Guests += cluster.Guests.VMs + cluster.Guests.Containers
		result.Summary.GuestsRunning += cluster.Guests.Running
		result.Summary.HAResources += len(cluster.HAResources)
		result.Summary.Migrations += len(cluster.Migrations)
		result.Warnings = append(result.Warnings, cluster.Warnings...)
	}
	result.Warnings = append(result.Warnings, standalone...)
	result.Warnings = cleanList(result.Warnings)
	result.Summary.Warnings = len(result.Warnings)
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

// normalizeEndpoint trims whitespace and a trailing slash so the same PVE
// cluster written as "https://pve:8006/" and "https://pve:8006" merges into one
// cluster entry.
func normalizeEndpoint(endpoint string) string {
	return strings.TrimRight(strings.TrimSpace(endpoint), "/")
}

func withHost(hostname, warning string) string {
	w := strings.TrimSpace(warning)
	if w == "" {
		return ""
	}
	return hostname + ": " + w
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if s := strings.TrimSpace(value); s != "" {
			return s
		}
	}
	return ""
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

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// ---------------------------------------------------------------------------
// tolerant decoding
// ---------------------------------------------------------------------------

// sectionState is the tolerant local shape of one cached proxmox section. It is
// deliberately a copy instead of the plugin type so this API keeps decoding
// older or newer payloads instead of inheriting the plugin's struct changes.
type sectionState struct {
	Endpoint   string
	Version    string
	Release    string
	Nodes      []nodeRow
	VMs        []guestRow
	Containers []guestRow
	Summary    summaryRow
	Cluster    clusterRow
	Errors     []string
}

// nodeRow is one cluster member with the fields ATC understands.
type nodeRow struct {
	Name       string
	Online     bool
	HAState    string
	CPUCores   int
	MemUsed    int64
	MemTotal   int64
	PVEVersion string
	Level      string
	CPUUsage   float64
	LoadAvg    []float64
	Uptime     int64
}

// guestRow is one VM or container.
type guestRow struct {
	VMID   int
	Name   string
	Type   string // "qemu" or "lxc"
	Status string
}

// summaryRow is the plugin's per-node summary counts.
type summaryRow struct {
	VMs        int
	Containers int
	Running    int
}

// clusterRow mirrors the cached cluster object.
type clusterRow struct {
	Quorate     bool
	QuorumKnown bool
	Nodes       []nodeRow
	HAResources []haRow
	Migrations  []migrationRow
	Warnings    []string
}

// haRow is one HA resource.
type haRow struct {
	ID         string
	Type       string
	State      string
	ActiveNode string
	StatusText string
	Error      bool
}

// migrationRow is one migration task. StartTime stays internal: it orders the
// output but is not part of the aggregated response.
type migrationRow struct {
	TaskID     string
	Type       string
	VMID       int
	VMName     string
	SourceNode string
	TargetNode string
	Running    bool
	Failed     bool
	OK         bool
	StartTime  int64
}

func emptyClusterRow() clusterRow {
	return clusterRow{
		Nodes:       []nodeRow{},
		HAResources: []haRow{},
		Migrations:  []migrationRow{},
		Warnings:    []string{},
	}
}

// decodeSection decodes one cached proxmox section defensively. Every
// top-level field is decoded independently so a malformed list does not discard
// the rest, and each failure becomes a warning instead of an error.
//
// Accepted shapes:
//   - the plugin's direct payload {"endpoint":...,"cluster":{...},"vms":[...],...}
//   - a {"data":{...}} envelope (also covers {"success":true,"data":{...}})
//   - any of the above with extra fields, which are ignored
func decodeSection(raw json.RawMessage) (sectionState, []string) {
	out := sectionState{
		Nodes:      []nodeRow{},
		VMs:        []guestRow{},
		Containers: []guestRow{},
		Cluster:    emptyClusterRow(),
	}
	warnings := []string{}

	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return out, []string{"proxmox section is empty"}
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return out, []string{fmt.Sprintf("malformed proxmox section: %v", err)}
	}
	if fields == nil {
		return out, []string{"proxmox section is not a JSON object"}
	}
	fields = unwrapData(fields)

	out.Endpoint = stringField(fields, "endpoint", &warnings)
	out.Version = stringField(fields, "version", &warnings)
	out.Release = stringField(fields, "release", &warnings)
	out.Nodes = decodeNodeList(fields, "nodes", &warnings)
	out.VMs = decodeGuestList(fields, "vms", "qemu", &warnings)
	out.Containers = decodeGuestList(fields, "containers", "lxc", &warnings)
	out.Summary = decodeSummary(fields, &warnings)
	out.Cluster = decodeCluster(fields, &warnings)
	out.Errors = decodeStringList(fields, "errors", &warnings)

	return out, warnings
}

// unwrapData unwraps one {"data":{...}} envelope level. A non-object data value
// is left alone so the outer object is still decoded.
func unwrapData(fields map[string]json.RawMessage) map[string]json.RawMessage {
	inner, ok := fields["data"]
	if !ok {
		return fields
	}
	inner = bytes.TrimSpace(inner)
	if len(inner) == 0 || inner[0] != '{' {
		return fields
	}
	var innerFields map[string]json.RawMessage
	if err := json.Unmarshal(inner, &innerFields); err != nil || innerFields == nil {
		return fields
	}
	return innerFields
}

func stringField(fields map[string]json.RawMessage, key string, warnings *[]string) string {
	raw, ok := fields[key]
	if !ok {
		return ""
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		*warnings = append(*warnings, fmt.Sprintf("%s: expected a string", key))
		return ""
	}
	return strings.TrimSpace(value)
}

func intField(fields map[string]json.RawMessage, key string, warnings *[]string) int64 {
	raw, ok := fields[key]
	if !ok {
		return 0
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		*warnings = append(*warnings, fmt.Sprintf("%s: %v", key, err))
		return 0
	}
	n, good := anyInt(value)
	if !good {
		*warnings = append(*warnings, fmt.Sprintf("%s: expected a number", key))
		return 0
	}
	return n
}

func decodeStringList(fields map[string]json.RawMessage, key string, warnings *[]string) []string {
	raw, ok := fields[key]
	if !ok {
		return nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		*warnings = append(*warnings, fmt.Sprintf("%s: expected a list", key))
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		var value any
		if err := json.Unmarshal(entry, &value); err != nil {
			continue
		}
		text, good := anyString(value)
		if !good || strings.TrimSpace(text) == "" {
			continue
		}
		out = append(out, strings.TrimSpace(text))
	}
	return out
}

// rawNode is the tolerant wire shape of one member row. Numeric and boolean
// fields use any so both JSON values and numeric strings decode; alternate key
// names cover the plugin's top-level /nodes list as well as cluster.nodes.
type rawNode struct {
	Name       string    `json:"name"`
	Node       string    `json:"node"`
	Status     string    `json:"status"`
	Online     any       `json:"online"`
	HAState    string    `json:"haState"`
	CPUCores   any       `json:"cpuCores"`
	MaxCPU     any       `json:"maxcpu"`
	MemUsed    any       `json:"memUsed"`
	Mem        any       `json:"mem"`
	MemTotal   any       `json:"memTotal"`
	MaxMem     any       `json:"maxmem"`
	PVEVersion string    `json:"pveVersion"`
	Level      string    `json:"level"`
	CPUUsage   any       `json:"cpuUsage"`
	LoadAvg    []float64 `json:"loadAvg"`
	Uptime     any       `json:"uptime"`
}

func decodeNodeList(fields map[string]json.RawMessage, key string, warnings *[]string) []nodeRow {
	raw, ok := fields[key]
	if !ok {
		return nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		*warnings = append(*warnings, fmt.Sprintf("%s: expected a list", key))
		return nil
	}
	out := make([]nodeRow, 0, len(entries))
	for i, entry := range entries {
		var cached rawNode
		if err := json.Unmarshal(entry, &cached); err != nil {
			*warnings = append(*warnings, fmt.Sprintf("%s[%d]: %v", key, i, err))
			continue
		}
		row, rowWarnings := cached.build()
		*warnings = append(*warnings, rowWarnings...)
		if row.Name == "" {
			*warnings = append(*warnings, fmt.Sprintf("%s[%d]: missing name, skipped", key, i))
			continue
		}
		out = append(out, row)
	}
	return out
}

func (r rawNode) build() (nodeRow, []string) {
	row := nodeRow{
		Name:       strings.TrimSpace(firstNonEmpty(r.Name, r.Node)),
		HAState:    strings.TrimSpace(r.HAState),
		PVEVersion: strings.TrimSpace(r.PVEVersion),
		Level:      strings.TrimSpace(r.Level),
		LoadAvg:    r.LoadAvg,
	}
	warnings := []string{}
	label := "node"
	if row.Name != "" {
		label = fmt.Sprintf("node %q", row.Name)
	}

	if r.Online != nil {
		if v, ok := anyBool(r.Online); ok {
			row.Online = v
		} else {
			warnings = append(warnings, label+": online is not a boolean")
		}
	} else if strings.EqualFold(strings.TrimSpace(r.Status), "online") {
		row.Online = true
	}

	row.CPUCores = int(numberValue(r.CPUCores, label, "cpuCores", &warnings))
	if row.CPUCores == 0 {
		row.CPUCores = int(numberValue(r.MaxCPU, label, "maxcpu", &warnings))
	}
	row.MemUsed = numberValue(r.MemUsed, label, "memUsed", &warnings)
	if row.MemUsed == 0 {
		row.MemUsed = numberValue(r.Mem, label, "mem", &warnings)
	}
	row.MemTotal = numberValue(r.MemTotal, label, "memTotal", &warnings)
	if row.MemTotal == 0 {
		row.MemTotal = numberValue(r.MaxMem, label, "maxmem", &warnings)
	}
	if v, ok := anyFloat(r.CPUUsage); ok {
		row.CPUUsage = v
	} else if r.CPUUsage != nil {
		warnings = append(warnings, label+": cpuUsage is not a number")
	}
	row.Uptime = numberValue(r.Uptime, label, "uptime", &warnings)

	return row, warnings
}

// rawGuest is the tolerant wire shape of one VM or container entry.
type rawGuest struct {
	VMID   any    `json:"vmid"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	Status string `json:"status"`
}

func decodeGuestList(fields map[string]json.RawMessage, key, defaultType string, warnings *[]string) []guestRow {
	raw, ok := fields[key]
	if !ok {
		return nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		*warnings = append(*warnings, fmt.Sprintf("%s: expected a list", key))
		return nil
	}
	out := make([]guestRow, 0, len(entries))
	for i, entry := range entries {
		var cached rawGuest
		if err := json.Unmarshal(entry, &cached); err != nil {
			*warnings = append(*warnings, fmt.Sprintf("%s[%d]: %v", key, i, err))
			continue
		}
		vmid, good := anyInt(cached.VMID)
		if !good {
			*warnings = append(*warnings, fmt.Sprintf("%s[%d]: vmid is not a number", key, i))
		}
		out = append(out, guestRow{
			VMID:   int(vmid),
			Name:   strings.TrimSpace(cached.Name),
			Type:   normalizeGuestType(cached.Type, defaultType),
			Status: strings.TrimSpace(cached.Status),
		})
	}
	return out
}

func normalizeGuestType(guestType, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(guestType)) {
	case "":
		return fallback
	case "vm", "qemu":
		return "qemu"
	case "container", "ct", "lxc":
		return "lxc"
	default:
		return strings.ToLower(strings.TrimSpace(guestType))
	}
}

func decodeSummary(fields map[string]json.RawMessage, warnings *[]string) summaryRow {
	out := summaryRow{}
	raw, ok := fields["summary"]
	if !ok {
		return out
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		*warnings = append(*warnings, fmt.Sprintf("summary: %v", err))
		return out
	}
	out.VMs = int(intField(obj, "vms", warnings))
	out.Containers = int(intField(obj, "containers", warnings))
	out.Running = int(intField(obj, "running", warnings))
	return out
}

func decodeCluster(fields map[string]json.RawMessage, warnings *[]string) clusterRow {
	out := emptyClusterRow()
	raw, ok := fields["cluster"]
	if !ok {
		return out
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		*warnings = append(*warnings, fmt.Sprintf("cluster: %v", err))
		return out
	}

	quorate, hasQuorate, quorateOK := boolField(obj, "quorate", warnings)
	known, hasKnown, knownOK := boolField(obj, "quorumKnown", warnings)
	if hasQuorate && quorateOK {
		out.Quorate = quorate
	}
	if hasKnown && knownOK {
		out.QuorumKnown = known
	} else if hasQuorate && quorateOK {
		// A payload that carries quorate but no quorumKnown predates the
		// explicit flag: a reported quorate value means quorum is known.
		out.QuorumKnown = true
	}

	out.Nodes = decodeNodeList(obj, "nodes", warnings)
	out.HAResources = decodeHAList(obj, warnings)
	out.Migrations = decodeMigrationList(obj, warnings)
	out.Warnings = decodeStringList(obj, "warnings", warnings)
	return out
}

func boolField(fields map[string]json.RawMessage, key string, warnings *[]string) (value, present, ok bool) {
	raw, exists := fields[key]
	if !exists {
		return false, false, true
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		*warnings = append(*warnings, fmt.Sprintf("%s: %v", key, err))
		return false, true, false
	}
	v, good := anyBool(decoded)
	if !good {
		*warnings = append(*warnings, fmt.Sprintf("%s: expected a boolean", key))
		return false, true, false
	}
	return v, true, true
}

// rawHA is the tolerant wire shape of one HA resource.
type rawHA struct {
	ID         string `json:"id"`
	SID        string `json:"sid"`
	Type       string `json:"type"`
	State      string `json:"state"`
	ActiveNode string `json:"activeNode"`
	StatusText string `json:"statusText"`
	Status     string `json:"status"`
	Error      any    `json:"error"`
}

func decodeHAList(fields map[string]json.RawMessage, warnings *[]string) []haRow {
	raw, ok := fields["haResources"]
	if !ok {
		return nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		*warnings = append(*warnings, "haResources: expected a list")
		return nil
	}
	out := make([]haRow, 0, len(entries))
	for i, entry := range entries {
		var cached rawHA
		if err := json.Unmarshal(entry, &cached); err != nil {
			*warnings = append(*warnings, fmt.Sprintf("haResources[%d]: %v", i, err))
			continue
		}
		row := haRow{
			ID:         firstNonEmpty(cached.ID, cached.SID),
			Type:       strings.TrimSpace(cached.Type),
			State:      strings.TrimSpace(cached.State),
			ActiveNode: strings.TrimSpace(cached.ActiveNode),
			StatusText: firstNonEmpty(cached.StatusText, cached.Status),
		}
		if row.ID == "" {
			*warnings = append(*warnings, fmt.Sprintf("haResources[%d]: missing id, skipped", i))
			continue
		}
		if cached.Error != nil {
			if v, good := anyBool(cached.Error); good {
				row.Error = v
			} else {
				*warnings = append(*warnings, fmt.Sprintf("haResources[%d]: error is not a boolean", i))
			}
		}
		out = append(out, row)
	}
	return out
}

// rawMigration is the tolerant wire shape of one migration task.
type rawMigration struct {
	TaskID     string `json:"taskId"`
	UPID       string `json:"upid"`
	Type       string `json:"type"`
	VMID       any    `json:"vmid"`
	VMName     string `json:"vmName"`
	SourceNode string `json:"sourceNode"`
	TargetNode string `json:"targetNode"`
	Running    any    `json:"running"`
	Failed     any    `json:"failed"`
	OK         any    `json:"ok"`
	StartTime  any    `json:"startTime"`
	EndTime    any    `json:"endTime"`
	Status     string `json:"status"`
}

func decodeMigrationList(fields map[string]json.RawMessage, warnings *[]string) []migrationRow {
	raw, ok := fields["migrations"]
	if !ok {
		return nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		*warnings = append(*warnings, "migrations: expected a list")
		return nil
	}
	out := make([]migrationRow, 0, len(entries))
	for i, entry := range entries {
		var cached rawMigration
		if err := json.Unmarshal(entry, &cached); err != nil {
			*warnings = append(*warnings, fmt.Sprintf("migrations[%d]: %v", i, err))
			continue
		}
		row := migrationRow{
			TaskID:     firstNonEmpty(cached.TaskID, cached.UPID),
			Type:       strings.ToLower(strings.TrimSpace(cached.Type)),
			VMName:     strings.TrimSpace(cached.VMName),
			SourceNode: strings.TrimSpace(cached.SourceNode),
			TargetNode: strings.TrimSpace(cached.TargetNode),
		}
		if row.TaskID == "" {
			*warnings = append(*warnings, fmt.Sprintf("migrations[%d]: missing taskId, skipped", i))
			continue
		}
		if v, good := anyInt(cached.VMID); good {
			row.VMID = int(v)
		} else {
			*warnings = append(*warnings, fmt.Sprintf("migrations[%d]: vmid is not a number", i))
		}

		hasRunning := cached.Running != nil
		hasFailed := cached.Failed != nil
		hasOK := cached.OK != nil
		if hasRunning {
			row.Running, _ = anyBool(cached.Running)
		}
		if hasFailed {
			row.Failed, _ = anyBool(cached.Failed)
		}
		if hasOK {
			row.OK, _ = anyBool(cached.OK)
		}
		if !hasRunning && !hasFailed && !hasOK {
			endTime, _ := anyInt(cached.EndTime)
			status := strings.TrimSpace(cached.Status)
			switch {
			case endTime > 0 || (status != "" && !strings.EqualFold(status, "running")):
				if strings.EqualFold(status, "OK") {
					row.OK = true
				} else {
					row.Failed = true
				}
			default:
				row.Running = true
			}
		}

		if v, good := anyInt(cached.StartTime); good {
			row.StartTime = v
		}
		if row.StartTime == 0 {
			row.StartTime = upidStartTime(row.TaskID)
		}
		out = append(out, row)
	}
	return out
}

// upidStartTime extracts the start time (hex field 5) from a PVE UPID such as
// "UPID:pve1:00001234:0000ABCD:65F12345:qmigrate:100:root@pam:".
func upidStartTime(upid string) int64 {
	parts := strings.Split(upid, ":")
	if len(parts) < 5 || !strings.EqualFold(parts[0], "UPID") {
		return 0
	}
	value, err := strconv.ParseInt(parts[4], 16, 64)
	if err != nil {
		return 0
	}
	return value
}

// anyInt converts a decoded JSON value to an integer. Absent (nil) is 0, and a
// bool is accepted as 0/1 so PVE's mixed encoding never fails a row.
func anyInt(v any) (int64, bool) {
	switch value := v.(type) {
	case nil:
		return 0, true
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return 0, false
		}
		return int64(value), true
	case json.Number:
		n, err := value.Int64()
		if err != nil {
			f, ferr := value.Float64()
			if ferr != nil {
				return 0, false
			}
			return int64(f), true
		}
		return n, true
	case string:
		text := strings.TrimSpace(value)
		if text == "" {
			return 0, true
		}
		n, err := strconv.ParseFloat(text, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return 0, false
		}
		return int64(n), true
	case bool:
		if value {
			return 1, true
		}
		return 0, true
	default:
		return 0, false
	}
}

// anyFloat converts a decoded JSON value to a float64.
func anyFloat(v any) (float64, bool) {
	switch value := v.(type) {
	case nil:
		return 0, true
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return 0, false
		}
		return value, true
	case string:
		text := strings.TrimSpace(value)
		if text == "" {
			return 0, true
		}
		f, err := strconv.ParseFloat(text, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	case bool:
		if value {
			return 1, true
		}
		return 0, true
	default:
		return 0, false
	}
}

// anyBool converts a decoded JSON value to a boolean. PVE mixes booleans,
// 0/1 numbers and "online"/"true" strings depending on the endpoint.
func anyBool(v any) (bool, bool) {
	switch value := v.(type) {
	case nil:
		return false, true
	case bool:
		return value, true
	case float64:
		return value != 0, true
	case string:
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "", "false", "0", "no", "off", "offline":
			return false, true
		case "true", "1", "yes", "on", "online":
			return true, true
		default:
			return false, false
		}
	default:
		return false, false
	}
}

// anyString converts a decoded JSON scalar to its text form.
func anyString(v any) (string, bool) {
	switch value := v.(type) {
	case nil:
		return "", true
	case string:
		return value, true
	case float64:
		return strconv.FormatFloat(value, 'f', -1, 64), true
	case bool:
		return strconv.FormatBool(value), true
	default:
		return "", false
	}
}

func numberValue(v any, label, field string, warnings *[]string) int64 {
	if v == nil {
		return 0
	}
	n, ok := anyInt(v)
	if !ok {
		*warnings = append(*warnings, fmt.Sprintf("%s: %s is not a number", label, field))
		return 0
	}
	return n
}

// ---------------------------------------------------------------------------
// merging
// ---------------------------------------------------------------------------

// stamp orders the cached sections that contributed to one merged value:
// newest updated_at first, then host id so equal timestamps stay deterministic.
type stamp struct {
	at   int64
	host string
}

func (s stamp) newerThan(other stamp) bool {
	if s.at != other.at {
		return s.at > other.at
	}
	return s.host > other.host
}

type nodeMerge struct {
	row   nodeRow
	stamp stamp
}

type guestMerge struct {
	row   guestRow
	stamp stamp
}

type haMerge struct {
	row   haRow
	stamp stamp
}

type migrationMerge struct {
	row   migrationRow
	stamp stamp
}

// clusterAcc accumulates everything several ATC hosts report about one PVE
// endpoint before it is flattened into a Cluster.
type clusterAcc struct {
	endpoint  string
	hostIDs   map[string]struct{}
	hostnames map[string]struct{}

	version      string
	versionStamp stamp
	release      string
	releaseStamp stamp

	quorate     bool
	quorumKnown bool
	quorumStamp stamp

	nodes             map[string]nodeMerge
	guests            map[string]guestMerge
	summaryVMs        int
	summaryContainers int
	summaryRunning    int
	ha                map[string]haMerge
	migrations        map[string]migrationMerge
	warnings          []string
}

func newClusterAcc(endpoint string) *clusterAcc {
	return &clusterAcc{
		endpoint:   endpoint,
		hostIDs:    map[string]struct{}{},
		hostnames:  map[string]struct{}{},
		nodes:      map[string]nodeMerge{},
		guests:     map[string]guestMerge{},
		ha:         map[string]haMerge{},
		migrations: map[string]migrationMerge{},
	}
}

// mergeHost folds one host's cached section into the cluster.
func (acc *clusterAcc) mergeHost(hostID, hostname string, updatedAt int64, state sectionState, decodeWarnings []string) {
	st := stamp{at: updatedAt, host: hostID}
	acc.hostIDs[hostID] = struct{}{}
	acc.hostnames[hostname] = struct{}{}

	if state.Version != "" && st.newerThan(acc.versionStamp) {
		acc.version, acc.versionStamp = state.Version, st
	}
	if state.Release != "" && st.newerThan(acc.releaseStamp) {
		acc.release, acc.releaseStamp = state.Release, st
	}

	// Quorum comes from the most recently updated section that actually knows
	// it. This was chosen over "true wins": a stale "quorate" from an older
	// read must not mask a real quorum loss reported by a newer one.
	if state.Cluster.QuorumKnown && st.newerThan(acc.quorumStamp) {
		acc.quorumKnown = true
		acc.quorate = state.Cluster.Quorate
		acc.quorumStamp = st
	}

	// cluster.nodes carries the merged /cluster/status + node status view; the
	// top-level nodes list is the plugin's raw /nodes rows and is used only as a
	// fallback when the cluster overview is absent.
	nodeRows := state.Cluster.Nodes
	if len(nodeRows) == 0 {
		nodeRows = state.Nodes
	}
	for _, row := range nodeRows {
		acc.mergeNode(row, st)
	}

	for _, guest := range state.VMs {
		acc.mergeGuest(guest, st)
	}
	for _, guest := range state.Containers {
		acc.mergeGuest(guest, st)
	}

	// The plugin summary is scoped to the PVE node one ATC host represents, so
	// it is only a fallback for guest counts when no guest entries exist. Max
	// (not sum) avoids double counting when two ATC hosts watch the same node.
	if state.Summary.VMs > acc.summaryVMs {
		acc.summaryVMs = state.Summary.VMs
	}
	if state.Summary.Containers > acc.summaryContainers {
		acc.summaryContainers = state.Summary.Containers
	}
	if state.Summary.Running > acc.summaryRunning {
		acc.summaryRunning = state.Summary.Running
	}

	for _, resource := range state.Cluster.HAResources {
		acc.mergeHA(resource, st)
	}
	for _, migration := range state.Cluster.Migrations {
		acc.mergeMigration(migration, st)
	}

	for _, warning := range decodeWarnings {
		acc.warn(hostname, warning)
	}
	for _, warning := range state.Cluster.Warnings {
		acc.warn(hostname, warning)
	}
	for _, readError := range state.Errors {
		acc.warn(hostname, readError)
	}
}

func (acc *clusterAcc) warn(hostname, warning string) {
	if msg := withHost(hostname, warning); msg != "" {
		acc.warnings = append(acc.warnings, msg)
	}
}

// mergeNode merges one member row: the richer row wins (more non-zero fields,
// then online state, then the newer section) and the loser only fills fields
// the winner does not have.
func (acc *clusterAcc) mergeNode(row nodeRow, st stamp) {
	existing, ok := acc.nodes[row.Name]
	if !ok {
		acc.nodes[row.Name] = nodeMerge{row: row, stamp: st}
		return
	}

	base, other := existing.row, row
	baseStamp := existing.stamp
	if nodeBetter(row, existing.row) || (!nodeBetter(existing.row, row) && st.newerThan(existing.stamp)) {
		base, other = row, existing.row
		baseStamp = st
	}

	merged := base
	merged.Online = base.Online || other.Online
	if merged.HAState == "" {
		merged.HAState = other.HAState
	}
	if merged.CPUCores == 0 {
		merged.CPUCores = other.CPUCores
	}
	if merged.MemUsed == 0 {
		merged.MemUsed = other.MemUsed
	}
	if merged.MemTotal == 0 {
		merged.MemTotal = other.MemTotal
	}
	if merged.PVEVersion == "" {
		merged.PVEVersion = other.PVEVersion
	}
	if merged.CPUUsage == 0 {
		merged.CPUUsage = other.CPUUsage
	}
	if len(merged.LoadAvg) == 0 {
		merged.LoadAvg = other.LoadAvg
	}
	if merged.Uptime == 0 {
		merged.Uptime = other.Uptime
	}
	acc.nodes[row.Name] = nodeMerge{row: merged, stamp: baseStamp}
}

// nodeBetter reports whether a is a strictly richer member row than b.
func nodeBetter(a, b nodeRow) bool {
	as, bs := nodeScore(a), nodeScore(b)
	if as != bs {
		return as > bs
	}
	return a.Online && !b.Online
}

// nodeScore counts the meaningful non-zero fields of a member row.
func nodeScore(n nodeRow) int {
	score := 0
	if n.Online {
		score++
	}
	if n.HAState != "" {
		score++
	}
	if n.CPUCores > 0 {
		score++
	}
	if n.MemUsed > 0 {
		score++
	}
	if n.MemTotal > 0 {
		score++
	}
	if n.PVEVersion != "" {
		score++
	}
	if n.Level != "" {
		score++
	}
	if n.CPUUsage > 0 {
		score++
	}
	if len(n.LoadAvg) > 0 {
		score++
	}
	if n.Uptime > 0 {
		score++
	}
	return score
}

func guestKey(g guestRow) string {
	if g.VMID > 0 {
		return g.Type + ":" + strconv.Itoa(g.VMID)
	}
	if g.Name != "" {
		return g.Type + ":name:" + g.Name
	}
	return ""
}

// mergeGuest dedupes guests by type+vmid: several hosts watching the same PVE
// cluster must not inflate the guest counts.
func (acc *clusterAcc) mergeGuest(guest guestRow, st stamp) {
	key := guestKey(guest)
	if key == "" {
		return
	}
	existing, ok := acc.guests[key]
	if !ok {
		acc.guests[key] = guestMerge{row: guest, stamp: st}
		return
	}
	if st.newerThan(existing.stamp) {
		if guest.Name == "" {
			guest.Name = existing.row.Name
		}
		acc.guests[key] = guestMerge{row: guest, stamp: st}
		return
	}
	if existing.row.Name == "" {
		existing.row.Name = guest.Name
		acc.guests[key] = existing
	}
}

// mergeHA merges one HA resource by id: the newer section wins, the older one
// fills empty fields and an error reported by either section is kept.
func (acc *clusterAcc) mergeHA(resource haRow, st stamp) {
	existing, ok := acc.ha[resource.ID]
	if !ok {
		acc.ha[resource.ID] = haMerge{row: resource, stamp: st}
		return
	}

	base, other := existing.row, resource
	baseStamp := existing.stamp
	if st.newerThan(existing.stamp) {
		base, other = resource, existing.row
		baseStamp = st
	}

	merged := base
	if merged.Type == "" {
		merged.Type = other.Type
	}
	if merged.State == "" {
		merged.State = other.State
	}
	if merged.ActiveNode == "" {
		merged.ActiveNode = other.ActiveNode
	}
	if merged.StatusText == "" {
		merged.StatusText = other.StatusText
	}
	merged.Error = base.Error || other.Error
	acc.ha[resource.ID] = haMerge{row: merged, stamp: baseStamp}
}

// mergeMigration merges one migration task by taskId: the newer section wins
// and the older one fills the fields the winner does not have.
func (acc *clusterAcc) mergeMigration(migration migrationRow, st stamp) {
	existing, ok := acc.migrations[migration.TaskID]
	if !ok {
		acc.migrations[migration.TaskID] = migrationMerge{row: migration, stamp: st}
		return
	}

	base, other := existing.row, migration
	baseStamp := existing.stamp
	if st.newerThan(existing.stamp) {
		base, other = migration, existing.row
		baseStamp = st
	}

	merged := base
	if merged.Type == "" {
		merged.Type = other.Type
	}
	if merged.VMID == 0 {
		merged.VMID = other.VMID
	}
	if merged.VMName == "" {
		merged.VMName = other.VMName
	}
	if merged.SourceNode == "" {
		merged.SourceNode = other.SourceNode
	}
	if merged.TargetNode == "" {
		merged.TargetNode = other.TargetNode
	}
	if merged.StartTime == 0 {
		merged.StartTime = other.StartTime
	}
	acc.migrations[migration.TaskID] = migrationMerge{row: merged, stamp: baseStamp}
}

// ---------------------------------------------------------------------------
// flattening
// ---------------------------------------------------------------------------

// toCluster flattens one accumulator applying the caps. It returns how many HA
// resources and migrations it kept so the caller can shrink the global budget.
func (acc *clusterAcc) toCluster(haBudget, migrationBudget int) (Cluster, int, int) {
	out := Cluster{
		Endpoint:    acc.endpoint,
		Version:     acc.version,
		Release:     acc.release,
		HostIDs:     sortedKeys(acc.hostIDs),
		Hostnames:   sortedKeys(acc.hostnames),
		Quorate:     acc.quorate,
		QuorumKnown: acc.quorumKnown,
		Nodes:       []Node{},
		HAResources: []HAResource{},
		Migrations:  []Migration{},
		Warnings:    append([]string{}, acc.warnings...),
	}

	for _, name := range sortedKeys(acc.nodes) {
		row := acc.nodes[name].row
		out.Nodes = append(out.Nodes, Node{
			Name:       name,
			Online:     row.Online,
			Level:      nodeLevel(row),
			HAState:    row.HAState,
			CPUCores:   row.CPUCores,
			MemUsed:    row.MemUsed,
			MemTotal:   row.MemTotal,
			PVEVersion: row.PVEVersion,
		})
	}
	if len(out.Nodes) > maxNodesPerCluster {
		omitted := len(out.Nodes) - maxNodesPerCluster
		out.Nodes = out.Nodes[:maxNodesPerCluster]
		out.Warnings = append(out.Warnings, fmt.Sprintf("node limit reached (%d): %d node(s) omitted", maxNodesPerCluster, omitted))
	}

	out.Guests = acc.guestCounts()

	haIDs := sortedKeys(acc.ha)
	keptHA := min(len(haIDs), max(haBudget, 0))
	if keptHA < len(haIDs) {
		out.Warnings = append(out.Warnings, fmt.Sprintf("HA resource limit reached (%d): %d resource(s) omitted", maxHAResources, len(haIDs)-keptHA))
	}
	for _, id := range haIDs[:keptHA] {
		row := acc.ha[id].row
		out.HAResources = append(out.HAResources, HAResource{
			ID:         row.ID,
			Type:       row.Type,
			State:      row.State,
			ActiveNode: row.ActiveNode,
			StatusText: row.StatusText,
			Error:      row.Error || isHAErrorState(row.State, row.StatusText),
		})
	}

	migrations := make([]migrationMerge, 0, len(acc.migrations))
	for _, migration := range acc.migrations {
		migrations = append(migrations, migration)
	}
	// Newest first with the task id as a stable tiebreak.
	sort.SliceStable(migrations, func(i, j int) bool {
		if migrations[i].row.StartTime != migrations[j].row.StartTime {
			return migrations[i].row.StartTime > migrations[j].row.StartTime
		}
		return migrations[i].row.TaskID < migrations[j].row.TaskID
	})
	keptMigrations := min(len(migrations), max(migrationBudget, 0))
	if keptMigrations < len(migrations) {
		out.Warnings = append(out.Warnings, fmt.Sprintf("migration limit reached (%d): %d migration(s) omitted", maxMigrations, len(migrations)-keptMigrations))
	}
	for _, migration := range migrations[:keptMigrations] {
		row := migration.row
		out.Migrations = append(out.Migrations, Migration{
			TaskID:     row.TaskID,
			Type:       row.Type,
			VMID:       row.VMID,
			VMName:     row.VMName,
			SourceNode: row.SourceNode,
			TargetNode: row.TargetNode,
			Running:    row.Running,
			Failed:     row.Failed,
			OK:         row.OK,
		})
	}

	out.Warnings = cleanList(out.Warnings)
	return out, keptHA, keptMigrations
}

// guestCounts counts merged guests and falls back to the plugin summary only
// when no guest entries were cached at all.
func (acc *clusterAcc) guestCounts() Guests {
	out := Guests{}
	for _, guest := range acc.guests {
		if guest.row.Type == "lxc" {
			out.Containers++
		} else {
			out.VMs++
		}
		if strings.EqualFold(guest.row.Status, "running") {
			out.Running++
		}
	}
	if len(acc.guests) == 0 {
		out = Guests{VMs: acc.summaryVMs, Containers: acc.summaryContainers, Running: acc.summaryRunning}
	}
	return out
}

// nodeLevel classifies a member:
// offline when PVE says it is not online, error when HA reports a failure
// state, warning when memory or CPU is at/above 90% or load exceeds the cores,
// otherwise ok. A cached level is preserved when it is more severe than the
// locally computed one (a reported HA error must not disappear), except that a
// cached offline level is dropped once any host reports the member online.
func nodeLevel(n nodeRow) string {
	computed := computedNodeLevel(n)
	cached := strings.ToLower(strings.TrimSpace(n.Level))
	if cached == "" {
		return computed
	}
	if cached == levelOffline && n.Online {
		return computed
	}
	if levelSeverity(cached) > levelSeverity(computed) {
		return cached
	}
	return computed
}

func computedNodeLevel(n nodeRow) string {
	if !n.Online {
		return levelOffline
	}
	if isHAErrorState(n.HAState, "") {
		return levelError
	}
	if n.MemTotal > 0 && float64(n.MemUsed)/float64(n.MemTotal) >= 0.9 {
		return levelWarning
	}
	if n.CPUUsage >= 0.9 {
		return levelWarning
	}
	if n.CPUCores > 0 && len(n.LoadAvg) > 0 && n.LoadAvg[0] > float64(n.CPUCores) {
		return levelWarning
	}
	return levelOK
}

func levelSeverity(level string) int {
	switch level {
	case levelError:
		return 3
	case levelOffline:
		return 4
	case levelWarning:
		return 2
	default:
		return 1
	}
}

// isHAErrorState reports whether an HA state or status text describes a
// failure. PVE CRM states are started/stopped/disabled/ignored/queued/migrate/
// recovery/error/fence.
func isHAErrorState(state, status string) bool {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "error", "fence", "failed", "failure":
		return true
	}
	text := strings.ToLower(status)
	return strings.Contains(text, "error") || strings.Contains(text, "failed") || strings.Contains(text, "fence")
}

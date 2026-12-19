// Package neighbors is the compile-time `network/neighbors` plugin: it reads
// the ARP/NDP neighbor table with `ip -j neigh show` and, when `lldpctl` is
// installed, the LLDP neighbor inventory with `lldpctl -f json`.
//
// Read policy: every command runs through the generic plugin.Runner (SSH or
// the opt-in connection/agent transport) as a fixed constant string with a
// 10 second context timeout. Nothing is mutated, no host input is ever
// interpolated into a command, and a missing, failing or malformed source
// becomes a warning instead of an error. This increment is READ-ONLY: no
// action is declared.
package neighbors

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// PluginID is the canonical identifier of the neighbor discovery plugin.
const PluginID = "network/neighbors"

const (
	// source describes where the inventory comes from.
	source = "ip neigh + optional lldpctl"

	// neighborsCommand is the required ARP/NDP table read. Both address
	// families are included by iproute2's default output.
	neighborsCommand = "ip -j neigh show"
	// lldpProbeCommand and lldpCommand are the optional LLDP reads.
	lldpProbeCommand = "command -v lldpctl"
	lldpCommand      = "lldpctl -f json"

	// commandTimeout bounds each individual command. The caller's context
	// still wins when it expires sooner.
	commandTimeout = 10 * time.Second

	// Row caps keep one busy host from flooding the cache and the graph.
	maxNeighborRows = 2000
	maxLLDPRows     = 500

	// placeholderMAC is what iproute2 prints when no hardware address is
	// known; it identifies nothing and is dropped.
	placeholderMAC = "00:00:00:00:00:00"
)

// Neighbor is one ARP/NDP row.
type Neighbor struct {
	IP     string `json:"ip"`
	MAC    string `json:"mac"`
	Dev    string `json:"dev,omitempty"`
	Family string `json:"family,omitempty"`
	State  string `json:"state,omitempty"`
}

// LLDPNeighbor is one LLDP remote neighbor, reduced to the fields that can
// identify a peer host.
type LLDPNeighbor struct {
	LocalPort  string   `json:"localPort,omitempty"`
	SystemName string   `json:"systemName,omitempty"`
	ChassisID  string   `json:"chassisId,omitempty"`
	PortID     string   `json:"portId,omitempty"`
	MgmtIPs    []string `json:"mgmtIps,omitempty"`
}

// Inventory is the JSON-serializable payload returned by Read. Neighbors is
// declared first because the generic frontend view renders the first array
// property of a reader payload as a table.
type Inventory struct {
	Neighbors   []Neighbor     `json:"neighbors"`
	LLDP        []LLDPNeighbor `json:"lldp"`
	Source      string         `json:"source"`
	CollectedAt string         `json:"collectedAt"`
	ReadOnly    bool           `json:"readOnly"`
	Warnings    []string       `json:"warnings,omitempty"`
}

var (
	_ plugin.Plugin               = (*Plugin)(nil)
	_ plugin.Reader               = (*Plugin)(nil)
	_ newapi.DataCollectionPlugin = (*Plugin)(nil)
)

func init() {
	_ = plugin.Register(New())
}

// Plugin implements read-only neighbor discovery.
type Plugin struct{}

// New returns a new neighbors plugin.
func New() *Plugin { return &Plugin{} }

// Meta returns metadata for the neighbor discovery plugin.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindNetwork,
		Name:        "neighbors",
		Label:       "Network Neighbors",
		Icon:        "lan",
		Order:       15,
		Description: "ARP/NDP and LLDP neighbors seen by the host, used to link topology hosts that actually see each other",
	}
}

// Compatible reports whether the host OS can expose a neighbor table. Windows
// and dedicated router/switch hosts use other transports, so they are
// excluded; Probe decides real availability on everything else.
func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	return h.OSFamily != "windows" && h.OSFamily != "router_switch"
}

// Requirements lists the host packages that provide `ip`. LLDP is optional
// (lldpctl comes from lldpd) and is never a requirement. No Galaxy collection
// is needed: this plugin declares no mutation action.
func (p *Plugin) Requirements() plugin.Requirements {
	return plugin.Requirements{
		HostPackages: map[string][]string{
			"dnf": {"iproute"},
			"apt": {"iproute2"},
			"apk": {"iproute2"},
		},
	}
}

// CollectionSchedule returns the standard network-kind polling cadence.
func (p *Plugin) CollectionSchedule() newapi.CollectionSchedule {
	return newapi.DefaultScheduleForKind(p.Meta().Kind)
}

// CollectionSchema documents the payload emitted by Read. RootKey is the
// hostcache section name the topology API reads.
func (p *Plugin) CollectionSchema() newapi.CollectionSchema {
	return newapi.CollectionSchema{
		Version:     "v1",
		RootKey:     "neighbors",
		Description: "ARP/NDP neighbor rows plus optional LLDP remote neighbors",
	}
}

// Probe checks that iproute2 is present with one fixed command lookup. It
// never returns an error and never panics; the caller's context bounds the
// round trip.
func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	if r == nil {
		return plugin.Detection{Detected: false, Status: "OFFLINE", Error: "runner is nil"}, nil
	}
	out, err := runCommand(ctx, r, "command -v ip")
	if err != nil || strings.TrimSpace(out) == "" {
		return plugin.Detection{
			Detected: false,
			Status:   "UNAVAILABLE",
			Error:    "ip command not found",
		}, nil
	}
	return plugin.Detection{
		Detected: true,
		Status:   "ONLINE",
		Details:  "iproute2 neighbor table available",
	}, nil
}

// runCommand bounds one runner invocation with commandTimeout. The derived
// context keeps the caller's deadline when it is sooner and is always
// cancelled before returning.
func runCommand(ctx context.Context, r plugin.Runner, command string) (string, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	return r.RunCommand(cmdCtx, command)
}

// Read collects one read-only neighbor snapshot. The ARP/NDP table is
// required; LLDP is optional. A missing tool or malformed JSON is recorded in
// Warnings and the other section is still parsed. Read returns an error only
// for a nil runner: an unreachable or incomplete host yields the honest
// payload with empty lists and the real error text.
func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	if r == nil {
		return nil, fmt.Errorf("runner is nil")
	}

	inv := Inventory{
		Neighbors:   make([]Neighbor, 0, 8),
		LLDP:        make([]LLDPNeighbor, 0, 4),
		Source:      source,
		CollectedAt: time.Now().UTC().Format(time.RFC3339),
		ReadOnly:    true,
	}

	// Required: ARP/NDP table.
	out, err := runCommand(ctx, r, neighborsCommand)
	if strings.TrimSpace(out) == "" && err != nil {
		inv.Warnings = append(inv.Warnings, "ip neigh: "+err.Error())
	} else if rows, truncated, perr := parseNeighbors(out); perr != nil {
		inv.Warnings = append(inv.Warnings, "ip neigh: "+describeFailure(err, perr))
	} else {
		inv.Neighbors = rows
		if truncated {
			inv.Warnings = append(inv.Warnings, fmt.Sprintf("ip neigh: neighbor rows truncated at %d", maxNeighborRows))
		}
	}

	// Optional: LLDP. An absent lldpctl is only a warning.
	probeOut, probeErr := runCommand(ctx, r, lldpProbeCommand)
	if probeErr != nil && strings.TrimSpace(probeOut) == "" {
		inv.Warnings = append(inv.Warnings, "lldpctl probe: "+probeErr.Error())
		return inv, nil
	}
	if strings.TrimSpace(probeOut) == "" {
		inv.Warnings = append(inv.Warnings, "lldpctl not installed: LLDP neighbors skipped")
		return inv, nil
	}

	lldpOut, lldpErr := runCommand(ctx, r, lldpCommand)
	if strings.TrimSpace(lldpOut) == "" && lldpErr != nil {
		inv.Warnings = append(inv.Warnings, "lldpctl: "+lldpErr.Error())
	} else if rows, truncated, perr := parseLLDP(lldpOut); perr != nil {
		inv.Warnings = append(inv.Warnings, "lldpctl: "+describeFailure(lldpErr, perr))
	} else {
		inv.LLDP = rows
		if truncated {
			inv.Warnings = append(inv.Warnings, fmt.Sprintf("lldpctl: LLDP rows truncated at %d", maxLLDPRows))
		}
	}
	return inv, nil
}

// describeFailure prefers the parser's error (malformed JSON) and falls back
// to the command error or a generic empty-output message.
func describeFailure(cmdErr, parseErr error) string {
	if parseErr != nil {
		return parseErr.Error()
	}
	if cmdErr != nil {
		return cmdErr.Error()
	}
	return "no output"
}

// neighRow is the tolerant shape of one `ip -j neigh` entry. State is a raw
// value because iproute2 emits a string on some versions and an array on
// others.
type neighRow struct {
	Dst    string `json:"dst"`
	Dev    string `json:"dev"`
	LLAddr string `json:"lladdr"`
	Family string `json:"family"`
	State  any    `json:"state"`
}

// parseNeighbors decodes `ip -j neigh show` rows and keeps only entries that
// identify a peer: a destination address and a real link-layer address.
// Placeholder or missing MACs are dropped. The result is deduplicated, sorted
// and capped.
func parseNeighbors(raw string) ([]Neighbor, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, false, nil
	}
	var rows []neighRow
	if err := json.Unmarshal([]byte(trimmed), &rows); err != nil {
		return nil, false, err
	}

	out := make([]Neighbor, 0, len(rows))
	for _, row := range rows {
		ip := strings.TrimSpace(row.Dst)
		mac := strings.ToLower(strings.TrimSpace(row.LLAddr))
		if ip == "" || mac == "" || mac == placeholderMAC {
			continue
		}
		family := strings.TrimSpace(row.Family)
		if family == "" {
			family = familyOf(ip)
		}
		out = append(out, Neighbor{
			IP:     ip,
			MAC:    mac,
			Dev:    strings.TrimSpace(row.Dev),
			Family: family,
			State:  normalizeState(row.State),
		})
	}
	neighbors, truncated := dedupeSortNeighbors(out)
	return neighbors, truncated, nil
}

// familyOf derives inet/inet6 from an address when iproute2 omitted it. An
// unparsable value yields "" rather than a guess.
func familyOf(raw string) string {
	s := strings.TrimSpace(raw)
	if i := strings.IndexByte(s, '%'); i >= 0 { // IPv6 zone
		s = s[:i]
	}
	parsed := net.ParseIP(s)
	if parsed == nil {
		return ""
	}
	if parsed.To4() != nil {
		return "inet"
	}
	return "inet6"
}

// normalizeState flattens iproute2's state (string or array) into one
// lowercase comma-separated value.
func normalizeState(value any) string {
	switch v := value.(type) {
	case string:
		return strings.ToLower(strings.TrimSpace(v))
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				if s = strings.ToLower(strings.TrimSpace(s)); s != "" {
					parts = append(parts, s)
				}
			}
		}
		return strings.Join(parts, ",")
	default:
		return ""
	}
}

// dedupeSortNeighbors collapses identical rows, sorts by family, address,
// MAC and device, then applies the row cap.
func dedupeSortNeighbors(rows []Neighbor) ([]Neighbor, bool) {
	seen := make(map[string]bool, len(rows))
	out := make([]Neighbor, 0, len(rows))
	for _, row := range rows {
		key := row.Family + "\x00" + row.IP + "\x00" + row.MAC + "\x00" + row.Dev + "\x00" + row.State
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Family != b.Family {
			return a.Family < b.Family
		}
		if a.IP != b.IP {
			return a.IP < b.IP
		}
		if a.MAC != b.MAC {
			return a.MAC < b.MAC
		}
		if a.Dev != b.Dev {
			return a.Dev < b.Dev
		}
		return a.State < b.State
	})
	if len(out) > maxNeighborRows {
		return out[:maxNeighborRows], true
	}
	return out, false
}

// parseLLDP decodes `lldpctl -f json` tolerantly. The known shape nests rows
// under lldp.interface.<local port>, but the walker accepts an object or an
// array at each level and ignores anything it does not recognize, so an
// unexpected lldpd version yields no rows instead of a panic.
func parseLLDP(raw string) ([]LLDPNeighbor, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, false, nil
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(trimmed), &root); err != nil {
		return nil, false, err
	}

	lldp, _ := root["lldp"].(map[string]any)
	interfaces, _ := lldp["interface"].(map[string]any)

	out := make([]LLDPNeighbor, 0, len(interfaces))
	for _, port := range sortedKeys(interfaces) {
		for _, entry := range objectList(interfaces[port]) {
			row := extractLLDP(port, entry)
			if row.SystemName == "" && row.ChassisID == "" && row.PortID == "" && len(row.MgmtIPs) == 0 {
				continue // only a local port, no remote identity
			}
			out = append(out, row)
		}
	}
	neighbors, truncated := dedupeSortLLDP(out)
	return neighbors, truncated, nil
}

// extractLLDP pulls the five identifying fields out of one remote entry.
func extractLLDP(localPort string, entry map[string]any) LLDPNeighbor {
	row := LLDPNeighbor{LocalPort: strings.TrimSpace(localPort)}

	for _, chassis := range candidateObjects(entry["chassis"]) {
		if row.ChassisID == "" {
			row.ChassisID = objectValue(chassis, "id")
		}
		if row.SystemName == "" {
			row.SystemName = firstText(objectValue(chassis, "name"), objectValue(chassis, "sysname"))
		}
	}
	for _, port := range candidateObjects(entry["port"]) {
		if row.PortID == "" {
			row.PortID = objectValue(port, "id")
		}
	}
	row.MgmtIPs = stringValues(entry["mgmt-ip"], entry["mgmt_ip"], entry["mgmtIps"])
	return row
}

// candidateObjects returns v itself when it is an object plus every nested
// object value, in sorted key order. This covers both
// {"id":{"value":...}} and {"switch1":{"id":{"value":...}}} chassis shapes.
func candidateObjects(v any) []map[string]any {
	objects := objectList(v)
	if len(objects) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(objects)+1)
	for _, obj := range objects {
		out = append(out, obj)
		for _, key := range sortedKeys(obj) {
			if nested, ok := obj[key].(map[string]any); ok {
				out = append(out, nested)
			}
		}
	}
	return out
}

// objectList normalizes an object-or-array JSON value into a list of objects,
// dropping anything else.
func objectList(v any) []map[string]any {
	switch value := v.(type) {
	case map[string]any:
		return []map[string]any{value}
	case []any:
		out := make([]map[string]any, 0, len(value))
		for _, item := range value {
			if obj, ok := item.(map[string]any); ok {
				out = append(out, obj)
			}
		}
		return out
	default:
		return nil
	}
}

// objectValue reads key from obj, accepting either a plain string or the
// lldpd {"type":...,"value":...} wrapper.
func objectValue(obj map[string]any, key string) string {
	switch value := obj[key].(type) {
	case string:
		return strings.TrimSpace(value)
	case map[string]any:
		if s, ok := value["value"].(string); ok {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// stringValues flattens the given values (string, []any of strings) into a
// deduplicated, trimmed list.
func stringValues(values ...any) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	for _, value := range values {
		switch v := value.(type) {
		case string:
			add(v)
		case []any:
			for _, item := range v {
				if s, ok := item.(string); ok {
					add(s)
				}
			}
		}
	}
	return out
}

// sortedKeys returns a map's string keys in deterministic order.
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// dedupeSortLLDP collapses identical rows, sorts by local port, system name,
// port id, chassis id and management addresses, then applies the row cap.
func dedupeSortLLDP(rows []LLDPNeighbor) ([]LLDPNeighbor, bool) {
	seen := make(map[string]bool, len(rows))
	out := make([]LLDPNeighbor, 0, len(rows))
	for _, row := range rows {
		key := row.LocalPort + "\x00" + row.SystemName + "\x00" + row.ChassisID + "\x00" + row.PortID + "\x00" + strings.Join(row.MgmtIPs, ",")
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.LocalPort != b.LocalPort {
			return a.LocalPort < b.LocalPort
		}
		if a.SystemName != b.SystemName {
			return a.SystemName < b.SystemName
		}
		if a.PortID != b.PortID {
			return a.PortID < b.PortID
		}
		if a.ChassisID != b.ChassisID {
			return a.ChassisID < b.ChassisID
		}
		return strings.Join(a.MgmtIPs, ",") < strings.Join(b.MgmtIPs, ",")
	})
	if len(out) > maxLLDPRows {
		return out[:maxLLDPRows], true
	}
	return out, false
}

// firstText returns the first non-blank value.
func firstText(values ...string) string {
	for _, value := range values {
		if s := strings.TrimSpace(value); s != "" {
			return s
		}
	}
	return ""
}

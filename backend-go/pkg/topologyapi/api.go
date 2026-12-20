// Package topologyapi exposes the read-only host/VM/container topology graph
// over HTTP.
//
// It gathers input only from state the daemon already has: the hosts table,
// cached interfaces/VM sections, cached container lists, cached
// tailscale/wireguard/cloudflaremesh peer sections and cached ARP/LLDP
// neighbor sections. It never probes a host, opens SSH or runs a command, and
// it never fabricates a node or a link: the pure topology.Build core skips
// unusable entries and counts them by reason.
package topologyapi

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/topology"
)

// Options configures the topology API.
type Options struct {
	// Store is the shared hosts-cache.sqlite store.
	Store *hostcache.Store
}

// API serves the read-only topology graph.
type API struct {
	store *hostcache.Store
}

// NewAPI builds the topology API. A nil store is a configuration error so the
// daemon fails loudly at startup instead of serving an empty graph.
func NewAPI(opts Options) (*API, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("topologyapi: store is required")
	}
	return &API{store: opts.Store}, nil
}

// Register mounts the topology route on mux.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/topology", a.handleGraph)
}

// Snapshot builds the graph from the current cache contents. It is the same
// code path the HTTP handler serves, exported so tests and future consumers
// can reuse it without going through the wire.
func (a *API) Snapshot() (topology.Result, error) {
	hosts, err := a.store.GetAllHosts()
	if err != nil {
		return topology.Result{}, fmt.Errorf("read hosts: %w", err)
	}

	in := topology.Input{Hosts: make([]topology.HostRecord, 0, len(hosts))}
	for _, h := range hosts {
		// node_json carries the datacenter; a malformed blob must not take
		// the whole graph down, so decode failures fall back to empty fields.
		var meta struct {
			Datacenter string `json:"datacenter"`
		}
		if len(h.NodeJSON) > 0 {
			_ = json.Unmarshal(h.NodeJSON, &meta)
		}

		in.Hosts = append(in.Hosts, topology.HostRecord{
			ID:          h.ID,
			Name:        h.Name,
			ShortName:   h.ShortName,
			IP:          h.IP,
			TailscaleIP: h.TailscaleIP,
			Datacenter:  meta.Datacenter,
		})

		if entry, ok, err := a.store.GetHostSection(h.ID, "interfaces"); err != nil {
			return topology.Result{}, fmt.Errorf("read interfaces section for %s: %w", h.ID, err)
		} else if ok {
			in.Interfaces = append(in.Interfaces, decodeInterfaces(h.ID, entry.DataJSON)...)
		}

		if entry, ok, err := a.store.GetHostSection(h.ID, "vms"); err != nil {
			return topology.Result{}, fmt.Errorf("read vms section for %s: %w", h.ID, err)
		} else if ok {
			in.VMs = append(in.VMs, decodeVMs(h.ID, entry.DataJSON)...)
		}

		if c, ok, err := a.store.GetHostContainers(h.ID); err != nil {
			return topology.Result{}, fmt.Errorf("read containers for %s: %w", h.ID, err)
		} else if ok {
			in.Containers = append(in.Containers, decodeContainers(h.ID, c.RootContainersJSON)...)
			in.Containers = append(in.Containers, decodeContainers(h.ID, c.DockerContainersJSON)...)
		}

		// Mesh/tunnel peers are optional sources: an absent or malformed
		// section contributes no links instead of failing the graph.
		if entry, ok, err := a.store.GetHostSection(h.ID, "tailscale"); err != nil {
			return topology.Result{}, fmt.Errorf("read tailscale section for %s: %w", h.ID, err)
		} else if ok {
			in.Peers = append(in.Peers, decodePeers(h.ID, topology.SourceTailscale, entry.DataJSON)...)
		}

		if entry, ok, err := a.store.GetHostSection(h.ID, "wireguard"); err != nil {
			return topology.Result{}, fmt.Errorf("read wireguard section for %s: %w", h.ID, err)
		} else if ok {
			in.Peers = append(in.Peers, decodePeers(h.ID, topology.SourceWireguard, entry.DataJSON)...)
		}

		if entry, ok, err := a.store.GetHostSection(h.ID, "cloudflaremesh"); err != nil {
			return topology.Result{}, fmt.Errorf("read cloudflaremesh section for %s: %w", h.ID, err)
		} else if ok {
			in.Peers = append(in.Peers, decodeCloudflareMeshPeers(h.ID, entry.DataJSON)...)
		}

		// ARP/NDP and LLDP neighbors are another optional source: a
		// malformed section contributes no links instead of failing.
		if entry, ok, err := a.store.GetHostSection(h.ID, "neighbors"); err != nil {
			return topology.Result{}, fmt.Errorf("read neighbors section for %s: %w", h.ID, err)
		} else if ok {
			in.Neighbors = append(in.Neighbors, decodeNeighbors(h.ID, entry.DataJSON)...)
		}
	}

	return topology.Build(in), nil
}

func (a *API) handleGraph(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "Method not allowed"})
		return
	}

	result, err := a.Snapshot()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"nodes":   result.Nodes,
		"edges":   result.Edges,
		"summary": result.Summary,
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// interfaceEntry is the tolerant shape of one cached interface row.
type interfaceEntry struct {
	Name string `json:"name"`
	IP   string `json:"ip"`
	MAC  string `json:"mac"`
}

// decodeInterfaces accepts the daemon's {"interfaces":[...]} envelope and, for
// older/foreign writers, a bare array. Unknown fields and wrong types are
// tolerated: a malformed blob yields no entries instead of an error.
func decodeInterfaces(nodeID string, raw json.RawMessage) []topology.InterfaceRecord {
	entries, ok := decodeListOrEnvelope[interfaceEntry](raw, "interfaces")
	if !ok {
		return nil
	}
	out := make([]topology.InterfaceRecord, 0, len(entries))
	for _, e := range entries {
		out = append(out, topology.InterfaceRecord{
			NodeID: nodeID,
			Name:   strings.TrimSpace(e.Name),
			IP:     strings.TrimSpace(e.IP),
			MAC:    strings.TrimSpace(e.MAC),
		})
	}
	return out
}

// vmEntry is the tolerant shape of one cached VM row.
type vmEntry struct {
	VMID int    `json:"vmid"`
	Name string `json:"name"`
	IP   string `json:"ip"`
	MAC  string `json:"mac"`
}

// decodeVMs accepts the vms section's {"vms":[...]} envelope or a bare array.
func decodeVMs(nodeID string, raw json.RawMessage) []topology.VMRecord {
	entries, ok := decodeListOrEnvelope[vmEntry](raw, "vms")
	if !ok {
		return nil
	}
	out := make([]topology.VMRecord, 0, len(entries))
	for _, e := range entries {
		out = append(out, topology.VMRecord{
			NodeID: nodeID,
			VMID:   e.VMID,
			Name:   strings.TrimSpace(e.Name),
			IP:     strings.TrimSpace(e.IP),
			MAC:    strings.TrimSpace(e.MAC),
		})
	}
	return out
}

// containerEntry is the tolerant shape of one cached container row.
type containerEntry struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	IP   string `json:"ip"`
	MAC  string `json:"mac"`
}

// decodeContainers decodes a cached container list (rootful, rootless or
// docker). Entries carry no address today, but the tolerant record keeps
// ip/mac if a future writer adds them.
func decodeContainers(nodeID string, raw json.RawMessage) []topology.ContainerRecord {
	entries, ok := decodeListOrEnvelope[containerEntry](raw, "containers")
	if !ok {
		return nil
	}
	out := make([]topology.ContainerRecord, 0, len(entries))
	for _, e := range entries {
		out = append(out, topology.ContainerRecord{
			NodeID: nodeID,
			ID:     strings.TrimSpace(e.ID),
			Name:   strings.TrimSpace(e.Name),
			IP:     strings.TrimSpace(e.IP),
			MAC:    strings.TrimSpace(e.MAC),
		})
	}
	return out
}

// peerEntry is the tolerant union of the peer shapes written by mesh/tunnel
// probes: Tailscale status peers (HostName/DNSName/TailscaleIPs) and WireGuard
// peers (allowedIps/endpoint/publicKey).
type peerEntry struct {
	Name         string          `json:"name"`
	HostName     string          `json:"hostName"`
	DNSName      string          `json:"dnsName"`
	IP           string          `json:"ip"`
	TailscaleIP  string          `json:"tailscaleIp"`
	IPs          []string        `json:"ips"`
	TailscaleIPs []string        `json:"tailscaleIps"`
	AllowedIPs   json.RawMessage `json:"allowedIps"`
	Endpoint     string          `json:"endpoint"`
	PublicKey    string          `json:"publicKey"`
}

// decodePeers accepts every cached peer shape we know of:
//   - {"peers":[...]} (generic)
//   - {"Peer":{"<key>":{...}}} (Tailscale status --json)
//   - {"interfaces":[{"peers":[...]}]} (WireGuard read payload)
//   - a bare array of peers
//
// Anything else contributes nothing. Peer entries keep their real addresses;
// the pure core resolves them against known hosts and never invents a link.
func decodePeers(nodeID string, source topology.Source, raw json.RawMessage) []topology.PeerRecord {
	if len(raw) == 0 {
		return nil
	}

	entries := make([]peerEntry, 0, 4)

	// Generic {"peers":[...]} envelope or a bare array.
	if list, ok := decodeListOrEnvelope[peerEntry](raw, "peers"); ok {
		entries = append(entries, list...)
	}

	// WireGuard read payload: {"interfaces":[{"peers":[...]}]}.
	var wg struct {
		Interfaces []struct {
			Peers []peerEntry `json:"peers"`
		} `json:"interfaces"`
	}
	if err := json.Unmarshal(raw, &wg); err == nil {
		for _, iface := range wg.Interfaces {
			entries = append(entries, iface.Peers...)
		}
	}

	// Tailscale status --json: {"Peer":{"<node id>":{...}}}.
	var ts struct {
		Peer map[string]peerEntry `json:"Peer"`
	}
	if err := json.Unmarshal(raw, &ts); err == nil && len(ts.Peer) > 0 {
		keys := make([]string, 0, len(ts.Peer))
		for key := range ts.Peer {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			entries = append(entries, ts.Peer[key])
		}
	}

	out := make([]topology.PeerRecord, 0, len(entries))
	for _, e := range entries {
		ips := make([]string, 0, 4)
		for _, value := range []string{e.IP, e.TailscaleIP} {
			if v := strings.TrimSpace(value); v != "" {
				ips = append(ips, v)
			}
		}
		ips = append(ips, e.IPs...)
		ips = append(ips, e.TailscaleIPs...)
		ips = append(ips, splitList(e.AllowedIPs)...)

		out = append(out, topology.PeerRecord{
			NodeID:   nodeID,
			Source:   source,
			Name:     firstText(e.HostName, e.DNSName, e.Name, endpointHost(e.Endpoint), e.PublicKey),
			IPs:      ips,
			Endpoint: strings.TrimSpace(e.Endpoint),
		})
	}
	return out
}

// decodeCloudflareMeshPeers accepts the cached connection/cloudflaremesh read
// payload ({"api":{"peers":[{"name":...}]}}) and, for older/foreign writers, a
// {"peers":[...]} envelope or a bare array. Mesh peers carry no addresses, so
// name is the only identity decoded: the pure core resolves it against known
// host names and never invents an address or a link.
func decodeCloudflareMeshPeers(nodeID string, raw json.RawMessage) []topology.PeerRecord {
	if len(raw) == 0 {
		return nil
	}

	entries := make([]peerEntry, 0, 4)

	// Generic {"peers":[...]} envelope or a bare array.
	if list, ok := decodeListOrEnvelope[peerEntry](raw, "peers"); ok {
		entries = append(entries, list...)
	}

	// The plugin's read payload nests the peer list under api.
	var payload struct {
		API struct {
			Peers []peerEntry `json:"peers"`
		} `json:"api"`
	}
	if err := json.Unmarshal(raw, &payload); err == nil {
		entries = append(entries, payload.API.Peers...)
	}

	out := make([]topology.PeerRecord, 0, len(entries))
	for _, e := range entries {
		out = append(out, topology.PeerRecord{
			NodeID: nodeID,
			Source: topology.SourceCloudflareMesh,
			Name:   strings.TrimSpace(e.Name),
		})
	}
	return out
}

// neighborEntry is the tolerant shape of one ARP/NDP row in the cached
// neighbors section.
type neighborEntry struct {
	IP  string `json:"ip"`
	MAC string `json:"mac"`
}

// lldpEntry is the tolerant shape of one LLDP remote neighbor row.
type lldpEntry struct {
	ChassisID string   `json:"chassisId"`
	MgmtIPs   []string `json:"mgmtIps"`
}

// decodeNeighbors accepts the neighbors plugin's
// {"neighbors":[...],"lldp":[...]} envelope and, for older/foreign writers, a
// bare array of ARP rows. ARP/NDP rows carry their IP and MAC; LLDP rows carry
// the first management IP and the chassis id when it parses as a MAC. Wrong
// shapes and unknown fields are tolerated: a malformed blob yields no records
// instead of an error.
func decodeNeighbors(nodeID string, raw json.RawMessage) []topology.NeighborRecord {
	if len(raw) == 0 {
		return nil
	}

	var out []topology.NeighborRecord
	var payload struct {
		Neighbors []neighborEntry `json:"neighbors"`
		LLDP      []lldpEntry     `json:"lldp"`
	}
	if err := json.Unmarshal(raw, &payload); err == nil {
		for _, e := range payload.Neighbors {
			out = append(out, topology.NeighborRecord{
				NodeID: nodeID,
				IP:     strings.TrimSpace(e.IP),
				MAC:    strings.TrimSpace(e.MAC),
				Source: topology.SourceARP,
			})
		}
		for _, e := range payload.LLDP {
			out = append(out, topology.NeighborRecord{
				NodeID: nodeID,
				IP:     firstText(e.MgmtIPs...),
				MAC:    macIfValid(e.ChassisID),
				Source: topology.SourceLLDP,
			})
		}
		return out
	}

	var rows []neighborEntry
	if err := json.Unmarshal(raw, &rows); err == nil {
		for _, e := range rows {
			out = append(out, topology.NeighborRecord{
				NodeID: nodeID,
				IP:     strings.TrimSpace(e.IP),
				MAC:    strings.TrimSpace(e.MAC),
				Source: topology.SourceARP,
			})
		}
		return out
	}
	return nil
}

// macIfValid returns the canonical MAC when raw parses as a 6-byte hardware
// address, otherwise "".
func macIfValid(raw string) string {
	hw, err := net.ParseMAC(strings.TrimSpace(raw))
	if err != nil || len(hw) != 6 {
		return ""
	}
	return hw.String()
}

// decodeListOrEnvelope accepts either a bare JSON array of entries or an
// object with a single list field under key. Wrong shapes yield ok=false.
func decodeListOrEnvelope[T any](raw json.RawMessage, key string) ([]T, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err == nil {
		if listRaw, ok := envelope[key]; ok {
			var list []T
			if err := json.Unmarshal(listRaw, &list); err == nil {
				return list, true
			}
			return nil, false
		}
	}
	var list []T
	if err := json.Unmarshal(raw, &list); err == nil {
		return list, true
	}
	return nil, false
}

// splitList accepts a JSON array of strings or a single comma/space separated
// string (WireGuard allowed-IPs style).
func splitList(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		return list
	}
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		return strings.FieldsFunc(one, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
	}
	return nil
}

func firstText(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// endpointHost strips the port from a WireGuard endpoint ("host:51820").
func endpointHost(endpoint string) string {
	s := strings.TrimSpace(endpoint)
	if s == "" {
		return ""
	}
	if i := strings.LastIndexByte(s, ':'); i > 0 {
		return s[:i]
	}
	return s
}

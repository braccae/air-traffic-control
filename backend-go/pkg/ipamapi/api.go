// Package ipamapi exposes the read-only IP address map over HTTP.
//
// It gathers input only from state the daemon already has: the hosts table,
// cached interfaces/VM sections and cached container lists. It never probes a
// host, opens SSH or runs a command, and it never fabricates an address: the
// pure ipam.Build core skips unusable entries and counts them by reason.
package ipamapi

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/ipam"
)

// Options configures the IPAM API.
type Options struct {
	// Store is the shared hosts-cache.sqlite store.
	Store *hostcache.Store
}

// API serves the read-only IP address map.
type API struct {
	store *hostcache.Store
}

// NewAPI builds the IPAM API. A nil store is a configuration error so the
// daemon fails loudly at startup instead of serving an empty map.
func NewAPI(opts Options) (*API, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("ipamapi: store is required")
	}
	return &API{store: opts.Store}, nil
}

// Register mounts the IPAM routes on mux.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/ipam", a.handleMap)
	mux.HandleFunc("/api/ipam/export", a.handleExport)
}

// Snapshot builds the address map from the current cache contents. It is the
// same code path the HTTP handler serves, exported so tests and future
// consumers can reuse it without going through the wire.
func (a *API) Snapshot() (ipam.Result, error) {
	hosts, err := a.store.GetAllHosts()
	if err != nil {
		return ipam.Result{}, fmt.Errorf("read hosts: %w", err)
	}

	in := ipam.Input{Nodes: make([]ipam.NodeRecord, 0, len(hosts)), Now: time.Now()}
	for _, h := range hosts {
		// node_json carries the datacenter; a malformed blob must not take
		// the whole map down, so decode failures fall back to empty fields.
		var meta struct {
			Datacenter string `json:"datacenter"`
		}
		if len(h.NodeJSON) > 0 {
			_ = json.Unmarshal(h.NodeJSON, &meta)
		}

		in.Nodes = append(in.Nodes, ipam.NodeRecord{
			ID:          h.ID,
			Name:        h.Name,
			ShortName:   h.ShortName,
			IP:          h.IP,
			TailscaleIP: h.TailscaleIP,
			Datacenter:  meta.Datacenter,
		})

		if entry, ok, err := a.store.GetHostSection(h.ID, "interfaces"); err != nil {
			return ipam.Result{}, fmt.Errorf("read interfaces section for %s: %w", h.ID, err)
		} else if ok {
			in.Interfaces = append(in.Interfaces, decodeInterfaces(h.ID, entry.DataJSON)...)
		}

		if entry, ok, err := a.store.GetHostSection(h.ID, "vms"); err != nil {
			return ipam.Result{}, fmt.Errorf("read vms section for %s: %w", h.ID, err)
		} else if ok {
			in.VMs = append(in.VMs, decodeVMs(h.ID, entry.DataJSON)...)
		}

		if entry, ok, err := a.store.GetHostSection(h.ID, "dhcpdns"); err != nil {
			return ipam.Result{}, fmt.Errorf("read dhcpdns section for %s: %w", h.ID, err)
		} else if ok {
			in.Leases = append(in.Leases, decodeLeases(h.ID, entry.DataJSON)...)
		}

		if entry, ok, err := a.store.GetHostSection(h.ID, "neighbors"); err != nil {
			return ipam.Result{}, fmt.Errorf("read neighbors section for %s: %w", h.ID, err)
		} else if ok {
			neighbors, lldp := decodeNeighbors(h.ID, entry.DataJSON)
			in.Neighbors = append(in.Neighbors, neighbors...)
			in.LLDP = append(in.LLDP, lldp...)
		}

		if c, ok, err := a.store.GetHostContainers(h.ID); err != nil {
			return ipam.Result{}, fmt.Errorf("read containers for %s: %w", h.ID, err)
		} else if ok {
			in.Containers = append(in.Containers, decodeContainers(h.ID, c.RootContainersJSON)...)
			in.Containers = append(in.Containers, decodeContainers(h.ID, c.DockerContainersJSON)...)
		}
	}

	return ipam.Build(in), nil
}

func (a *API) handleMap(w http.ResponseWriter, r *http.Request) {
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
		"success":   true,
		"addresses": result.Addresses,
		"conflicts": result.Conflicts,
		"subnets":   result.Subnets,
		"summary":   result.Summary,
		"discovery": result.Discovery,
	})
}

// ipamExportColumns is the CSV header of GET /api/ipam/export, in the fixed
// column order.
var ipamExportColumns = []string{
	"ip", "mac", "hostname", "owner", "source",
	"node_id", "node", "datacenter", "subnet", "conflict",
}

// csvSafeCell neutralizes spreadsheet formula triggers at the start of a CSV
// cell by prefixing a single apostrophe, so spreadsheet apps treat the value
// as text. Non-triggering values are returned unchanged.
func csvSafeCell(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}

// handleExport serves the same snapshot as GET /api/ipam as a CSV attachment.
// Address rows keep the snapshot order; subnet and conflict are derived only
// from the same snapshot, never from a new probe or a guessed mask.
func (a *API) handleExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "Method not allowed"})
		return
	}

	result, err := a.Snapshot()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
		return
	}

	stamp := time.Now().UTC().Format("20060102T150405Z")
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", "ipam-export-"+stamp+".csv"))
	w.WriteHeader(http.StatusOK)

	conflictIPs := make(map[string]bool, len(result.Conflicts))
	for _, conflict := range result.Conflicts {
		if conflict.Kind == "ip" {
			conflictIPs[conflict.Value] = true
		}
	}

	writer := csv.NewWriter(w)
	_ = writer.Write(ipamExportColumns)
	for _, address := range result.Addresses {
		_ = writer.Write([]string{
			csvSafeCell(address.IP),
			csvSafeCell(address.MAC),
			// Address has no separate hostname field; a lease's hostname
			// is carried in Owner.
			csvSafeCell(""),
			csvSafeCell(address.Owner),
			csvSafeCell(string(address.Source)),
			csvSafeCell(address.NodeID),
			csvSafeCell(address.NodeName),
			csvSafeCell(address.Datacenter),
			csvSafeCell(matchSubnet(address.IP, result.Subnets)),
			strconv.FormatBool(conflictIPs[address.IP]),
		})
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		log.Printf("ipam: export CSV: %v", err)
	}
}

// matchSubnet returns the canonical CIDR of the most specific subnet in
// subnets that contains rawIP, or "" when the address is unparseable or no
// snapshot subnet contains it. Prefixes are never guessed beyond the subnets
// already present in the snapshot.
func matchSubnet(rawIP string, subnets []ipam.Subnet) string {
	ip := net.ParseIP(rawIP)
	if ip == nil {
		return ""
	}
	best := ""
	bestOnes := -1
	for _, subnet := range subnets {
		_, network, err := net.ParseCIDR(subnet.CIDR)
		if err != nil || network == nil || !network.Contains(ip) {
			continue
		}
		ones, _ := network.Mask.Size()
		if ones > bestOnes {
			best = network.String()
			bestOnes = ones
		}
	}
	return best
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// decodeInterfaces accepts the daemon's {"interfaces":[...]} envelope and, for
// older/foreign writers, a bare array. Unknown fields and wrong types are
// tolerated: a malformed blob yields no entries instead of an error.
func decodeInterfaces(nodeID string, raw json.RawMessage) []ipam.InterfaceRecord {
	if len(raw) == 0 {
		return nil
	}
	var envelope struct {
		Interfaces []ipam.InterfaceRecord `json:"interfaces"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil && envelope.Interfaces != nil {
		for i := range envelope.Interfaces {
			envelope.Interfaces[i].NodeID = nodeID
		}
		return envelope.Interfaces
	}

	var list []ipam.InterfaceRecord
	if err := json.Unmarshal(raw, &list); err == nil {
		for i := range list {
			list[i].NodeID = nodeID
		}
		return list
	}
	return nil
}

// decodeVMs accepts the vms section's {"vms":[...]} envelope or a bare array.
func decodeVMs(nodeID string, raw json.RawMessage) []ipam.VMRecord {
	if len(raw) == 0 {
		return nil
	}
	var envelope struct {
		VMs []ipam.VMRecord `json:"vms"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil && envelope.VMs != nil {
		for i := range envelope.VMs {
			envelope.VMs[i].NodeID = nodeID
		}
		return envelope.VMs
	}

	var list []ipam.VMRecord
	if err := json.Unmarshal(raw, &list); err == nil {
		for i := range list {
			list[i].NodeID = nodeID
		}
		return list
	}
	return nil
}

// decodeContainers decodes a cached container list (rootful, rootless or
// docker). Container entries carry no address today, but the tolerant record
// keeps ip/mac if a future writer adds them.
func decodeContainers(nodeID string, raw json.RawMessage) []ipam.ContainerRecord {
	if len(raw) == 0 {
		return nil
	}
	var list []ipam.ContainerRecord
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil
	}
	for i := range list {
		list[i].NodeID = nodeID
	}
	return list
}

// decodeLeases decodes the cached dhcpdns section: the {"leases":[...]}
// envelope or a bare array. Each element is decoded on its own so one
// malformed entry is dropped without losing the others. A malformed blob
// yields no leases.
func decodeLeases(nodeID string, raw json.RawMessage) []ipam.LeaseRecord {
	if len(raw) == 0 {
		return nil
	}

	var elements []json.RawMessage
	var envelope struct {
		Leases []json.RawMessage `json:"leases"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil && envelope.Leases != nil {
		elements = envelope.Leases
	} else if err := json.Unmarshal(raw, &elements); err != nil {
		return nil
	}

	leases := make([]ipam.LeaseRecord, 0, len(elements))
	for _, element := range elements {
		var lease ipam.LeaseRecord
		if err := json.Unmarshal(element, &lease); err != nil {
			continue
		}
		lease.NodeID = nodeID
		leases = append(leases, lease)
	}
	return leases
}

// decodeNeighbors decodes the cached neighbors section: the
// {"neighbors":[...], "lldp":[...]} plugin envelope or a bare array (neighbors
// only). Each element is decoded on its own so one malformed entry is dropped
// without losing the others. A malformed blob yields no records. LLDP records
// get the reporting host's NodeID, like the neighbor rows.
func decodeNeighbors(nodeID string, raw json.RawMessage) ([]ipam.NeighborRecord, []ipam.LLDPRecord) {
	if len(raw) == 0 {
		return nil, nil
	}

	var elements, lldpElements []json.RawMessage
	var envelope struct {
		Neighbors []json.RawMessage `json:"neighbors"`
		LLDP      []json.RawMessage `json:"lldp"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil && (envelope.Neighbors != nil || envelope.LLDP != nil) {
		elements = envelope.Neighbors
		lldpElements = envelope.LLDP
	} else if err := json.Unmarshal(raw, &elements); err != nil {
		return nil, nil
	}

	neighbors := make([]ipam.NeighborRecord, 0, len(elements))
	for _, element := range elements {
		var neighbor ipam.NeighborRecord
		if err := json.Unmarshal(element, &neighbor); err != nil {
			continue
		}
		neighbor.NodeID = nodeID
		neighbors = append(neighbors, neighbor)
	}

	lldp := make([]ipam.LLDPRecord, 0, len(lldpElements))
	for _, element := range lldpElements {
		var record ipam.LLDPRecord
		if err := json.Unmarshal(element, &record); err != nil {
			continue
		}
		record.NodeID = nodeID
		lldp = append(lldp, record)
	}
	return neighbors, lldp
}

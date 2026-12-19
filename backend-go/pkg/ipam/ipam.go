// Package ipam builds a read-only IP address map from inventory records that
// have already been fetched by the caller.
//
// Everything here is pure: no database, HTTP, SSH, subprocess or filesystem
// access. The caller (the daemon's ipam API) gathers host rows, cached
// interface/VM sections and container blobs, decodes them into the tolerant
// structs below, and hands them to Build.
//
// Zero-mock rule: an entry without a usable address is skipped and counted by
// reason. Build never invents an address, a MAC or an owner.
package ipam

import (
	"bytes"
	"net"
	"sort"
	"strconv"
	"strings"
)

// Source identifies the kind of inventory record an address came from.
type Source string

const (
	SourceHost      Source = "host"
	SourceTailscale Source = "tailscale"
	SourceInterface Source = "interface"
	SourceVM        Source = "vm"
	SourceContainer Source = "container"
)

// Address is one IP claim: who claims it, where the claim was observed and
// which interface/workload it belongs to.
type Address struct {
	IP         string `json:"ip"`
	MAC        string `json:"mac,omitempty"`
	NodeID     string `json:"nodeId"`
	NodeName   string `json:"nodeName"`
	Datacenter string `json:"datacenter,omitempty"`
	Source     Source `json:"source"`
	Interface  string `json:"interface,omitempty"`
	Owner      string `json:"owner,omitempty"`
}

// NodeRecord is the subset of a hosts row that matters for address mapping.
// It is tolerant by design: every field may be missing in older node_json
// blobs and is then simply empty.
type NodeRecord struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ShortName   string `json:"shortName"`
	IP          string `json:"ip"`
	TailscaleIP string `json:"tailscaleIp"`
	Datacenter  string `json:"datacenter"`
}

// InterfaceRecord is one decoded interface entry. The daemon's interfaces
// section carries name/ip/mac plus display-only fields that are ignored here.
type InterfaceRecord struct {
	NodeID string `json:"-"`
	Name   string `json:"name"`
	IP     string `json:"ip"`
	MAC    string `json:"mac"`
}

// VMRecord is one decoded VM inventory entry. Current probes do not expose a
// guest address, so IP/MAC stay empty and the entry is counted as skipped.
type VMRecord struct {
	NodeID string `json:"-"`
	VMID   int    `json:"vmid"`
	Name   string `json:"name"`
	IP     string `json:"ip"`
	MAC    string `json:"mac"`
}

// ContainerRecord is one decoded container inventory entry. Like VMs, current
// probes expose no container address, so IP/MAC are usually empty.
type ContainerRecord struct {
	NodeID string `json:"-"`
	ID     string `json:"id"`
	Name   string `json:"name"`
	IP     string `json:"ip"`
	MAC    string `json:"mac"`
}

// Input is everything Build needs. The caller has already fetched it.
type Input struct {
	Nodes      []NodeRecord
	Interfaces []InterfaceRecord
	VMs        []VMRecord
	Containers []ContainerRecord
}

// Conflict is one contested value: an IP claimed by two or more owners, or a
// MAC shared by two or more owners.
type Conflict struct {
	Kind      string    `json:"kind"` // "ip" or "mac"
	Value     string    `json:"value"`
	Owners    []string  `json:"owners"`
	Addresses []Address `json:"addresses"`
}

// SkippedCount is the number of input entries dropped for one reason.
type SkippedCount struct {
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

// Skip reasons. They are stable identifiers the UI can translate.
const (
	SkipEmptyIP   = "empty-ip"
	SkipInvalidIP = "invalid-ip"
	SkipLoopback  = "loopback"
	SkipDuplicate = "duplicate"
)

// Summary is a small aggregate of the result.
type Summary struct {
	Total           int            `json:"total"`
	BySource        map[string]int `json:"bySource"`
	ConflictCount   int            `json:"conflictCount"`
	Skipped         int            `json:"skipped"`
	SkippedByReason []SkippedCount `json:"skippedByReason"`
}

// Result is the complete address map.
type Result struct {
	Addresses []Address  `json:"addresses"`
	Conflicts []Conflict `json:"conflicts"`
	Summary   Summary    `json:"summary"`
}

// Build aggregates the input records into a deduplicated address map with IP
// and MAC conflicts. Identical (ip, owner, source) claims are collapsed; empty,
// invalid and loopback addresses are skipped and counted by reason.
func Build(in Input) Result {
	nodes := make(map[string]NodeRecord, len(in.Nodes))
	for _, n := range in.Nodes {
		if id := strings.TrimSpace(n.ID); id != "" {
			nodes[id] = n
		}
	}

	skips := map[string]int{}
	seen := map[string]bool{}
	addresses := make([]Address, 0, len(in.Nodes)*2)

	add := func(rawIP, rawMAC, nodeID string, source Source, iface, owner string) {
		node := nodes[nodeID]
		display := nodeDisplayName(node)
		if owner == "" {
			owner = display
		}
		if owner == "" {
			owner = "unknown"
		}

		ip, status := parseAddress(rawIP)
		switch status {
		case ipEmpty:
			skips[SkipEmptyIP]++
			return
		case ipInvalid:
			skips[SkipInvalidIP]++
			return
		case ipLoopback:
			skips[SkipLoopback]++
			return
		}

		key := ip + "\x00" + owner + "\x00" + string(source)
		if seen[key] {
			skips[SkipDuplicate]++
			return
		}
		seen[key] = true

		addresses = append(addresses, Address{
			IP:         ip,
			MAC:        normalizeMAC(rawMAC),
			NodeID:     nodeID,
			NodeName:   display,
			Datacenter: strings.TrimSpace(node.Datacenter),
			Source:     source,
			Interface:  strings.TrimSpace(iface),
			Owner:      owner,
		})
	}

	for _, n := range in.Nodes {
		// An unset host/tailscale address is normal (a node may only have
		// one of them), so absence is not a skip. A value that is present
		// but unusable is still counted by add.
		if strings.TrimSpace(n.IP) != "" {
			add(n.IP, "", n.ID, SourceHost, "", "")
		}
		if strings.TrimSpace(n.TailscaleIP) != "" {
			add(n.TailscaleIP, "", n.ID, SourceTailscale, "", "")
		}
	}
	for _, iface := range in.Interfaces {
		add(iface.IP, iface.MAC, iface.NodeID, SourceInterface, iface.Name, "")
	}
	for _, vm := range in.VMs {
		owner := strings.TrimSpace(vm.Name)
		if owner == "" && vm.VMID > 0 {
			owner = "vm-" + strconv.Itoa(vm.VMID)
		}
		add(vm.IP, vm.MAC, vm.NodeID, SourceVM, "", owner)
	}
	for _, c := range in.Containers {
		owner := strings.TrimSpace(c.Name)
		if owner == "" {
			owner = strings.TrimSpace(c.ID)
		}
		add(c.IP, c.MAC, c.NodeID, SourceContainer, "", owner)
	}

	sortAddresses(addresses)

	bySource := map[string]int{}
	for _, a := range addresses {
		bySource[string(a.Source)]++
	}

	conflicts := detectConflicts(addresses)
	skipped := 0
	reasons := make([]SkippedCount, 0, len(skips))
	for reason, count := range skips {
		skipped += count
		reasons = append(reasons, SkippedCount{Reason: reason, Count: count})
	}
	sort.Slice(reasons, func(i, j int) bool { return reasons[i].Reason < reasons[j].Reason })

	return Result{
		Addresses: addresses,
		Conflicts: conflicts,
		Summary: Summary{
			Total:           len(addresses),
			BySource:        bySource,
			ConflictCount:   len(conflicts),
			Skipped:         skipped,
			SkippedByReason: reasons,
		},
	}
}

// detectConflicts groups final addresses by IP and by MAC. A value is only a
// conflict when two different owners claim it.
func detectConflicts(addresses []Address) []Conflict {
	byIP := map[string][]Address{}
	byMAC := map[string][]Address{}
	for _, a := range addresses {
		byIP[a.IP] = append(byIP[a.IP], a)
		if a.MAC != "" {
			byMAC[a.MAC] = append(byMAC[a.MAC], a)
		}
	}

	conflicts := make([]Conflict, 0)
	collect := func(kind string, groups map[string][]Address) {
		for value, entries := range groups {
			owners := distinctOwners(entries)
			if len(owners) < 2 {
				continue
			}
			conflicts = append(conflicts, Conflict{
				Kind:      kind,
				Value:     value,
				Owners:    owners,
				Addresses: entries,
			})
		}
	}
	collect("ip", byIP)
	collect("mac", byMAC)

	sort.Slice(conflicts, func(i, j int) bool {
		if conflicts[i].Kind != conflicts[j].Kind {
			return conflicts[i].Kind < conflicts[j].Kind
		}
		return conflicts[i].Value < conflicts[j].Value
	})
	return conflicts
}

func distinctOwners(entries []Address) []string {
	seen := map[string]bool{}
	owners := make([]string, 0, 2)
	for _, e := range entries {
		owner := e.Owner
		if owner == "" {
			owner = e.NodeID
		}
		if owner == "" || seen[owner] {
			continue
		}
		seen[owner] = true
		owners = append(owners, owner)
	}
	sort.Strings(owners)
	return owners
}

// ipStatus is the outcome of parsing one raw address string.
type ipStatus int

const (
	ipOK ipStatus = iota
	ipEmpty
	ipInvalid
	ipLoopback
)

// parseAddress strips an optional CIDR prefix and IPv6 zone, then validates the
// address. It returns the canonical net.IP form so equal addresses written
// differently (2001:0db8::1 vs 2001:db8::1) dedupe and conflict correctly.
func parseAddress(raw string) (string, ipStatus) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ipEmpty
	}
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexByte(s, '%'); i >= 0 {
		s = s[:i]
	}
	parsed := net.ParseIP(strings.TrimSpace(s))
	if parsed == nil {
		return "", ipInvalid
	}
	if parsed.IsLoopback() {
		return "", ipLoopback
	}
	return parsed.String(), ipOK
}

// normalizeMAC returns the canonical lowercase colon form, or "" when the
// value is absent or not a real 6-byte hardware address ("N/A", random text).
func normalizeMAC(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	hw, err := net.ParseMAC(s)
	if err != nil || len(hw) != 6 {
		return ""
	}
	return hw.String()
}

func nodeDisplayName(n NodeRecord) string {
	for _, candidate := range []string{n.Name, n.ShortName, n.ID} {
		if v := strings.TrimSpace(candidate); v != "" {
			return v
		}
	}
	return ""
}

func sortAddresses(addresses []Address) {
	sort.Slice(addresses, func(i, j int) bool {
		a, b := addresses[i], addresses[j]
		if c := compareIP(a.IP, b.IP); c != 0 {
			return c < 0
		}
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		if a.Owner != b.Owner {
			return a.Owner < b.Owner
		}
		if a.Interface != b.Interface {
			return a.Interface < b.Interface
		}
		return a.MAC < b.MAC
	})
}

func compareIP(a, b string) int {
	ia, ib := net.ParseIP(a), net.ParseIP(b)
	if ia == nil || ib == nil {
		return strings.Compare(a, b)
	}
	return bytes.Compare(ia.To16(), ib.To16())
}

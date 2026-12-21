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
	"math"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Source identifies the kind of inventory record an address came from.
type Source string

const (
	SourceHost      Source = "host"
	SourceTailscale Source = "tailscale"
	SourceInterface Source = "interface"
	SourceVM        Source = "vm"
	SourceContainer Source = "container"
	SourceLease     Source = "lease"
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

// LeaseRecord is one decoded DHCP lease. NodeID is the host that reported it.
// ExpiresAt is RFC 3339 and empty for an infinite lease.
type LeaseRecord struct {
	NodeID    string `json:"-"`
	IP        string `json:"ip"`
	MAC       string `json:"mac"`
	Hostname  string `json:"hostname"`
	ExpiresAt string `json:"expiresAt"`
}

// NeighborRecord is one decoded ARP/NDP row from the cached neighbors section.
type NeighborRecord struct {
	NodeID string `json:"-"` // the host that reported the row
	IP     string `json:"ip"`
	MAC    string `json:"mac"`
	Dev    string `json:"dev,omitempty"`
	State  string `json:"state,omitempty"`
}

// LLDPRecord is one decoded LLDP remote-neighbor row from the cached
// neighbors section. NodeID is the host that reported the row.
type LLDPRecord struct {
	NodeID     string   `json:"-"` // the host that reported the row
	LocalPort  string   `json:"localPort,omitempty"`
	SystemName string   `json:"systemName,omitempty"`
	ChassisID  string   `json:"chassisId,omitempty"`
	PortID     string   `json:"portId,omitempty"`
	MgmtIPs    []string `json:"mgmtIps,omitempty"`
}

// DiscoveredDevice is one neighbor row that nothing in the address map claims.
// SeenBy lists the reporting hosts by display name. SystemName and Port come
// from LLDP rows and are empty for devices only seen by ARP/NDP. Segment is the
// most specific cached interface prefix containing the address and VLAN is an
// 802.1Q hint parsed from an interface name; both are empty when nothing
// matches (and are additive fields older daemons do not send).
type DiscoveredDevice struct {
	IP         string   `json:"ip"`
	MAC        string   `json:"mac,omitempty"`
	Segment    string   `json:"segment,omitempty"`
	VLAN       int      `json:"vlan,omitempty"`
	SystemName string   `json:"systemName,omitempty"`
	Port       string   `json:"port,omitempty"`
	SeenBy     []string `json:"seenBy"` // reporting host display names, sorted and unique
	State      string   `json:"state,omitempty"`
}

// DiscoverySummary is a small aggregate of the neighbor reconciliation.
type DiscoverySummary struct {
	NeighborCount   int            `json:"neighborCount"`   // valid ARP/NDP rows considered
	KnownCount      int            `json:"knownCount"`      // ARP/NDP rows matching the map
	LLDPCount       int            `json:"lldpCount"`       // usable LLDP rows considered
	LLDPKnownCount  int            `json:"lldpKnownCount"`  // LLDP rows whose peer is already in the map
	LLDPMergedCount int            `json:"lldpMergedCount"` // LLDP rows merged into an already discovered device
	UnknownCount    int            `json:"unknownCount"`    // unique unknown devices (before the cap)
	Truncated       int            `json:"truncated"`       // unknown devices dropped by the cap
	Skipped         int            `json:"skipped"`
	SkippedByReason []SkippedCount `json:"skippedByReason"`
}

// Discovery is the reconciliation of observed neighbors against the map.
type Discovery struct {
	UnknownDevices []DiscoveredDevice `json:"unknownDevices"`
	Summary        DiscoverySummary   `json:"summary"`
}

// Input is everything Build needs. The caller has already fetched it.
type Input struct {
	Nodes      []NodeRecord
	Interfaces []InterfaceRecord
	VMs        []VMRecord
	Containers []ContainerRecord
	Leases     []LeaseRecord
	Neighbors  []NeighborRecord
	LLDP       []LLDPRecord
	// Now filters expired leases; the zero value keeps every lease because
	// the pure core never calls time.Now itself.
	Now time.Time
}

// Conflict is one contested value: an IP claimed by two or more owners, or a
// MAC shared by two or more owners.
type Conflict struct {
	Kind      string    `json:"kind"` // "ip" or "mac"
	Value     string    `json:"value"`
	Owners    []string  `json:"owners"`
	Addresses []Address `json:"addresses"`
}

// Subnet is one CIDR derived from cached interface addresses, with the usage
// ATC can observe. ObservedUsed counts addresses already in the address map:
// it is an inventory lower bound, never a claim that the subnet was scanned.
type Subnet struct {
	CIDR           string  `json:"cidr"`
	Family         string  `json:"family"` // "ipv4" or "ipv6"
	PrefixLen      int     `json:"prefixLen"`
	UsableHosts    int     `json:"usableHosts"`
	ObservedUsed   int     `json:"observedUsed"`
	UtilizationPct float64 `json:"utilizationPct"`
}

// maxSubnets caps the subnet list so one host with many interfaces cannot
// flood the response. Dropped subnets are counted in Summary.TruncatedSubnets.
const maxSubnets = 32

// SkippedCount is the number of input entries dropped for one reason.
type SkippedCount struct {
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

// Skip reasons. They are stable identifiers the UI can translate.
const (
	SkipEmptyIP           = "empty-ip"
	SkipInvalidIP         = "invalid-ip"
	SkipLoopback          = "loopback"
	SkipDuplicate         = "duplicate"
	SkipExpiredLease      = "expired-lease"
	SkipSameDevice        = "same-device"
	SkipLinkLocal         = "link-local"
	SkipNoHardwareAddress = "no-hardware-address"
	SkipNoLLDPIdentity    = "no-lldp-identity"
)

// maxUnknownDevices caps the discovered-device list so one busy LAN cannot
// flood the response. Dropped devices are counted in DiscoverySummary.Truncated.
const maxUnknownDevices = 200

// placeholderMAC is what iproute2 prints when no hardware address is known; it
// identifies nothing and is dropped like an empty MAC.
const placeholderMAC = "00:00:00:00:00:00"

// leaseOwnerFallback names a lease without a hostname. It deliberately does not
// use the reporting node's display name: the same lease seen by several hosts
// must collapse through the (ip, owner, source) key.
const leaseOwnerFallback = "dhcp-lease"

// Summary is a small aggregate of the result.
type Summary struct {
	Total            int            `json:"total"`
	BySource         map[string]int `json:"bySource"`
	ConflictCount    int            `json:"conflictCount"`
	Skipped          int            `json:"skipped"`
	SkippedByReason  []SkippedCount `json:"skippedByReason"`
	SubnetCount      int            `json:"subnetCount"`
	TruncatedSubnets int            `json:"truncatedSubnets"`
}

// Result is the complete address map.
type Result struct {
	Addresses []Address  `json:"addresses"`
	Conflicts []Conflict `json:"conflicts"`
	Subnets   []Subnet   `json:"subnets"`
	Summary   Summary    `json:"summary"`
	Discovery Discovery  `json:"discovery"`
}

// Build aggregates the input records into a deduplicated address map with IP
// and MAC conflicts. Identical (ip, owner, source) claims are collapsed; empty,
// invalid and loopback addresses are skipped and counted by reason. Subnets are
// derived from interface addresses that carry a prefix.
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
		mac := normalizeMAC(rawMAC)

		key := ip + "\x00" + owner + "\x00" + string(source)
		if seen[key] {
			skips[SkipDuplicate]++
			return
		}
		seen[key] = true

		// A host interface and its own DHCP lease share IP and MAC: that is
		// one device, not an IP conflict claimed by two owners.
		if source == SourceLease && mac != "" {
			for _, existing := range addresses {
				if existing.IP == ip && existing.MAC == mac {
					skips[SkipSameDevice]++
					return
				}
			}
		}

		addresses = append(addresses, Address{
			IP:         ip,
			MAC:        mac,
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
	for _, lease := range in.Leases {
		// An empty or unparseable expiry is never treated as expired: a
		// fabricated expiry would hide a real lease.
		if !in.Now.IsZero() {
			if expires, err := time.Parse(time.RFC3339, strings.TrimSpace(lease.ExpiresAt)); err == nil && !expires.After(in.Now) {
				skips[SkipExpiredLease]++
				continue
			}
		}
		owner := strings.TrimSpace(lease.Hostname)
		if owner == "" {
			owner = leaseOwnerFallback
		}
		add(lease.IP, lease.MAC, lease.NodeID, SourceLease, "", owner)
	}

	sortAddresses(addresses)

	bySource := map[string]int{}
	for _, a := range addresses {
		bySource[string(a.Source)]++
	}

	conflicts := detectConflicts(addresses)

	subnets, truncated := buildSubnets(in.Interfaces, addresses)
	reasons, skipped := summarizeSkips(skips)

	return Result{
		Addresses: addresses,
		Conflicts: conflicts,
		Subnets:   subnets,
		Summary: Summary{
			Total:            len(addresses),
			BySource:         bySource,
			ConflictCount:    len(conflicts),
			Skipped:          skipped,
			SkippedByReason:  reasons,
			SubnetCount:      len(subnets),
			TruncatedSubnets: truncated,
		},
		Discovery: reconcileNeighbors(in.Neighbors, in.LLDP, in.Interfaces, nodes, addresses),
	}
}

// summarizeSkips flattens a reason counter into the stable sorted list the
// summaries expose, and returns the total number of skipped entries.
func summarizeSkips(skips map[string]int) ([]SkippedCount, int) {
	total := 0
	counts := make([]SkippedCount, 0, len(skips))
	for reason, count := range skips {
		total += count
		counts = append(counts, SkippedCount{Reason: reason, Count: count})
	}
	sort.Slice(counts, func(i, j int) bool { return counts[i].Reason < counts[j].Reason })
	return counts, total
}

// buildSubnets derives canonical subnets from interface addresses that carry a
// prefix, counts how many final addresses fall inside each, and applies the
// deterministic order and the cap. The returned int is the number of subnets
// dropped by the cap.
func buildSubnets(interfaces []InterfaceRecord, addresses []Address) ([]Subnet, int) {
	seen := map[string]bool{}
	prefixes := make([]*net.IPNet, 0, len(interfaces))
	for _, iface := range interfaces {
		ipnet := parsePrefix(iface.IP)
		if ipnet == nil {
			continue
		}
		key := ipnet.String()
		if seen[key] {
			continue
		}
		seen[key] = true
		prefixes = append(prefixes, ipnet)
	}

	sort.Slice(prefixes, func(i, j int) bool { return comparePrefix(prefixes[i], prefixes[j]) < 0 })

	truncated := 0
	if len(prefixes) > maxSubnets {
		truncated = len(prefixes) - maxSubnets
		prefixes = prefixes[:maxSubnets]
	}

	subnets := make([]Subnet, 0, len(prefixes))
	for _, ipnet := range prefixes {
		subnets = append(subnets, newSubnet(ipnet, addresses))
	}
	return subnets, truncated
}

// parsePrefix extracts a canonical *net.IPNet from a raw interface address.
// An address without an explicit /prefix contributes no subnet (the mask is
// never guessed); an IPv6 %zone is stripped before parsing. Loopback,
// link-local, multicast, unspecified and host-only prefixes are noise and are
// rejected.
func parsePrefix(raw string) *net.IPNet {
	s := strings.TrimSpace(raw)
	if !strings.Contains(s, "/") {
		return nil
	}
	if i := strings.IndexByte(s, '%'); i >= 0 {
		j := strings.IndexByte(s[i:], '/')
		if j < 0 {
			return nil
		}
		s = s[:i] + s[i+j:]
	}

	_, ipnet, err := net.ParseCIDR(s)
	if err != nil || ipnet == nil {
		return nil
	}
	ones, bits := ipnet.Mask.Size()
	if ones == bits { // host-only: /32 or /128
		return nil
	}
	if ipnet.IP.IsLoopback() || ipnet.IP.IsLinkLocalUnicast() ||
		ipnet.IP.IsMulticast() || ipnet.IP.IsUnspecified() {
		return nil
	}
	return ipnet
}

// newSubnet fills one Subnet: observed addresses, usable hosts and the
// utilization percentage when a percentage is meaningful.
func newSubnet(ipnet *net.IPNet, addresses []Address) Subnet {
	ones, bits := ipnet.Mask.Size()

	observed := 0
	for _, a := range addresses {
		if ip := net.ParseIP(a.IP); ip != nil && ipnet.Contains(ip) {
			observed++
		}
	}

	usable := usableHosts(bits, ones)
	pct := 0.0
	if usable > 0 {
		pct = math.Round(1000*float64(observed)/float64(usable)) / 10
		if pct > 100 {
			pct = 100
		}
	}

	return Subnet{
		CIDR:           ipnet.String(),
		Family:         prefixFamily(ipnet),
		PrefixLen:      ones,
		UsableHosts:    usable,
		ObservedUsed:   observed,
		UtilizationPct: pct,
	}
}

// usableHosts returns the assignable host count for IPv4 blocks of at most
// 2^24 addresses (24 host bits or fewer, i.e. /8 or longer). IPv6 and larger
// IPv4 blocks return 0 so no meaningless percentage is computed. A /31 is a
// point-to-point link with two usable addresses (RFC 3021).
func usableHosts(bits, ones int) int {
	if bits != 32 || 32-ones > 24 {
		return 0
	}
	if ones == 31 {
		return 2
	}
	return 1<<(32-ones) - 2
}

func prefixFamily(ipnet *net.IPNet) string {
	if _, bits := ipnet.Mask.Size(); bits == 32 {
		return "ipv4"
	}
	return "ipv6"
}

// comparePrefix orders IPv4 before IPv6, then by network address bytes, then
// by prefix length.
func comparePrefix(a, b *net.IPNet) int {
	af, bf := prefixFamily(a), prefixFamily(b)
	if af != bf {
		if af < bf {
			return -1
		}
		return 1
	}
	if c := bytes.Compare(a.IP, b.IP); c != 0 {
		return c
	}
	ao, _ := a.Mask.Size()
	bo, _ := b.Mask.Size()
	return ao - bo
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

// segmentPrefix is one cached interface prefix plus the 802.1Q hint encoded in
// an interface name, if any.
type segmentPrefix struct {
	network *net.IPNet
	vlan    int
}

// segmentIndex answers which cached interface prefix contains a device address.
// Prefixes are ordered most-specific first, so lookup is a longest-prefix match.
// Unlike the displayed subnet list it is never capped: every device gets the
// best segment the daemon actually knows about.
type segmentIndex struct {
	prefixes []segmentPrefix
}

// buildSegmentIndex derives one entry per distinct interface prefix from the
// same parsePrefix rules as the subnet list (no prefix, loopback, link-local,
// multicast, unspecified and host-only entries are ignored). When several
// interfaces share a prefix the smallest non-zero VLAN hint wins, so the result
// does not depend on input order.
func buildSegmentIndex(interfaces []InterfaceRecord) segmentIndex {
	byCIDR := map[string]*segmentPrefix{}
	for _, iface := range interfaces {
		ipnet := parsePrefix(iface.IP)
		if ipnet == nil {
			continue
		}
		key := ipnet.String()
		hint := vlanHint(iface.Name)
		entry, ok := byCIDR[key]
		if !ok {
			byCIDR[key] = &segmentPrefix{network: ipnet, vlan: hint}
			continue
		}
		if hint != 0 && (entry.vlan == 0 || hint < entry.vlan) {
			entry.vlan = hint
		}
	}

	prefixes := make([]segmentPrefix, 0, len(byCIDR))
	for _, entry := range byCIDR {
		prefixes = append(prefixes, *entry)
	}
	sort.Slice(prefixes, func(i, j int) bool {
		onesI, _ := prefixes[i].network.Mask.Size()
		onesJ, _ := prefixes[j].network.Mask.Size()
		if onesI != onesJ {
			return onesI > onesJ
		}
		return comparePrefix(prefixes[i].network, prefixes[j].network) < 0
	})
	return segmentIndex{prefixes: prefixes}
}

// lookup returns the canonical CIDR of the most specific prefix containing the
// address and its VLAN hint (0 when the interface name encodes none). An
// unparseable address or no match yields both zero values.
func (idx segmentIndex) lookup(rawIP string) (string, int) {
	ip := net.ParseIP(strings.TrimSpace(rawIP))
	if ip == nil {
		return "", 0
	}
	for _, entry := range idx.prefixes {
		if entry.network.Contains(ip) {
			return entry.network.String(), entry.vlan
		}
	}
	return "", 0
}

// vlanHint extracts an 802.1Q VLAN id from an interface name. Two conventions
// are recognized, both requiring 1 <= id <= 4094:
//   - a trailing dot suffix: eth0.10, vmbr0.20;
//   - a leading, case-insensitive "vlan" prefix: vlan30.
//
// The dot suffix is checked first. Anything else (no marker, 0, >= 4095 or
// non-numeric) contributes no hint: this is a naming heuristic, not an
// authoritative VLAN database.
func vlanHint(name string) int {
	s := strings.TrimSpace(name)
	if s == "" {
		return 0
	}
	if i := strings.LastIndexByte(s, '.'); i >= 0 {
		if vlan, ok := parseVLANID(s[i+1:]); ok {
			return vlan
		}
	}
	if len(s) > len("vlan") && strings.EqualFold(s[:len("vlan")], "vlan") {
		if vlan, ok := parseVLANID(s[len("vlan"):]); ok {
			return vlan
		}
	}
	return 0
}

// parseVLANID accepts a plain decimal 802.1Q id in 1..4094. The digits must be
// exactly that: signs, spaces, dots and letters are rejected.
func parseVLANID(digits string) (int, bool) {
	if digits == "" {
		return 0, false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, false
		}
	}
	id, err := strconv.Atoi(digits)
	if err != nil || id < 1 || id > 4094 {
		return 0, false
	}
	return id, true
}

// mergedDevice is one unknown device accumulated from ARP/NDP and LLDP rows.
// seen tracks the reporting hosts before they are sorted into SeenBy.
type mergedDevice struct {
	device DiscoveredDevice
	seen   map[string]bool
	key    string
}

// reconcileNeighbors classifies ARP/NDP rows against the finished address map,
// then enriches the same merged set with LLDP identity rows, and returns the
// devices nothing in the map claims. Rows without a usable identity are skipped
// by reason. It is a reconciliation of what hosts already reported, never a
// scan.
func reconcileNeighbors(rows []NeighborRecord, lldp []LLDPRecord, interfaces []InterfaceRecord, nodes map[string]NodeRecord, addresses []Address) Discovery {
	knownIPs := make(map[string]bool, len(addresses))
	knownMACs := make(map[string]bool, len(addresses))
	for _, a := range addresses {
		knownIPs[a.IP] = true
		if a.MAC != "" {
			knownMACs[a.MAC] = true
		}
	}
	segments := buildSegmentIndex(interfaces)

	merged := map[string]*mergedDevice{}
	skips := map[string]int{}
	summary := DiscoverySummary{}

	for _, row := range rows {
		ip, status := parseAddress(row.IP)
		switch status {
		case ipEmpty:
			skips[SkipEmptyIP]++
			continue
		case ipInvalid:
			skips[SkipInvalidIP]++
			continue
		case ipLoopback:
			skips[SkipLoopback]++
			continue
		}

		parsed := net.ParseIP(ip)
		if parsed.IsUnspecified() || parsed.IsMulticast() {
			skips[SkipInvalidIP]++
			continue
		}
		if parsed.IsLinkLocalUnicast() {
			skips[SkipLinkLocal]++
			continue
		}
		mac := normalizeMAC(row.MAC)
		if mac == "" || mac == placeholderMAC {
			skips[SkipNoHardwareAddress]++
			continue
		}

		summary.NeighborCount++
		if knownIPs[ip] || knownMACs[mac] {
			summary.KnownCount++
			continue
		}

		key := ip + "\x00" + mac
		device, ok := merged[key]
		if !ok {
			device = &mergedDevice{
				device: DiscoveredDevice{IP: ip, MAC: mac},
				seen:   map[string]bool{},
			}
			merged[key] = device
		}
		if state := strings.TrimSpace(row.State); state != "" && (device.device.State == "" || state < device.device.State) {
			device.device.State = state
		}
		if name := reportingName(nodes, row.NodeID); name != "" {
			device.seen[name] = true
		}
	}

	mergeLLDP(lldp, nodes, knownIPs, knownMACs, merged, &summary, skips)

	entries := make([]*mergedDevice, 0, len(merged))
	for _, device := range merged {
		seen := make([]string, 0, len(device.seen))
		for name := range device.seen {
			seen = append(seen, name)
		}
		sort.Strings(seen)
		device.device.SeenBy = seen
		device.device.Segment, device.device.VLAN = segments.lookup(device.device.IP)
		device.key = deviceSortKey(device.device)
		entries = append(entries, device)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].key < entries[j].key })

	summary.UnknownCount = len(entries)
	if len(entries) > maxUnknownDevices {
		summary.Truncated = len(entries) - maxUnknownDevices
		entries = entries[:maxUnknownDevices]
	}

	unknown := make([]DiscoveredDevice, 0, len(entries))
	for _, device := range entries {
		unknown = append(unknown, device.device)
	}
	summary.SkippedByReason, summary.Skipped = summarizeSkips(skips)
	return Discovery{UnknownDevices: unknown, Summary: summary}
}

// mergeLLDP folds LLDP remote-neighbor rows into the unknown-device set built
// from ARP/NDP rows. A row is usable when it carries a usable management IP or
// a real chassis MAC that already identifies something. Known peers are only
// counted; unknown peers merge into an existing device by IP and then by MAC,
// or create one new device. Identity fields merge deterministically so the
// result does not depend on host iteration order.
func mergeLLDP(records []LLDPRecord, nodes map[string]NodeRecord, knownIPs, knownMACs map[string]bool, merged map[string]*mergedDevice, summary *DiscoverySummary, skips map[string]int) {
	byIP := make(map[string]*mergedDevice, len(merged))
	byMAC := make(map[string]*mergedDevice, len(merged))
	for _, device := range merged {
		byIP[device.device.IP] = device
		if device.device.MAC != "" {
			byMAC[device.device.MAC] = device
		}
	}

	for _, row := range records {
		ips := usableManagementIPs(row.MgmtIPs)
		mac := normalizeMAC(row.ChassisID)
		if mac == placeholderMAC {
			mac = ""
		}

		attributableMAC := mac != "" && (knownMACs[mac] || byMAC[mac] != nil)
		if len(ips) == 0 && !attributableMAC {
			skips[SkipNoLLDPIdentity]++
			continue
		}
		summary.LLDPCount++

		if knownMACs[mac] || anyKnownIP(ips, knownIPs) {
			summary.LLDPKnownCount++
			continue
		}

		target := firstByIP(ips, byIP)
		if target == nil && mac != "" {
			target = byMAC[mac]
		}
		if target != nil {
			mergeLLDPIdentity(&target.device, row)
			if name := reportingName(nodes, row.NodeID); name != "" {
				target.seen[name] = true
			}
			summary.LLDPMergedCount++
			continue
		}

		device := &mergedDevice{
			device: DiscoveredDevice{
				IP:         preferredIP(ips),
				MAC:        mac,
				SystemName: strings.TrimSpace(row.SystemName),
				Port:       strings.TrimSpace(row.PortID),
			},
			seen: map[string]bool{},
		}
		if name := reportingName(nodes, row.NodeID); name != "" {
			device.seen[name] = true
		}
		merged[device.device.IP+"\x00"+device.device.MAC] = device
		byIP[device.device.IP] = device
		if device.device.MAC != "" {
			byMAC[device.device.MAC] = device
		}
	}
}

// usableManagementIPs keeps the canonical, non-loopback, non-link-local,
// non-unspecified and non-multicast management addresses in their row order.
func usableManagementIPs(values []string) []string {
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		ip, status := parseAddress(value)
		if status != ipOK {
			continue
		}
		parsed := net.ParseIP(ip)
		if parsed == nil || parsed.IsUnspecified() || parsed.IsMulticast() || parsed.IsLinkLocalUnicast() {
			continue
		}
		if seen[ip] {
			continue
		}
		seen[ip] = true
		out = append(out, ip)
	}
	return out
}

// preferredIP returns the first IPv4 address, falling back to the first entry
// when the row only lists IPv6. It is only called with a non-empty list.
func preferredIP(ips []string) string {
	for _, ip := range ips {
		if parsed := net.ParseIP(ip); parsed != nil && parsed.To4() != nil {
			return ip
		}
	}
	return ips[0]
}

func anyKnownIP(ips []string, known map[string]bool) bool {
	for _, ip := range ips {
		if known[ip] {
			return true
		}
	}
	return false
}

func firstByIP(ips []string, byIP map[string]*mergedDevice) *mergedDevice {
	for _, ip := range ips {
		if device := byIP[ip]; device != nil {
			return device
		}
	}
	return nil
}

// mergeLLDPIdentity keeps the lexicographically lower non-empty system name and
// remote port, so merging is independent of the order rows arrive in.
func mergeLLDPIdentity(device *DiscoveredDevice, row LLDPRecord) {
	device.SystemName = lowerNonEmpty(device.SystemName, row.SystemName)
	device.Port = lowerNonEmpty(device.Port, row.PortID)
}

func lowerNonEmpty(current, incoming string) string {
	incoming = strings.TrimSpace(incoming)
	if incoming == "" {
		return current
	}
	if current == "" || incoming < current {
		return incoming
	}
	return current
}

// reportingName is the reporting host's display name, falling back to its raw
// node id.
func reportingName(nodes map[string]NodeRecord, nodeID string) string {
	if name := nodeDisplayName(nodes[nodeID]); name != "" {
		return name
	}
	return strings.TrimSpace(nodeID)
}

// deviceSortKey orders devices deterministically: IPv4 before IPv6, then by
// address bytes, then MAC. The 16-byte form makes plain string comparison the
// desired order.
func deviceSortKey(d DiscoveredDevice) string {
	parsed := net.ParseIP(d.IP)
	family := "1"
	if parsed.To4() != nil {
		family = "0"
	}
	return family + string(parsed.To16()) + d.MAC
}

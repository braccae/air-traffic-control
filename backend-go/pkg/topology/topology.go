// Package topology builds a read-only host/VM/container graph from inventory
// records that have already been fetched by the caller.
//
// Everything here is pure: no database, HTTP, SSH, subprocess or filesystem
// access. The caller (the daemon's topology API) gathers host rows, cached
// interface/VM/neighbor sections, container blobs and cached mesh peer
// sections, decodes them into the tolerant structs below, and hands them to
// Build.
//
// Zero-mock rule: an entry without a usable identity is skipped and counted by
// reason. Build never invents a node, a link, an address or a MAC. Missing or
// malformed sources simply contribute nothing.
package topology

import (
	"net"
	"sort"
	"strconv"
	"strings"
)

// NodeKind identifies what a graph node represents.
type NodeKind string

const (
	KindHost      NodeKind = "host"
	KindVM        NodeKind = "vm"
	KindContainer NodeKind = "container"
)

// EdgeKind identifies the relationship an edge represents.
type EdgeKind string

const (
	// EdgeHostVM links a host to a VM it runs.
	EdgeHostVM EdgeKind = "host-vm"
	// EdgeHostContainer links a host to a container it runs.
	EdgeHostContainer EdgeKind = "host-container"
	// EdgeNetworkLink links two hosts when a cached peer section explicitly
	// reports they are mesh/tunnel peers, or when a cached neighbor section
	// shows one host seeing the other on the network. The edge label names
	// the source (tailscale, wireguard, cloudflare-mesh, arp, lldp).
	EdgeNetworkLink EdgeKind = "network-link"
)

// Source identifies the inventory record a node came from.
type Source string

const (
	SourceHost      Source = "host"
	SourceVM        Source = "vm"
	SourceContainer Source = "container"
	SourceInterface Source = "interface"
	SourceTailscale Source = "tailscale"
	SourceWireguard Source = "wireguard"
	// SourceCloudflareMesh is a peer reported by a host's cached Cloudflare
	// Mesh section. Mesh peers carry no addresses, so they resolve by name.
	SourceCloudflareMesh Source = "cloudflare-mesh"
	SourceARP            Source = "arp"
	SourceLLDP           Source = "lldp"
)

// Node is one vertex of the graph.
type Node struct {
	// ID is stable across rebuilds: "host:<host id>", "vm:<host id>:<vmid>",
	// "container:<host id>:<container id>".
	ID         string   `json:"id"`
	Kind       NodeKind `json:"kind"`
	Name       string   `json:"name"`
	Datacenter string   `json:"datacenter,omitempty"`
	IP         string   `json:"ip,omitempty"`
	MAC        string   `json:"mac,omitempty"`
	Source     Source   `json:"source"`
	// ParentID is the owning host node for VM/container nodes.
	ParentID string `json:"parentId,omitempty"`
}

// Edge is one relationship between two nodes.
type Edge struct {
	From  string   `json:"from"`
	To    string   `json:"to"`
	Kind  EdgeKind `json:"kind"`
	Label string   `json:"label,omitempty"`
}

// HostRecord is the subset of a hosts row that matters for the graph. Every
// field is tolerant: older node_json blobs simply leave fields empty.
type HostRecord struct {
	ID          string
	Name        string
	ShortName   string
	IP          string
	TailscaleIP string
	Datacenter  string
}

// InterfaceRecord is one decoded interface entry from the cached interfaces
// section. It enriches its host with an address/MAC and is used to resolve
// peer links; it never becomes a node of its own.
type InterfaceRecord struct {
	NodeID string
	Name   string
	IP     string
	MAC    string
}

// VMRecord is one decoded VM inventory entry.
type VMRecord struct {
	NodeID string
	VMID   int
	Name   string
	IP     string
	MAC    string
}

// ContainerRecord is one decoded container inventory entry.
type ContainerRecord struct {
	NodeID string
	ID     string
	Name   string
	IP     string
	MAC    string
}

// PeerRecord is one decoded mesh/tunnel peer reported by a host's cached
// section. Source is the section it came from (tailscale, wireguard,
// cloudflare-mesh); a Cloudflare Mesh peer has no IPs and only a name.
type PeerRecord struct {
	NodeID   string
	Source   Source
	Name     string
	IPs      []string
	Endpoint string
}

// NeighborRecord is one decoded ARP/NDP or LLDP neighbor reported by a host's
// cached neighbors section. The reporting host sees the peer at IP/MAC;
// Source names the discovery protocol (arp, lldp).
type NeighborRecord struct {
	NodeID string
	IP     string
	MAC    string
	Source Source
}

// Input is everything Build needs. The caller has already fetched and decoded
// it; absent sources are simply empty slices.
type Input struct {
	Hosts      []HostRecord
	Interfaces []InterfaceRecord
	VMs        []VMRecord
	Containers []ContainerRecord
	Peers      []PeerRecord
	Neighbors  []NeighborRecord
}

// SkippedCount is the number of input entries dropped for one reason.
type SkippedCount struct {
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

// Skip reasons. They are stable identifiers the UI can translate.
const (
	SkipEmptyID       = "empty-id"
	SkipEmptyName     = "empty-name"
	SkipUnknownHost   = "unknown-host"
	SkipUnknownPeer   = "unknown-peer"
	SkipAmbiguousPeer = "ambiguous-peer"
	SkipSelfPeer      = "self-peer"
	SkipDuplicate     = "duplicate"
	SkipInvalidSource = "invalid-source"
)

// Summary is a small aggregate of the result.
type Summary struct {
	Nodes           int            `json:"nodes"`
	Edges           int            `json:"edges"`
	NodesByKind     map[string]int `json:"nodesByKind"`
	EdgesByKind     map[string]int `json:"edgesByKind"`
	Skipped         int            `json:"skipped"`
	SkippedByReason []SkippedCount `json:"skippedByReason"`
}

// Result is the complete graph.
type Result struct {
	Nodes   []Node  `json:"nodes"`
	Edges   []Edge  `json:"edges"`
	Summary Summary `json:"summary"`
}

// Build aggregates the input records into a deduplicated graph. Hosts become
// host nodes; VMs and containers become child nodes linked to their host; a
// cached peer or neighbor section adds a network-link edge between two known
// hosts. Identical nodes/edges are collapsed, unusable entries are skipped and
// counted by reason, and the result is sorted deterministically.
func Build(in Input) Result {
	b := builder{
		nodes:   map[string]Node{},
		edges:   map[string]Edge{},
		skips:   map[string]int{},
		hostIP:  map[string]map[string]bool{},
		hostMAC: map[string]map[string]bool{},
		hosts:   map[string]HostRecord{},
	}

	b.addHosts(in.Hosts)
	b.addInterfaces(in.Interfaces)
	b.addVMs(in.VMs)
	b.addContainers(in.Containers)
	b.addPeers(in.Peers)
	b.addNeighbors(in.Neighbors)

	return b.result()
}

// builder accumulates the graph while keeping first-seen wins for duplicates.
type builder struct {
	nodes map[string]Node
	edges map[string]Edge
	skips map[string]int

	// hosts is keyed by the host node id.
	hosts map[string]HostRecord
	// hostIP maps a normalized address to the host node ids that own it.
	hostIP map[string]map[string]bool
	// hostMAC maps a normalized MAC to the host node ids whose interfaces
	// report it.
	hostMAC map[string]map[string]bool
	// hostName maps a lowercase name/alias to the host node ids that use it.
	hostName map[string]map[string]bool
}

func (b *builder) skip(reason string) {
	b.skips[reason]++
}

func (b *builder) addHosts(hosts []HostRecord) {
	b.hostName = map[string]map[string]bool{}
	for _, h := range hosts {
		id := strings.TrimSpace(h.ID)
		if id == "" {
			b.skip(SkipEmptyID)
			continue
		}
		nodeID := HostNodeID(id)
		if _, exists := b.nodes[nodeID]; exists {
			b.skip(SkipDuplicate)
			continue
		}
		name := firstNonEmpty(h.Name, h.ShortName, id)
		h.ID = id
		b.hosts[nodeID] = h
		b.nodes[nodeID] = Node{
			ID:         nodeID,
			Kind:       KindHost,
			Name:       name,
			Datacenter: strings.TrimSpace(h.Datacenter),
			IP:         normalizeIP(h.IP),
			Source:     SourceHost,
		}
		if ip := normalizeIP(h.TailscaleIP); ip != "" {
			b.claimIP(nodeID, ip)
		}
		b.claimName(nodeID, h.Name, h.ShortName, id)
	}
}

func (b *builder) addInterfaces(ifaces []InterfaceRecord) {
	// Deterministic primary-interface choice: stable sort by host then name.
	sorted := make([]InterfaceRecord, len(ifaces))
	copy(sorted, ifaces)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].NodeID != sorted[j].NodeID {
			return sorted[i].NodeID < sorted[j].NodeID
		}
		return sorted[i].Name < sorted[j].Name
	})

	for _, iface := range sorted {
		nodeID := HostNodeID(strings.TrimSpace(iface.NodeID))
		if _, ok := b.hosts[nodeID]; !ok {
			b.skip(SkipUnknownHost)
			continue
		}
		if ip := normalizeIP(iface.IP); ip != "" {
			b.claimIP(nodeID, ip)
		}
		if mac := normalizeMAC(iface.MAC); mac != "" {
			b.claimMAC(nodeID, mac)
		}
	}

	// Enrich hosts: the host row address wins, otherwise the first
	// name-sorted interface address. A MAC is only attached when an
	// interface reports the same address; it is never guessed.
	for _, iface := range sorted {
		nodeID := HostNodeID(strings.TrimSpace(iface.NodeID))
		node, ok := b.nodes[nodeID]
		if !ok {
			continue
		}
		ip := normalizeIP(iface.IP)
		if ip == "" {
			continue
		}
		if node.IP == "" {
			node.IP = ip
		}
		if node.MAC == "" && ip == node.IP {
			node.MAC = normalizeMAC(iface.MAC)
		}
		b.nodes[nodeID] = node
	}
}

func (b *builder) addVMs(vms []VMRecord) {
	for _, vm := range vms {
		parentID := HostNodeID(strings.TrimSpace(vm.NodeID))
		host, ok := b.nodes[parentID]
		if !ok {
			b.skip(SkipUnknownHost)
			continue
		}
		key := ""
		if vm.VMID > 0 {
			key = strconv.Itoa(vm.VMID)
		}
		name := strings.TrimSpace(vm.Name)
		if key == "" {
			key = slug(name)
		}
		if key == "" {
			b.skip(SkipEmptyName)
			continue
		}
		nodeID := "vm:" + hostInternalID(parentID) + ":" + key
		if _, exists := b.nodes[nodeID]; exists {
			b.skip(SkipDuplicate)
			continue
		}
		if name == "" {
			name = "vm-" + key
		}
		b.nodes[nodeID] = Node{
			ID:         nodeID,
			Kind:       KindVM,
			Name:       name,
			Datacenter: host.Datacenter,
			IP:         normalizeIP(vm.IP),
			MAC:        normalizeMAC(vm.MAC),
			Source:     SourceVM,
			ParentID:   parentID,
		}
		b.addEdge(parentID, nodeID, EdgeHostVM, "")
	}
}

func (b *builder) addContainers(containers []ContainerRecord) {
	for _, c := range containers {
		parentID := HostNodeID(strings.TrimSpace(c.NodeID))
		host, ok := b.nodes[parentID]
		if !ok {
			b.skip(SkipUnknownHost)
			continue
		}
		key := strings.TrimSpace(c.ID)
		if key == "" {
			key = slug(c.Name)
		}
		if key == "" {
			b.skip(SkipEmptyName)
			continue
		}
		nodeID := "container:" + hostInternalID(parentID) + ":" + key
		if _, exists := b.nodes[nodeID]; exists {
			b.skip(SkipDuplicate)
			continue
		}
		name := firstNonEmpty(c.Name, c.ID, key)
		b.nodes[nodeID] = Node{
			ID:         nodeID,
			Kind:       KindContainer,
			Name:       name,
			Datacenter: host.Datacenter,
			IP:         normalizeIP(c.IP),
			MAC:        normalizeMAC(c.MAC),
			Source:     SourceContainer,
			ParentID:   parentID,
		}
		b.addEdge(parentID, nodeID, EdgeHostContainer, "")
	}
}

func (b *builder) addPeers(peers []PeerRecord) {
	for _, peer := range peers {
		fromID := HostNodeID(strings.TrimSpace(peer.NodeID))
		if _, ok := b.hosts[fromID]; !ok {
			b.skip(SkipUnknownHost)
			continue
		}
		source := strings.TrimSpace(string(peer.Source))
		if source == "" {
			b.skip(SkipEmptyName)
			continue
		}
		switch peer.Source {
		case SourceTailscale, SourceWireguard, SourceCloudflareMesh:
		default:
			b.skip(SkipInvalidSource)
			continue
		}
		ips := normalizeIPs(peer.IPs)
		name := strings.TrimSpace(peer.Name)
		if name == "" && len(ips) > 0 {
			name = ips[0]
		}
		if name == "" {
			b.skip(SkipEmptyName)
			continue
		}

		matches := map[string]bool{}
		for _, ip := range ips {
			for id := range b.hostIP[ip] {
				matches[id] = true
			}
		}
		for _, alias := range nameAliases(name) {
			for id := range b.hostName[alias] {
				matches[id] = true
			}
		}

		switch len(matches) {
		case 0:
			b.skip(SkipUnknownPeer)
			continue
		case 1:
		default:
			b.skip(SkipAmbiguousPeer)
			continue
		}

		var toID string
		for id := range matches {
			toID = id
		}
		if toID == fromID {
			b.skip(SkipSelfPeer)
			continue
		}
		// Network links are undirected: canonicalize the endpoint order so a
		// peer reported from both sides collapses into one edge.
		from, to := fromID, toID
		if from > to {
			from, to = to, from
		}
		b.addEdge(from, to, EdgeNetworkLink, source)
	}
}

// addNeighbors turns ARP/NDP and LLDP sightings into network-link edges. The
// input is sorted first so skip counts and edge creation are deterministic.
// A neighbor resolves to exactly one known host - by MAC first, then by IP -
// and anything less certain is skipped, never guessed.
func (b *builder) addNeighbors(neighbors []NeighborRecord) {
	sorted := make([]NeighborRecord, len(neighbors))
	copy(sorted, neighbors)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, c := sorted[i], sorted[j]
		if a.NodeID != c.NodeID {
			return a.NodeID < c.NodeID
		}
		if a.Source != c.Source {
			return a.Source < c.Source
		}
		if a.IP != c.IP {
			return a.IP < c.IP
		}
		return a.MAC < c.MAC
	})

	for _, neighbor := range sorted {
		fromID := HostNodeID(strings.TrimSpace(neighbor.NodeID))
		if _, ok := b.hosts[fromID]; !ok {
			b.skip(SkipUnknownHost)
			continue
		}
		if neighbor.Source != SourceARP && neighbor.Source != SourceLLDP {
			b.skip(SkipInvalidSource)
			continue
		}
		ip := normalizeIP(neighbor.IP)
		mac := normalizeMAC(neighbor.MAC)
		// An all-zero MAC is a placeholder, not an identity: fall back to IP.
		if mac == "00:00:00:00:00:00" {
			mac = ""
		}
		if ip == "" && mac == "" {
			b.skip(SkipUnknownPeer)
			continue
		}

		matches := map[string]bool{}
		if mac != "" && len(b.hostMAC[mac]) > 0 {
			for id := range b.hostMAC[mac] {
				matches[id] = true
			}
		} else if ip != "" {
			for id := range b.hostIP[ip] {
				matches[id] = true
			}
		}

		switch len(matches) {
		case 0:
			b.skip(SkipUnknownPeer)
			continue
		case 1:
		default:
			b.skip(SkipAmbiguousPeer)
			continue
		}

		var toID string
		for id := range matches {
			toID = id
		}
		if toID == fromID {
			b.skip(SkipSelfPeer)
			continue
		}
		// Same canonical orientation as addPeers so a sighting from either
		// side collapses into one edge.
		from, to := fromID, toID
		if from > to {
			from, to = to, from
		}
		b.addEdge(from, to, EdgeNetworkLink, strings.TrimSpace(string(neighbor.Source)))
	}
}

func (b *builder) addEdge(from, to string, kind EdgeKind, label string) {
	key := string(kind) + "\x00" + from + "\x00" + to + "\x00" + label
	if _, exists := b.edges[key]; exists {
		b.skip(SkipDuplicate)
		return
	}
	b.edges[key] = Edge{From: from, To: to, Kind: kind, Label: label}
}

func (b *builder) claimIP(hostID, ip string) {
	if ip == "" {
		return
	}
	owners := b.hostIP[ip]
	if owners == nil {
		owners = map[string]bool{}
		b.hostIP[ip] = owners
	}
	owners[hostID] = true
}

func (b *builder) claimMAC(hostID, mac string) {
	if mac == "" {
		return
	}
	owners := b.hostMAC[mac]
	if owners == nil {
		owners = map[string]bool{}
		b.hostMAC[mac] = owners
	}
	owners[hostID] = true
}

func (b *builder) claimName(hostID string, names ...string) {
	for _, name := range names {
		for _, alias := range nameAliases(name) {
			owners := b.hostName[alias]
			if owners == nil {
				owners = map[string]bool{}
				b.hostName[alias] = owners
			}
			owners[hostID] = true
		}
	}
}

func (b *builder) result() Result {
	nodes := make([]Node, 0, len(b.nodes))
	for _, node := range b.nodes {
		nodes = append(nodes, node)
	}
	sort.Slice(nodes, func(i, j int) bool {
		a, c := nodes[i], nodes[j]
		if ra, rc := kindRank(a.Kind), kindRank(c.Kind); ra != rc {
			return ra < rc
		}
		if a.ParentID != c.ParentID {
			return a.ParentID < c.ParentID
		}
		if la, lc := strings.ToLower(a.Name), strings.ToLower(c.Name); la != lc {
			return la < lc
		}
		return a.ID < c.ID
	})

	edges := make([]Edge, 0, len(b.edges))
	for _, edge := range b.edges {
		edges = append(edges, edge)
	}
	sort.Slice(edges, func(i, j int) bool {
		a, c := edges[i], edges[j]
		if a.Kind != c.Kind {
			return a.Kind < c.Kind
		}
		if a.From != c.From {
			return a.From < c.From
		}
		if a.To != c.To {
			return a.To < c.To
		}
		return a.Label < c.Label
	})

	nodesByKind := map[string]int{}
	for _, node := range nodes {
		nodesByKind[string(node.Kind)]++
	}
	edgesByKind := map[string]int{}
	for _, edge := range edges {
		edgesByKind[string(edge.Kind)]++
	}

	skipped := 0
	reasons := make([]SkippedCount, 0, len(b.skips))
	for reason, count := range b.skips {
		skipped += count
		reasons = append(reasons, SkippedCount{Reason: reason, Count: count})
	}
	sort.Slice(reasons, func(i, j int) bool { return reasons[i].Reason < reasons[j].Reason })

	return Result{
		Nodes: nodes,
		Edges: edges,
		Summary: Summary{
			Nodes:           len(nodes),
			Edges:           len(edges),
			NodesByKind:     nodesByKind,
			EdgesByKind:     edgesByKind,
			Skipped:         skipped,
			SkippedByReason: reasons,
		},
	}
}

// HostNodeID returns the stable graph node id for a host.
func HostNodeID(hostID string) string {
	return "host:" + strings.TrimSpace(hostID)
}

func hostInternalID(hostNodeID string) string {
	return strings.TrimPrefix(hostNodeID, "host:")
}

func kindRank(kind NodeKind) int {
	switch kind {
	case KindHost:
		return 0
	case KindVM:
		return 1
	case KindContainer:
		return 2
	default:
		return 3
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// nameAliases returns the lowercase forms a peer hostname may match:
// the full name, the name without a trailing dot, and the first DNS label.
func nameAliases(name string) []string {
	s := strings.ToLower(strings.TrimSpace(name))
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, ".")
	out := []string{s}
	if i := strings.IndexByte(s, '.'); i > 0 {
		out = append(out, s[:i])
	}
	sort.Strings(out)
	dedup := out[:0]
	for i, v := range out {
		if i == 0 || v != out[i-1] {
			dedup = append(dedup, v)
		}
	}
	return dedup
}

// slug lowercases a display name into an id-safe fragment.
func slug(name string) string {
	var sb strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			sb.WriteRune(r)
			prevDash = false
		case !prevDash:
			sb.WriteByte('-')
			prevDash = true
		}
	}
	return strings.Trim(sb.String(), "-")
}

// normalizeIP strips an optional CIDR prefix and IPv6 zone, validates the
// address and returns its canonical form. Empty or unusable values yield "".
func normalizeIP(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexByte(s, '%'); i >= 0 {
		s = s[:i]
	}
	parsed := net.ParseIP(strings.TrimSpace(s))
	if parsed == nil || parsed.IsLoopback() {
		return ""
	}
	return parsed.String()
}

// normalizeIPs canonicalizes a list, dropping unparsable values and
// duplicates, and keeps only exact host addresses: a broader subnet such as
// 10.0.0.0/24 does not identify a peer.
func normalizeIPs(raw []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, value := range raw {
		s := strings.TrimSpace(value)
		if s == "" {
			continue
		}
		if i := strings.IndexByte(s, '/'); i >= 0 {
			prefix := strings.TrimSpace(s[i+1:])
			s = s[:i]
			if prefix != "" && prefix != "32" && prefix != "128" {
				continue
			}
		}
		ip := normalizeIP(s)
		if ip == "" || seen[ip] {
			continue
		}
		seen[ip] = true
		out = append(out, ip)
	}
	return out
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

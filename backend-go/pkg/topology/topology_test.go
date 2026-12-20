package topology

import (
	"reflect"
	"testing"
)

func nodeByID(nodes []Node, id string) (Node, bool) {
	for _, n := range nodes {
		if n.ID == id {
			return n, true
		}
	}
	return Node{}, false
}

func skipCount(summary Summary, reason string) int {
	for _, s := range summary.SkippedByReason {
		if s.Reason == reason {
			return s.Count
		}
	}
	return 0
}

func TestBuildFullGraph(t *testing.T) {
	result := Build(Input{
		Hosts: []HostRecord{
			{ID: "node-a", Name: "alpha", ShortName: "alpha", IP: "10.0.0.5", TailscaleIP: "100.64.0.5", Datacenter: "dc-1"},
			{ID: "node-b", Name: "beta", ShortName: "beta", IP: "10.0.0.6", Datacenter: "dc-2"},
		},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "eth0", IP: "10.0.0.5/24", MAC: "aa:bb:cc:dd:ee:01"},
			{NodeID: "node-a", Name: "tailscale0", IP: "100.64.0.5", MAC: "N/A"},
			{NodeID: "node-a", Name: "lo", IP: "127.0.0.1"},
			{NodeID: "node-b", Name: "eth0", IP: "10.0.0.6/24", MAC: "aa:bb:cc:dd:ee:02"},
		},
		VMs: []VMRecord{
			{NodeID: "node-a", VMID: 100, Name: "web"},
			{NodeID: "node-a", VMID: 101, Name: "db"},
		},
		Containers: []ContainerRecord{
			{NodeID: "node-a", ID: "c1", Name: "api"},
			{NodeID: "node-b", ID: "c2", Name: "worker"},
		},
		Peers: []PeerRecord{
			{NodeID: "node-a", Source: SourceTailscale, Name: "beta.tailnet.ts.net."},
			{NodeID: "node-b", Source: SourceWireguard, Name: "wg-peer", IPs: []string{"10.0.0.5/32"}},
		},
	})

	if result.Summary.Nodes != 6 {
		t.Fatalf("nodes = %d, want 6: %+v", result.Summary.Nodes, result.Nodes)
	}
	if got := result.Summary.NodesByKind; got["host"] != 2 || got["vm"] != 2 || got["container"] != 2 {
		t.Fatalf("nodesByKind = %+v", got)
	}
	if result.Summary.Edges != 6 {
		t.Fatalf("edges = %d, want 6: %+v", result.Summary.Edges, result.Edges)
	}
	if got := result.Summary.EdgesByKind; got["host-vm"] != 2 || got["host-container"] != 2 || got["network-link"] != 2 {
		t.Fatalf("edgesByKind = %+v", got)
	}
	if result.Summary.Skipped != 0 {
		t.Fatalf("skipped = %+v, want none", result.Summary.SkippedByReason)
	}

	alpha, ok := nodeByID(result.Nodes, HostNodeID("node-a"))
	if !ok {
		t.Fatal("alpha host node missing")
	}
	if alpha.Kind != KindHost || alpha.Name != "alpha" || alpha.IP != "10.0.0.5" ||
		alpha.MAC != "aa:bb:cc:dd:ee:01" || alpha.Datacenter != "dc-1" || alpha.Source != SourceHost {
		t.Fatalf("alpha = %+v", alpha)
	}

	web, ok := nodeByID(result.Nodes, "vm:node-a:100")
	if !ok {
		t.Fatal("web VM node missing")
	}
	if web.Kind != KindVM || web.ParentID != HostNodeID("node-a") || web.Datacenter != "dc-1" || web.Source != SourceVM {
		t.Fatalf("web = %+v", web)
	}

	api, ok := nodeByID(result.Nodes, "container:node-a:c1")
	if !ok {
		t.Fatal("api container node missing")
	}
	if api.Kind != KindContainer || api.ParentID != HostNodeID("node-a") || api.Name != "api" {
		t.Fatalf("api = %+v", api)
	}

	var tailscaleLinks, wireguardLinks int
	for _, e := range result.Edges {
		if e.Kind != EdgeNetworkLink {
			continue
		}
		switch e.Label {
		case "tailscale":
			tailscaleLinks++
			if e.From != HostNodeID("node-a") || e.To != HostNodeID("node-b") {
				t.Fatalf("tailscale edge = %+v", e)
			}
		case "wireguard":
			wireguardLinks++
		}
	}
	if tailscaleLinks != 1 || wireguardLinks != 1 {
		t.Fatalf("network links = tailscale:%d wireguard:%d edges:%+v", tailscaleLinks, wireguardLinks, result.Edges)
	}
}

func TestBuildEmptyInput(t *testing.T) {
	result := Build(Input{})

	if len(result.Nodes) != 0 || len(result.Edges) != 0 {
		t.Fatalf("unexpected graph: %+v", result)
	}
	s := result.Summary
	if s.Nodes != 0 || s.Edges != 0 || s.Skipped != 0 {
		t.Fatalf("summary = %+v", s)
	}
	if len(s.NodesByKind) != 0 || len(s.EdgesByKind) != 0 || len(s.SkippedByReason) != 0 {
		t.Fatalf("summary maps = %+v", s)
	}
}

func TestBuildSkipsInvalidEntries(t *testing.T) {
	result := Build(Input{
		Hosts: []HostRecord{
			{ID: "node-a", Name: "alpha"},
			{ID: "node-a", Name: "alpha-again"}, // duplicate id
			{ID: "  ", Name: "nameless"},        // empty id
		},
		Interfaces: []InterfaceRecord{
			{NodeID: "ghost", Name: "eth0", IP: "10.1.1.1"}, // unknown host
		},
		VMs: []VMRecord{
			{NodeID: "ghost", VMID: 1, Name: "orphan"}, // unknown host
			{NodeID: "node-a", VMID: 0, Name: ""},      // no id and no name
		},
		Containers: []ContainerRecord{
			{NodeID: "node-a", ID: "", Name: ""}, // no id and no name
			{NodeID: "node-a", ID: "c1", Name: "api"},
			{NodeID: "node-a", ID: "c1", Name: "api"}, // duplicate
		},
		Peers: []PeerRecord{
			{NodeID: "node-a", Source: SourceTailscale, Name: "unknown-host"},
			{NodeID: "node-a", Source: SourceTailscale, Name: "alpha"},  // self peer
			{NodeID: "node-a", Source: SourceTailscale, Name: "shared"}, // ambiguous by name
			{NodeID: "node-a", Source: "smoke", Name: "alpha"},          // invalid source
			{NodeID: "node-a", Source: SourceTailscale, Name: ""},       // no identity
			{NodeID: "ghost", Source: SourceTailscale, Name: "alpha"},   // unknown host
		},
	})
	// Two hosts share the "shared" name so the peer cannot be resolved.
	result2 := Build(Input{
		Hosts: []HostRecord{
			{ID: "node-a", Name: "alpha"},
			{ID: "node-b", Name: "shared"},
			{ID: "node-c", Name: "shared"},
		},
		Peers: []PeerRecord{{NodeID: "node-a", Source: SourceTailscale, Name: "shared"}},
	})
	if skipCount(result2.Summary, SkipAmbiguousPeer) != 1 {
		t.Fatalf("ambiguous peers = %+v", result2.Summary.SkippedByReason)
	}

	want := map[string]int{
		SkipEmptyID:       1,
		SkipDuplicate:     2,
		SkipUnknownHost:   3,
		SkipEmptyName:     3,
		SkipSelfPeer:      1,
		SkipInvalidSource: 1,
		SkipUnknownPeer:   2,
	}
	for reason, count := range want {
		if got := skipCount(result.Summary, reason); got != count {
			t.Errorf("skip %s = %d, want %d (all: %+v)", reason, got, count, result.Summary.SkippedByReason)
		}
	}
	if result.Summary.Nodes != 2 {
		t.Fatalf("nodes = %+v, want alpha and api", result.Nodes)
	}
}

func TestBuildDeduplicatesPeersReportedFromBothSides(t *testing.T) {
	result := Build(Input{
		Hosts: []HostRecord{
			{ID: "node-a", Name: "alpha", TailscaleIP: "100.64.0.5"},
			{ID: "node-b", Name: "beta", TailscaleIP: "100.64.0.6"},
		},
		Peers: []PeerRecord{
			{NodeID: "node-a", Source: SourceTailscale, IPs: []string{"100.64.0.6"}},
			{NodeID: "node-b", Source: SourceTailscale, IPs: []string{"100.64.0.5"}},
		},
	})

	if result.Summary.Edges != 1 {
		t.Fatalf("edges = %+v, want one canonical link", result.Edges)
	}
	if got := skipCount(result.Summary, SkipDuplicate); got != 1 {
		t.Fatalf("duplicates = %d, want 1", got)
	}
	if e := result.Edges[0]; e.From != HostNodeID("node-a") || e.To != HostNodeID("node-b") || e.Label != "tailscale" {
		t.Fatalf("edge = %+v", e)
	}
}

func TestBuildCloudflareMeshPeers(t *testing.T) {
	result := Build(Input{
		Hosts: []HostRecord{
			{ID: "node-a", Name: "alpha"},
			{ID: "node-b", Name: "beta"},
			{ID: "node-c", Name: "shared"},
			{ID: "node-d", Name: "shared"},
		},
		Peers: []PeerRecord{
			// Mesh peers carry a name only; it resolves against host names.
			{NodeID: "node-a", Source: SourceCloudflareMesh, Name: "beta"},
			// The same link reported from the other side collapses into one edge.
			{NodeID: "node-b", Source: SourceCloudflareMesh, Name: "alpha"},
			{NodeID: "node-a", Source: SourceCloudflareMesh, Name: "shared"}, // ambiguous
			{NodeID: "node-a", Source: SourceCloudflareMesh, Name: "ghost"},  // unknown
			{NodeID: "node-a", Source: SourceCloudflareMesh, Name: "alpha"},  // self
			{NodeID: "node-a", Source: "smoke", Name: "beta"},                // invalid source
		},
	})

	links := networkLinks(result.Edges)
	if len(links) != 1 {
		t.Fatalf("network links = %+v, want one cloudflare-mesh edge", links)
	}
	edge := links[0]
	if edge.From != HostNodeID("node-a") || edge.To != HostNodeID("node-b") || edge.Label != "cloudflare-mesh" {
		t.Fatalf("edge = %+v", edge)
	}

	want := map[string]int{
		SkipDuplicate:     1,
		SkipAmbiguousPeer: 1,
		SkipUnknownPeer:   1,
		SkipSelfPeer:      1,
		SkipInvalidSource: 1,
	}
	for reason, count := range want {
		if got := skipCount(result.Summary, reason); got != count {
			t.Errorf("skip %s = %d, want %d (all: %+v)", reason, got, count, result.Summary.SkippedByReason)
		}
	}
}

func TestBuildNeverInventsAddresses(t *testing.T) {
	result := Build(Input{
		Hosts: []HostRecord{{ID: "node-a", Name: "alpha"}},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "eth0", IP: "No IP assigned", MAC: "N/A"},
			{NodeID: "node-a", Name: "lo", IP: "127.0.0.1"},
		},
		VMs: []VMRecord{{NodeID: "node-a", VMID: 100, Name: "web", IP: "not-an-ip", MAC: "00:11"}},
	})

	alpha, _ := nodeByID(result.Nodes, HostNodeID("node-a"))
	if alpha.IP != "" || alpha.MAC != "" {
		t.Fatalf("host got invented address: %+v", alpha)
	}
	web, _ := nodeByID(result.Nodes, "vm:node-a:100")
	if web.IP != "" || web.MAC != "" {
		t.Fatalf("vm got invented address: %+v", web)
	}
}

func TestBuildPrefersHostAddressAndDerivesPrimaryInterface(t *testing.T) {
	result := Build(Input{
		Hosts: []HostRecord{
			{ID: "node-a", Name: "alpha"}, // no host IP: interface decides
			{ID: "node-b", Name: "beta", IP: "10.0.0.6"},
		},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "eth1", IP: "10.0.1.5/24", MAC: "aa:bb:cc:dd:ee:11"},
			{NodeID: "node-a", Name: "eth0", IP: "10.0.0.5/24", MAC: "aa:bb:cc:dd:ee:10"},
			{NodeID: "node-b", Name: "eth0", IP: "10.0.0.6/24", MAC: "aa:bb:cc:dd:ee:20"},
		},
	})

	alpha, _ := nodeByID(result.Nodes, HostNodeID("node-a"))
	if alpha.IP != "10.0.0.5" || alpha.MAC != "aa:bb:cc:dd:ee:10" {
		t.Fatalf("alpha = %+v, want eth0 address", alpha)
	}
	beta, _ := nodeByID(result.Nodes, HostNodeID("node-b"))
	if beta.IP != "10.0.0.6" || beta.MAC != "aa:bb:cc:dd:ee:20" {
		t.Fatalf("beta = %+v, want host address with interface MAC", beta)
	}
}

func TestBuildDeterministicOutput(t *testing.T) {
	in := Input{
		Hosts: []HostRecord{
			{ID: "node-b", Name: "beta"},
			{ID: "node-a", Name: "alpha"},
		},
		VMs: []VMRecord{
			{NodeID: "node-a", VMID: 2, Name: "two"},
			{NodeID: "node-a", VMID: 1, Name: "one"},
		},
	}
	first := Build(in)
	for i := 0; i < 5; i++ {
		if next := Build(in); !reflect.DeepEqual(first, next) {
			t.Fatalf("Build is not deterministic:\n%+v\n%+v", first, next)
		}
	}
	if first.Nodes[0].ID != HostNodeID("node-a") || first.Nodes[1].ID != HostNodeID("node-b") {
		t.Fatalf("hosts are not name-sorted: %+v", first.Nodes)
	}
}

func networkLinks(edges []Edge) []Edge {
	var out []Edge
	for _, e := range edges {
		if e.Kind == EdgeNetworkLink {
			out = append(out, e)
		}
	}
	return out
}

func TestBuildNeighborsResolveByMACThenIP(t *testing.T) {
	result := Build(Input{
		Hosts: []HostRecord{
			{ID: "node-a", Name: "alpha"},
			{ID: "node-b", Name: "beta"},
			{ID: "node-c", Name: "gamma"},
		},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "eth0", IP: "10.0.0.5/24", MAC: "aa:bb:cc:dd:ee:01"},
			{NodeID: "node-b", Name: "eth0", IP: "10.0.0.6/24", MAC: "aa:bb:cc:dd:ee:02"},
			{NodeID: "node-c", Name: "eth0", IP: "10.0.0.7/24", MAC: "aa:bb:cc:dd:ee:03"},
		},
		Neighbors: []NeighborRecord{
			// The MAC matches beta even though the IP belongs to gamma.
			{NodeID: "node-a", IP: "10.0.0.7", MAC: "aa:bb:cc:dd:ee:02", Source: SourceARP},
			// No MAC owner: resolve by IP instead.
			{NodeID: "node-a", IP: "10.0.0.7", MAC: "aa:bb:cc:dd:ee:99", Source: SourceARP},
			// LLDP sightings keep their own label.
			{NodeID: "node-b", MAC: "aa:bb:cc:dd:ee:03", Source: SourceLLDP},
		},
	})

	links := networkLinks(result.Edges)
	if len(links) != 3 {
		t.Fatalf("network links = %+v, want 3", links)
	}
	want := []Edge{
		{From: HostNodeID("node-a"), To: HostNodeID("node-b"), Kind: EdgeNetworkLink, Label: "arp"},
		{From: HostNodeID("node-a"), To: HostNodeID("node-c"), Kind: EdgeNetworkLink, Label: "arp"},
		{From: HostNodeID("node-b"), To: HostNodeID("node-c"), Kind: EdgeNetworkLink, Label: "lldp"},
	}
	for i, edge := range links {
		if edge != want[i] {
			t.Errorf("links[%d] = %+v, want %+v", i, edge, want[i])
		}
	}
	if result.Summary.Skipped != 0 {
		t.Errorf("skipped = %+v", result.Summary.SkippedByReason)
	}
}

func TestBuildNeighborSelfAndAmbiguous(t *testing.T) {
	self := Build(Input{
		Hosts: []HostRecord{{ID: "node-a", Name: "alpha"}},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "eth0", IP: "10.0.0.5", MAC: "aa:bb:cc:dd:ee:01"},
		},
		Neighbors: []NeighborRecord{{NodeID: "node-a", IP: "10.0.0.5", Source: SourceARP}},
	})
	if got := skipCount(self.Summary, SkipSelfPeer); got != 1 {
		t.Errorf("self skips = %d, want 1 (%+v)", got, self.Summary.SkippedByReason)
	}
	if len(self.Edges) != 0 {
		t.Errorf("self edge = %+v", self.Edges)
	}

	ambiguous := Build(Input{
		Hosts: []HostRecord{
			{ID: "node-a", Name: "alpha"},
			{ID: "node-b", Name: "beta"},
			{ID: "node-c", Name: "gamma"},
		},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-b", Name: "eth0", MAC: "aa:bb:cc:dd:ee:02"},
			{NodeID: "node-c", Name: "eth0", MAC: "aa:bb:cc:dd:ee:02"},
		},
		Neighbors: []NeighborRecord{{NodeID: "node-a", MAC: "aa:bb:cc:dd:ee:02", Source: SourceARP}},
	})
	if got := skipCount(ambiguous.Summary, SkipAmbiguousPeer); got != 1 {
		t.Errorf("ambiguous skips = %d, want 1 (%+v)", got, ambiguous.Summary.SkippedByReason)
	}
	if len(ambiguous.Edges) != 0 {
		t.Errorf("ambiguous edge must never be guessed: %+v", ambiguous.Edges)
	}
}

func TestBuildNeighborUnknownHostAndDuplicateCollapse(t *testing.T) {
	result := Build(Input{
		Hosts: []HostRecord{
			{ID: "node-a", Name: "alpha"},
			{ID: "node-b", Name: "beta"},
		},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "eth0", IP: "10.0.0.5", MAC: "aa:bb:cc:dd:ee:01"},
			{NodeID: "node-b", Name: "eth0", IP: "10.0.0.6", MAC: "aa:bb:cc:dd:ee:02"},
		},
		Neighbors: []NeighborRecord{
			{NodeID: "ghost", MAC: "aa:bb:cc:dd:ee:02", Source: SourceARP},
			// The same link seen twice from one side...
			{NodeID: "node-a", MAC: "aa:bb:cc:dd:ee:02", Source: SourceARP},
			{NodeID: "node-a", MAC: "aa:bb:cc:dd:ee:02", Source: SourceARP},
			// ...and once from the other side collapses to one edge.
			{NodeID: "node-b", MAC: "aa:bb:cc:dd:ee:01", Source: SourceARP},
		},
	})

	links := networkLinks(result.Edges)
	if len(links) != 1 || links[0].From != HostNodeID("node-a") || links[0].To != HostNodeID("node-b") {
		t.Fatalf("links = %+v, want one canonical edge", links)
	}
	if got := skipCount(result.Summary, SkipUnknownHost); got != 1 {
		t.Errorf("unknown host skips = %d, want 1", got)
	}
	if got := skipCount(result.Summary, SkipDuplicate); got != 2 {
		t.Errorf("duplicate skips = %d, want 2 (%+v)", got, result.Summary.SkippedByReason)
	}
}

func TestBuildNeighborMalformedAddresses(t *testing.T) {
	result := Build(Input{
		Hosts: []HostRecord{
			{ID: "node-a", Name: "alpha"},
			{ID: "node-b", Name: "beta"},
		},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-b", Name: "eth0", IP: "10.0.0.6", MAC: "aa:bb:cc:dd:ee:02"},
		},
		Neighbors: []NeighborRecord{
			{NodeID: "node-a", MAC: "not-a-mac", Source: SourceARP},                         // no usable identity
			{NodeID: "node-a", IP: "not-an-ip", Source: SourceARP},                          // no usable identity
			{NodeID: "node-a", MAC: "", IP: "", Source: SourceARP},                          // empty
			{NodeID: "node-a", MAC: "aa:bb:cc:dd:ee:02", Source: ""},                        // invalid source
			{NodeID: "node-a", MAC: "00:00:00:00:00:00", IP: "10.0.0.6", Source: SourceARP}, // zero MAC falls back to IP
			{NodeID: "node-a", MAC: "not-a-mac", IP: "10.0.0.6", Source: SourceLLDP},        // bad MAC, good IP
		},
	})

	links := networkLinks(result.Edges)
	if len(links) != 2 {
		t.Fatalf("links = %+v, want the two IP-resolved edges", links)
	}
	if links[0].Label != "arp" || links[1].Label != "lldp" {
		t.Errorf("links = %+v", links)
	}
	if got := skipCount(result.Summary, SkipUnknownPeer); got != 3 {
		t.Errorf("unknown peer skips = %d, want 3 (%+v)", got, result.Summary.SkippedByReason)
	}
	if got := skipCount(result.Summary, SkipInvalidSource); got != 1 {
		t.Errorf("invalid source skips = %d, want 1", got)
	}
}

func TestBuildNeighborsDeterministic(t *testing.T) {
	records := []NeighborRecord{
		{NodeID: "node-b", MAC: "aa:bb:cc:dd:ee:01", Source: SourceLLDP},
		{NodeID: "node-a", IP: "10.0.0.6", Source: SourceARP},
		{NodeID: "node-a", MAC: "aa:bb:cc:dd:ee:02", Source: SourceARP},
		{NodeID: "node-b", IP: "10.0.0.5", Source: SourceARP},
	}
	base := Input{
		Hosts: []HostRecord{
			{ID: "node-a", Name: "alpha"},
			{ID: "node-b", Name: "beta"},
		},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "eth0", IP: "10.0.0.5", MAC: "aa:bb:cc:dd:ee:01"},
			{NodeID: "node-b", Name: "eth0", IP: "10.0.0.6", MAC: "aa:bb:cc:dd:ee:02"},
		},
		Neighbors: records,
	}
	first := Build(base)
	for i := 0; i < 5; i++ {
		reversed := make([]NeighborRecord, len(records))
		for j := range records {
			reversed[j] = records[len(records)-1-j]
		}
		base.Neighbors = reversed
		if next := Build(base); !reflect.DeepEqual(first, next) {
			t.Fatalf("Build is not deterministic:\n%+v\n%+v", first, next)
		}
	}
}

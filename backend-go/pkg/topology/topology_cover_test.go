package topology

import "testing"

// TestCoverVMDuplicateAndFallbackName reaches the duplicate-node skip and the
// empty-name fallback in addVMs.
func TestCoverVMDuplicateAndFallbackName(t *testing.T) {
	result := Build(Input{
		Hosts: []HostRecord{{ID: "node-a", Name: "alpha", Datacenter: "dc-1"}},
		VMs: []VMRecord{
			{NodeID: "node-a", VMID: 100, Name: "web"},
			{NodeID: "node-a", VMID: 100, Name: "web-again"}, // same node id
			{NodeID: "node-a", VMID: 101, Name: ""},          // no name: derived
		},
	})

	if got := skipCount(result.Summary, SkipDuplicate); got != 1 {
		t.Errorf("duplicate skips = %d, want 1 (%+v)", got, result.Summary.SkippedByReason)
	}
	web, ok := nodeByID(result.Nodes, "vm:node-a:100")
	if !ok || web.Name != "web" {
		t.Errorf("first-seen VM = %+v, want web", web)
	}
	derived, ok := nodeByID(result.Nodes, "vm:node-a:101")
	if !ok || derived.Name != "vm-101" || derived.Datacenter != "dc-1" {
		t.Errorf("derived VM = %+v, want name vm-101", derived)
	}
}

// TestCoverContainerUnknownHost reaches the unknown-host skip in addContainers.
func TestCoverContainerUnknownHost(t *testing.T) {
	result := Build(Input{
		Hosts: []HostRecord{{ID: "node-a", Name: "alpha"}},
		Containers: []ContainerRecord{
			{NodeID: "missing", ID: "c1", Name: "orphan"},
			{NodeID: "node-a", ID: "c2", Name: "worker"},
		},
	})

	if got := skipCount(result.Summary, SkipUnknownHost); got != 1 {
		t.Errorf("unknown host skips = %d, want 1 (%+v)", got, result.Summary.SkippedByReason)
	}
	if _, ok := nodeByID(result.Nodes, "container:node-a:c2"); !ok {
		t.Errorf("known container missing: %+v", result.Nodes)
	}
}

// TestCoverPeerEmptySource reaches the empty-source skip in addPeers.
func TestCoverPeerEmptySource(t *testing.T) {
	result := Build(Input{
		Hosts: []HostRecord{{ID: "node-a", Name: "alpha"}},
		Peers: []PeerRecord{{NodeID: "node-a", Source: "", Name: "alpha"}},
	})

	if got := skipCount(result.Summary, SkipEmptyName); got != 1 {
		t.Errorf("empty source skips = %d, want 1 (%+v)", got, result.Summary.SkippedByReason)
	}
	if len(result.Edges) != 0 {
		t.Errorf("edges = %+v, want none", result.Edges)
	}
}

// TestCoverNeighborUnknownPeer reaches the no-match skip in addNeighbors for
// both the MAC-first and IP-fallback lookups.
func TestCoverNeighborUnknownPeer(t *testing.T) {
	result := Build(Input{
		Hosts: []HostRecord{{ID: "node-a", Name: "alpha"}},
		Neighbors: []NeighborRecord{
			{NodeID: "node-a", IP: "10.9.9.9", Source: SourceARP},
			{NodeID: "node-a", MAC: "aa:bb:cc:dd:ee:99", Source: SourceLLDP},
		},
	})

	if got := skipCount(result.Summary, SkipUnknownPeer); got != 2 {
		t.Errorf("unknown peer skips = %d, want 2 (%+v)", got, result.Summary.SkippedByReason)
	}
	if len(result.Edges) != 0 {
		t.Errorf("edges = %+v, want none", result.Edges)
	}
}

// TestCoverClaimHelpersIgnoreEmpty reaches the empty guards in claimIP/claimMAC.
func TestCoverClaimHelpersIgnoreEmpty(t *testing.T) {
	b := &builder{
		hostIP:  map[string]map[string]bool{},
		hostMAC: map[string]map[string]bool{},
	}
	b.claimIP("host:x", "")
	b.claimMAC("host:x", "")
	if len(b.hostIP) != 0 || len(b.hostMAC) != 0 {
		t.Fatalf("empty claims registered: ip=%+v mac=%+v", b.hostIP, b.hostMAC)
	}

	b.claimIP("host:x", "10.0.0.1")
	b.claimMAC("host:x", "aa:bb:cc:dd:ee:01")
	if !b.hostIP["10.0.0.1"]["host:x"] || !b.hostMAC["aa:bb:cc:dd:ee:01"]["host:x"] {
		t.Fatalf("real claims missing: ip=%+v mac=%+v", b.hostIP, b.hostMAC)
	}
}

// TestCoverKindRankDefault reaches the default arm for an unknown kind.
func TestCoverKindRankDefault(t *testing.T) {
	if got := kindRank(NodeKind("peer")); got != 3 {
		t.Errorf("kindRank(peer) = %d, want 3", got)
	}
	if kindRank(KindHost) != 0 || kindRank(KindVM) != 1 || kindRank(KindContainer) != 2 {
		t.Errorf("kind ranks changed: host=%d vm=%d container=%d",
			kindRank(KindHost), kindRank(KindVM), kindRank(KindContainer))
	}
}

// TestCoverFirstNonEmptyAllEmpty reaches the final empty return.
func TestCoverFirstNonEmptyAllEmpty(t *testing.T) {
	if got := firstNonEmpty("", "  "); got != "" {
		t.Errorf("firstNonEmpty = %q, want empty", got)
	}
	if got := firstNonEmpty(" ", "value", "later"); got != "value" {
		t.Errorf("firstNonEmpty = %q, want value", got)
	}
}

// TestCoverSlugArms reaches the letter/digit arm and both prevDash states.
func TestCoverSlugArms(t *testing.T) {
	cases := map[string]string{
		"My VM #2":  "my-vm-2",
		"a--b":      "a-b",
		"  Web 01 ": "web-01",
	}
	for in, want := range cases {
		if got := slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestCoverNormalizeIPArms reaches the CIDR and IPv6 zone stripping.
func TestCoverNormalizeIPArms(t *testing.T) {
	if got := normalizeIP("10.0.0.1/24"); got != "10.0.0.1" {
		t.Errorf("normalizeIP CIDR = %q, want 10.0.0.1", got)
	}
	if got := normalizeIP("fe80::1%eth0"); got != "fe80::1" {
		t.Errorf("normalizeIP zone = %q, want fe80::1", got)
	}
}

// TestCoverNormalizeIPsArms reaches the empty, non-host-prefix and duplicate
// branches of normalizeIPs.
func TestCoverNormalizeIPsArms(t *testing.T) {
	if got := normalizeIPs([]string{" "}); len(got) != 0 {
		t.Errorf("empty entry = %+v, want none", got)
	}

	subnet := normalizeIPs([]string{"10.0.0.0/24", "10.0.0.1/32"})
	if len(subnet) != 1 || subnet[0] != "10.0.0.1" {
		t.Errorf("prefix filtering = %+v, want [10.0.0.1]", subnet)
	}

	dupes := normalizeIPs([]string{"10.0.0.1", "10.0.0.1", "bad"})
	if len(dupes) != 1 || dupes[0] != "10.0.0.1" {
		t.Errorf("dedupe = %+v, want [10.0.0.1]", dupes)
	}
}

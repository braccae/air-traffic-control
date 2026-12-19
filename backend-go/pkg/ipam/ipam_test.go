package ipam

import (
	"reflect"
	"testing"
)

// findAddress returns the first address matching ip+source, or nil.
func findAddress(addresses []Address, ip string, source Source) *Address {
	for i := range addresses {
		if addresses[i].IP == ip && addresses[i].Source == source {
			return &addresses[i]
		}
	}
	return nil
}

func skipCount(summary Summary, reason string) int {
	for _, s := range summary.SkippedByReason {
		if s.Reason == reason {
			return s.Count
		}
	}
	return 0
}

func TestBuildAggregatesHostTailscaleAndInterfaceAddresses(t *testing.T) {
	result := Build(Input{
		Nodes: []NodeRecord{
			{ID: "node-a", Name: "alpha", IP: "10.0.0.5", TailscaleIP: "100.64.0.5", Datacenter: "dc-1"},
		},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "eth0", IP: "10.0.0.5/24", MAC: "AA:BB:CC:DD:EE:01"},
			{NodeID: "node-a", Name: "eth1", IP: "10.0.1.5/24", MAC: "aa:bb:cc:dd:ee:02"},
		},
	})

	if got, want := len(result.Addresses), 4; got != want {
		t.Fatalf("addresses = %d, want %d: %+v", got, want, result.Addresses)
	}
	if result.Summary.Total != 4 {
		t.Fatalf("summary total = %d, want 4", result.Summary.Total)
	}
	if got := result.Summary.BySource; got["host"] != 1 || got["tailscale"] != 1 || got["interface"] != 2 {
		t.Fatalf("bySource = %+v", got)
	}

	host := findAddress(result.Addresses, "10.0.0.5", SourceHost)
	if host == nil || host.NodeName != "alpha" || host.Datacenter != "dc-1" || host.Owner != "alpha" {
		t.Fatalf("host address = %+v", host)
	}
	ts := findAddress(result.Addresses, "100.64.0.5", SourceTailscale)
	if ts == nil || ts.Owner != "alpha" {
		t.Fatalf("tailscale address = %+v", ts)
	}
	iface := findAddress(result.Addresses, "10.0.1.5", SourceInterface)
	if iface == nil || iface.Interface != "eth1" || iface.MAC != "aa:bb:cc:dd:ee:02" {
		t.Fatalf("interface address = %+v", iface)
	}
	if len(result.Conflicts) != 0 {
		t.Fatalf("unexpected conflicts: %+v", result.Conflicts)
	}
}

func TestBuildDetectsSameIPOnTwoNodes(t *testing.T) {
	result := Build(Input{
		Nodes: []NodeRecord{
			{ID: "node-a", Name: "alpha", IP: "10.0.0.9"},
			{ID: "node-b", Name: "beta", IP: "10.0.0.9"},
		},
	})

	if len(result.Conflicts) != 1 {
		t.Fatalf("conflicts = %+v, want exactly one", result.Conflicts)
	}
	c := result.Conflicts[0]
	if c.Kind != "ip" || c.Value != "10.0.0.9" {
		t.Fatalf("conflict = %+v", c)
	}
	if !reflect.DeepEqual(c.Owners, []string{"alpha", "beta"}) {
		t.Fatalf("owners = %v", c.Owners)
	}
	if len(c.Addresses) != 2 || c.Addresses[0].NodeID == c.Addresses[1].NodeID {
		t.Fatalf("conflict addresses = %+v", c.Addresses)
	}
	if result.Summary.ConflictCount != 1 {
		t.Fatalf("summary conflict count = %d", result.Summary.ConflictCount)
	}
}

func TestBuildDetectsDuplicateMACAcrossOwners(t *testing.T) {
	result := Build(Input{
		Nodes: []NodeRecord{
			{ID: "node-a", Name: "alpha"},
			{ID: "node-b", Name: "beta"},
		},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "eth0", IP: "10.0.0.10", MAC: "de:ad:be:ef:00:01"},
			{NodeID: "node-b", Name: "eth0", IP: "10.0.0.11", MAC: "DE:AD:BE:EF:00:01"},
		},
	})

	if len(result.Conflicts) != 1 {
		t.Fatalf("conflicts = %+v, want exactly one", result.Conflicts)
	}
	c := result.Conflicts[0]
	if c.Kind != "mac" || c.Value != "de:ad:be:ef:00:01" {
		t.Fatalf("conflict = %+v", c)
	}
	if !reflect.DeepEqual(c.Owners, []string{"alpha", "beta"}) {
		t.Fatalf("owners = %v", c.Owners)
	}
}

func TestBuildSameOwnerRepeatedIPIsNotAConflict(t *testing.T) {
	// A node commonly reports the same address as its host IP and its
	// Tailscale IP; that is one owner, not a conflict.
	result := Build(Input{
		Nodes: []NodeRecord{
			{ID: "node-a", Name: "alpha", IP: "100.64.0.5", TailscaleIP: "100.64.0.5"},
		},
	})

	if len(result.Addresses) != 2 {
		t.Fatalf("addresses = %+v, want host and tailscale kept separately", result.Addresses)
	}
	if len(result.Conflicts) != 0 {
		t.Fatalf("unexpected conflicts: %+v", result.Conflicts)
	}
}

func TestBuildDeduplicatesIdenticalClaims(t *testing.T) {
	result := Build(Input{
		Nodes: []NodeRecord{
			{ID: "node-a", Name: "alpha", IP: "10.0.0.5"},
			{ID: "node-a", Name: "alpha", IP: "10.0.0.5"},
		},
	})

	if len(result.Addresses) != 1 {
		t.Fatalf("addresses = %+v, want one deduplicated claim", result.Addresses)
	}
	if got := skipCount(result.Summary, SkipDuplicate); got != 1 {
		t.Fatalf("duplicate skips = %d, want 1", got)
	}
	if result.Summary.Skipped != 1 {
		t.Fatalf("summary skipped = %d", result.Summary.Skipped)
	}
}

func TestBuildSkipsEmptyInvalidAndLoopbackIPs(t *testing.T) {
	result := Build(Input{
		Nodes: []NodeRecord{
			{ID: "node-a", Name: "alpha", IP: "", TailscaleIP: "not-an-ip"},
			{ID: "node-b", Name: "beta", IP: "127.0.0.1"},
		},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "lo", IP: "127.0.0.1/8"},
			{NodeID: "node-a", Name: "eth0", IP: "No IP assigned"},
			{NodeID: "node-a", Name: "eth1", IP: "  "},
		},
	})

	if len(result.Addresses) != 0 {
		t.Fatalf("addresses = %+v, want none", result.Addresses)
	}
	// node-a's unset host IP is absence, not a skip; its Tailscale value is
	// present but invalid. eth1 is the only empty child entry.
	if got := skipCount(result.Summary, SkipEmptyIP); got != 1 {
		t.Fatalf("empty-ip skips = %d, want 1", got)
	}
	if got := skipCount(result.Summary, SkipInvalidIP); got != 2 {
		t.Fatalf("invalid-ip skips = %d, want 2", got)
	}
	if got := skipCount(result.Summary, SkipLoopback); got != 2 {
		t.Fatalf("loopback skips = %d, want 2", got)
	}
	if result.Summary.Skipped != 5 {
		t.Fatalf("summary skipped = %d, want 5", result.Summary.Skipped)
	}
}

func TestBuildNormalizesIPv6AndPrefixes(t *testing.T) {
	result := Build(Input{
		Nodes: []NodeRecord{
			{ID: "node-a", Name: "alpha", IP: "2001:0db8:0000:0000:0000:0000:0000:0001"},
		},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "eth0", IP: "2001:db8::1/64"},
			{NodeID: "node-a", Name: "eth0.100", IP: "fe80::1%eth0"},
		},
	})

	if findAddress(result.Addresses, "2001:db8::1", SourceHost) == nil {
		t.Fatalf("canonical IPv6 host address missing: %+v", result.Addresses)
	}
	// The interface claim has a different source, so it survives dedupe.
	if findAddress(result.Addresses, "2001:db8::1", SourceInterface) == nil {
		t.Fatalf("canonical IPv6 interface address missing: %+v", result.Addresses)
	}
	if findAddress(result.Addresses, "fe80::1", SourceInterface) == nil {
		t.Fatalf("zone-stripped link-local address missing: %+v", result.Addresses)
	}
}

func TestBuildToleratesPartialRecords(t *testing.T) {
	// Missing names, datacenters, MACs and addresses are normal in old blobs.
	result := Build(Input{
		Nodes: []NodeRecord{{ID: "node-a", IP: "10.0.0.5"}},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", IP: "10.0.0.6", MAC: "N/A"},
			{NodeID: "node-missing", IP: "10.0.0.7"},
		},
		VMs:        []VMRecord{{NodeID: "node-a", VMID: 100}},
		Containers: []ContainerRecord{{NodeID: "node-a", ID: "abc123"}},
	})

	unknownNode := findAddress(result.Addresses, "10.0.0.7", SourceInterface)
	if unknownNode == nil || unknownNode.NodeName != "" || unknownNode.Owner != "unknown" {
		t.Fatalf("unknown-node address = %+v", unknownNode)
	}
	if a := findAddress(result.Addresses, "10.0.0.6", SourceInterface); a == nil || a.MAC != "" {
		t.Fatalf("invalid MAC must be dropped, address kept: %+v", a)
	}
	// Addressless VM/container entries are counted, never invented.
	if got := skipCount(result.Summary, SkipEmptyIP); got != 2 {
		t.Fatalf("empty-ip skips = %d, want 2", got)
	}
}

func TestBuildVMAndContainerAddressesUseWorkloadOwner(t *testing.T) {
	result := Build(Input{
		Nodes: []NodeRecord{{ID: "node-a", Name: "alpha"}},
		VMs: []VMRecord{
			{NodeID: "node-a", VMID: 101, Name: "web-vm", IP: "10.0.0.20", MAC: "aa:bb:cc:00:00:01"},
		},
		Containers: []ContainerRecord{
			{NodeID: "node-a", ID: "c1", Name: "api", IP: "10.0.0.21"},
		},
	})

	vm := findAddress(result.Addresses, "10.0.0.20", SourceVM)
	if vm == nil || vm.Owner != "web-vm" || vm.NodeName != "alpha" {
		t.Fatalf("vm address = %+v", vm)
	}
	ctr := findAddress(result.Addresses, "10.0.0.21", SourceContainer)
	if ctr == nil || ctr.Owner != "api" {
		t.Fatalf("container address = %+v", ctr)
	}
}

func TestBuildSortsDeterministically(t *testing.T) {
	in := Input{
		Nodes: []NodeRecord{
			{ID: "node-b", Name: "beta", IP: "10.0.0.20", TailscaleIP: "100.64.0.2"},
			{ID: "node-a", Name: "alpha", IP: "10.0.0.3", TailscaleIP: "100.64.0.1"},
		},
	}
	first := Build(in)
	second := Build(in)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("Build is not deterministic:\n%+v\n%+v", first, second)
	}

	want := []string{"10.0.0.3", "10.0.0.20", "100.64.0.1", "100.64.0.2"}
	got := make([]string, 0, len(first.Addresses))
	for _, a := range first.Addresses {
		got = append(got, a.IP)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("address order = %v, want %v", got, want)
	}
}

func TestBuildEmptyInput(t *testing.T) {
	result := Build(Input{})
	if result.Addresses == nil || result.Conflicts == nil {
		t.Fatalf("empty result must use empty slices, got %+v", result)
	}
	if result.Summary.Total != 0 || result.Summary.ConflictCount != 0 || result.Summary.Skipped != 0 {
		t.Fatalf("summary = %+v", result.Summary)
	}
	if len(result.Summary.BySource) != 0 || len(result.Summary.SkippedByReason) != 0 {
		t.Fatalf("summary = %+v", result.Summary)
	}
}

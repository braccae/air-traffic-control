package ipam

import (
	"fmt"
	"reflect"
	"testing"
	"time"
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
	if result.Addresses == nil || result.Conflicts == nil || result.Subnets == nil {
		t.Fatalf("empty result must use empty slices, got %+v", result)
	}
	if result.Summary.Total != 0 || result.Summary.ConflictCount != 0 || result.Summary.Skipped != 0 {
		t.Fatalf("summary = %+v", result.Summary)
	}
	if result.Summary.SubnetCount != 0 || result.Summary.TruncatedSubnets != 0 {
		t.Fatalf("summary = %+v", result.Summary)
	}
	if len(result.Summary.BySource) != 0 || len(result.Summary.SkippedByReason) != 0 {
		t.Fatalf("summary = %+v", result.Summary)
	}
	if result.Discovery.UnknownDevices == nil || result.Discovery.Summary.SkippedByReason == nil {
		t.Fatalf("empty discovery must use empty slices, got %+v", result.Discovery)
	}
	if result.Discovery.Summary.NeighborCount != 0 || result.Discovery.Summary.UnknownCount != 0 {
		t.Fatalf("discovery summary = %+v", result.Discovery.Summary)
	}
}

func findSubnet(subnets []Subnet, cidr string) *Subnet {
	for i := range subnets {
		if subnets[i].CIDR == cidr {
			return &subnets[i]
		}
	}
	return nil
}

func TestBuildDerivesSubnetsFromInterfacePrefixes(t *testing.T) {
	// Concrete inputs per branch:
	//   mixed v4/v6        -> 10.0.0.5/24 and 2001:db8::1%eth0/64
	//   duplicate prefix   -> 10.0.0.5/24 on node-a, 10.0.0.9/24 on node-b,
	//                         and the same 10.0.0.5/24 repeated on node-a
	//   prefix without mask-> 192.168.1.5 (no subnet is guessed)
	//   zone id            -> 2001:db8::1%eth0/64 parses as 2001:db8::/64
	//   link-local         -> 169.254.1.5/16 and fe80::1/64 are dropped
	//   host-only          -> 10.9.9.9/32 is dropped
	result := Build(Input{
		Nodes: []NodeRecord{
			{ID: "node-a", Name: "alpha", IP: "10.0.0.5"},
		},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "eth0", IP: "10.0.0.5/24"},
			{NodeID: "node-b", Name: "eth1", IP: "10.0.0.9/24"},
			{NodeID: "node-a", Name: "eth0", IP: "10.0.0.5/24"},
			{NodeID: "node-a", Name: "eth2", IP: "192.168.1.5"},
			{NodeID: "node-a", Name: "eth3", IP: "2001:db8::1%eth0/64"},
			{NodeID: "node-a", Name: "eth4", IP: "169.254.1.5/16"},
			{NodeID: "node-a", Name: "eth5", IP: "fe80::1/64"},
			{NodeID: "node-a", Name: "eth6", IP: "10.9.9.9/32"},
		},
	})

	if len(result.Subnets) != 2 {
		t.Fatalf("subnets = %+v, want 10.0.0.0/24 and 2001:db8::/64", result.Subnets)
	}
	// IPv4 sorts before IPv6.
	if result.Subnets[0].CIDR != "10.0.0.0/24" || result.Subnets[1].CIDR != "2001:db8::/64" {
		t.Fatalf("subnet order = %+v", result.Subnets)
	}

	v4 := result.Subnets[0]
	// host 10.0.0.5 + interface 10.0.0.5 + interface 10.0.0.9; the repeated
	// interface claim is a duplicate address, not a second observation.
	if v4.Family != "ipv4" || v4.PrefixLen != 24 || v4.ObservedUsed != 3 || v4.UsableHosts != 254 {
		t.Fatalf("10.0.0.0/24 = %+v", v4)
	}
	if v4.UtilizationPct != 1.2 { // 100*3/254 = 1.18 -> 1.2
		t.Fatalf("10.0.0.0/24 utilization = %v, want 1.2", v4.UtilizationPct)
	}

	v6 := result.Subnets[1]
	if v6.Family != "ipv6" || v6.PrefixLen != 64 || v6.ObservedUsed != 1 || v6.UsableHosts != 0 || v6.UtilizationPct != 0 {
		t.Fatalf("2001:db8::/64 = %+v", v6)
	}

	if result.Summary.SubnetCount != 2 || result.Summary.TruncatedSubnets != 0 {
		t.Fatalf("summary = %+v", result.Summary)
	}
}

func TestBuildSubnetUsableHostBounds(t *testing.T) {
	// /31 -> 2 usable (RFC 3021); /30 -> 2 usable; 10.0.0.5/7 has 25 host
	// bits (> 24) so usable stays 0; 2001:db8::1/64 is IPv6 so usable stays 0.
	result := Build(Input{
		Nodes: []NodeRecord{{ID: "node-a", Name: "alpha"}},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "p2p", IP: "10.0.0.0/31"},
			{NodeID: "node-a", Name: "small", IP: "10.0.1.0/30"},
			{NodeID: "node-a", Name: "big", IP: "10.0.0.5/7"},
			{NodeID: "node-a", Name: "v6", IP: "2001:db8::1/64"},
		},
	})

	if p2p := findSubnet(result.Subnets, "10.0.0.0/31"); p2p == nil || p2p.UsableHosts != 2 || p2p.UtilizationPct != 50 {
		t.Fatalf("10.0.0.0/31 = %+v", p2p)
	}
	if small := findSubnet(result.Subnets, "10.0.1.0/30"); small == nil || small.UsableHosts != 2 {
		t.Fatalf("10.0.1.0/30 = %+v", small)
	}
	// 10.0.0.0, 10.0.1.0 and 10.0.0.5 all fall inside 10.0.0.0/7.
	big := findSubnet(result.Subnets, "10.0.0.0/7")
	if big == nil || big.UsableHosts != 0 || big.UtilizationPct != 0 || big.ObservedUsed != 3 {
		t.Fatalf("10.0.0.0/7 = %+v", big)
	}
	if v6 := findSubnet(result.Subnets, "2001:db8::/64"); v6 == nil || v6.UsableHosts != 0 || v6.UtilizationPct != 0 {
		t.Fatalf("2001:db8::/64 = %+v", v6)
	}
}

func TestBuildSubnetUtilizationRoundsAndClamps(t *testing.T) {
	// 10.0.0.0/24 has one observed address: 100/254 = 0.39 -> 0.4.
	// 10.0.1.0/31 has three claims: 300/2 = 150 -> clamped to 100.
	result := Build(Input{
		Nodes: []NodeRecord{
			{ID: "node-a", Name: "alpha"},
			{ID: "node-b", Name: "beta", IP: "10.0.1.0"},
			{ID: "node-c", Name: "gamma", IP: "10.0.1.1"},
		},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "eth0", IP: "10.0.0.5/24"},
			{NodeID: "node-a", Name: "p2p", IP: "10.0.1.0/31"},
		},
	})

	if sn := findSubnet(result.Subnets, "10.0.0.0/24"); sn == nil || sn.ObservedUsed != 1 || sn.UtilizationPct != 0.4 {
		t.Fatalf("10.0.0.0/24 = %+v", sn)
	}
	if sn := findSubnet(result.Subnets, "10.0.1.0/31"); sn == nil || sn.ObservedUsed != 3 || sn.UtilizationPct != 100 {
		t.Fatalf("10.0.1.0/31 = %+v", sn)
	}
}

func TestBuildSubnetWithNoObservedAddresses(t *testing.T) {
	// 127.0.0.1/2 derives 64.0.0.0/2, but the 127.0.0.1 claim itself is
	// skipped as loopback, so the subnet has zero observed addresses.
	result := Build(Input{
		Nodes: []NodeRecord{{ID: "node-a", Name: "alpha"}},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "lo", IP: "127.0.0.1/2"},
		},
	})

	if got := skipCount(result.Summary, SkipLoopback); got != 1 {
		t.Fatalf("loopback skips = %d, want 1", got)
	}
	sn := findSubnet(result.Subnets, "64.0.0.0/2")
	if sn == nil || sn.ObservedUsed != 0 || sn.UsableHosts != 0 || sn.UtilizationPct != 0 {
		t.Fatalf("64.0.0.0/2 = %+v", sn)
	}
}

func TestBuildSubnetCapKeeps32AndCountsDropped(t *testing.T) {
	interfaces := make([]InterfaceRecord, 0, 33)
	for i := 0; i < 33; i++ {
		interfaces = append(interfaces, InterfaceRecord{
			NodeID: "node-a",
			Name:   fmt.Sprintf("eth%d", i),
			IP:     fmt.Sprintf("10.0.%d.1/24", i),
		})
	}
	result := Build(Input{
		Nodes:      []NodeRecord{{ID: "node-a", Name: "alpha"}},
		Interfaces: interfaces,
	})

	if len(result.Subnets) != 32 {
		t.Fatalf("subnets = %d, want the 32 cap", len(result.Subnets))
	}
	if result.Summary.SubnetCount != 32 || result.Summary.TruncatedSubnets != 1 {
		t.Fatalf("summary = %+v", result.Summary)
	}
	// The kept list is the deterministic prefix of the sorted order.
	if result.Subnets[0].CIDR != "10.0.0.0/24" || result.Subnets[31].CIDR != "10.0.31.0/24" {
		t.Fatalf("first/last kept = %s / %s", result.Subnets[0].CIDR, result.Subnets[31].CIDR)
	}
}

func TestBuildLeaseAddressesUseHostnameOwner(t *testing.T) {
	result := Build(Input{
		Nodes: []NodeRecord{{ID: "node-a", Name: "alpha"}},
		Leases: []LeaseRecord{
			{NodeID: "node-a", IP: "192.168.1.50", MAC: "AA:BB:CC:DD:EE:FF", Hostname: " printer "},
			{NodeID: "node-a", IP: "192.168.1.51", MAC: "aa:bb:cc:dd:ee:01"},
		},
	})

	if len(result.Addresses) != 2 {
		t.Fatalf("addresses = %+v, want two leases", result.Addresses)
	}
	printer := findAddress(result.Addresses, "192.168.1.50", SourceLease)
	if printer == nil || printer.Owner != "printer" || printer.MAC != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("named lease = %+v", printer)
	}
	anonymous := findAddress(result.Addresses, "192.168.1.51", SourceLease)
	if anonymous == nil || anonymous.Owner != leaseOwnerFallback {
		t.Fatalf("unnamed lease = %+v, want owner %q", anonymous, leaseOwnerFallback)
	}
	if got := result.Summary.BySource["lease"]; got != 2 {
		t.Fatalf("bySource[lease] = %d, want 2: %+v", got, result.Summary.BySource)
	}
}

func TestBuildDeduplicatesSameLeaseAcrossNodes(t *testing.T) {
	// The owner is the lease hostname, not the reporting node, so the same
	// lease seen by two hosts is one address.
	result := Build(Input{
		Leases: []LeaseRecord{
			{NodeID: "node-a", IP: "192.168.1.50", MAC: "aa:bb:cc:dd:ee:ff", Hostname: "printer"},
			{NodeID: "node-b", IP: "192.168.1.50", MAC: "aa:bb:cc:dd:ee:ff", Hostname: "printer"},
		},
	})

	if len(result.Addresses) != 1 {
		t.Fatalf("addresses = %+v, want one", result.Addresses)
	}
	if got := skipCount(result.Summary, SkipDuplicate); got != 1 {
		t.Fatalf("duplicate skips = %d, want 1", got)
	}
	if result.Addresses[0].NodeID != "node-a" {
		t.Fatalf("kept lease node = %q, want the first reporter", result.Addresses[0].NodeID)
	}
}

func TestBuildLeaseExpiryUsesProvidedNow(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	result := Build(Input{
		Now: now,
		Leases: []LeaseRecord{
			{NodeID: "node-a", IP: "192.168.1.60", Hostname: "expired", ExpiresAt: "2026-12-21T11:59:59Z"},
			{NodeID: "node-a", IP: "192.168.1.61", Hostname: "future", ExpiresAt: "2026-12-21T12:00:01Z"},
			{NodeID: "node-a", IP: "192.168.1.62", Hostname: "infinite"},
			{NodeID: "node-a", IP: "192.168.1.63", Hostname: "garbage", ExpiresAt: "not-a-time"},
		},
	})

	if len(result.Addresses) != 3 {
		t.Fatalf("addresses = %+v, want the 3 unexpired leases", result.Addresses)
	}
	if findAddress(result.Addresses, "192.168.1.60", SourceLease) != nil {
		t.Fatalf("expired lease was kept: %+v", result.Addresses)
	}
	if got := skipCount(result.Summary, SkipExpiredLease); got != 1 {
		t.Fatalf("expired-lease skips = %d, want 1", got)
	}
	for _, ip := range []string{"192.168.1.61", "192.168.1.62", "192.168.1.63"} {
		if findAddress(result.Addresses, ip, SourceLease) == nil {
			t.Fatalf("lease %s was dropped: %+v", ip, result.Addresses)
		}
	}
}

func TestBuildLeaseExpiryIsNotFilteredWithoutNow(t *testing.T) {
	// Zero Now means "no expiry filter": the pure core never calls time.Now.
	result := Build(Input{
		Leases: []LeaseRecord{
			{NodeID: "node-a", IP: "192.168.1.60", Hostname: "old", ExpiresAt: "2000-01-01T00:00:00Z"},
		},
	})
	if len(result.Addresses) != 1 {
		t.Fatalf("addresses = %+v, want the lease kept without Now", result.Addresses)
	}
	if got := skipCount(result.Summary, SkipExpiredLease); got != 0 {
		t.Fatalf("expired-lease skips = %d, want 0", got)
	}
}

func TestBuildLeaseSameDeviceAsInterfaceIsSuppressed(t *testing.T) {
	result := Build(Input{
		Nodes: []NodeRecord{{ID: "node-a", Name: "alpha"}},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "eth0", IP: "192.168.1.10/24", MAC: "aa:bb:cc:dd:ee:10"},
		},
		Leases: []LeaseRecord{
			{NodeID: "node-a", IP: "192.168.1.10", MAC: "AA:BB:CC:DD:EE:10", Hostname: "printer"},
		},
	})

	if len(result.Addresses) != 1 {
		t.Fatalf("addresses = %+v, want only the interface", result.Addresses)
	}
	if result.Addresses[0].Source != SourceInterface {
		t.Fatalf("kept address = %+v, want the interface", result.Addresses[0])
	}
	if got := skipCount(result.Summary, SkipSameDevice); got != 1 {
		t.Fatalf("same-device skips = %d, want 1", got)
	}
	if len(result.Conflicts) != 0 {
		t.Fatalf("unexpected conflicts: %+v", result.Conflicts)
	}
}

func TestBuildLeaseInvalidIPIsSkipped(t *testing.T) {
	result := Build(Input{
		Leases: []LeaseRecord{
			{NodeID: "node-a", IP: "not-an-ip", Hostname: "broken"},
			{NodeID: "node-a", IP: "127.0.0.1", Hostname: "loopback"},
		},
	})

	if len(result.Addresses) != 0 {
		t.Fatalf("addresses = %+v, want none", result.Addresses)
	}
	if got := skipCount(result.Summary, SkipInvalidIP); got != 1 {
		t.Fatalf("invalid-ip skips = %d, want 1", got)
	}
	if got := skipCount(result.Summary, SkipLoopback); got != 1 {
		t.Fatalf("loopback skips = %d, want 1", got)
	}
}

func findDevice(devices []DiscoveredDevice, ip string) *DiscoveredDevice {
	for i := range devices {
		if devices[i].IP == ip {
			return &devices[i]
		}
	}
	return nil
}

func discoverySkipCount(summary DiscoverySummary, reason string) int {
	for _, s := range summary.SkippedByReason {
		if s.Reason == reason {
			return s.Count
		}
	}
	return 0
}

func TestBuildDiscoveryReconcilesKnownByIPAndMAC(t *testing.T) {
	result := Build(Input{
		Nodes: []NodeRecord{
			{ID: "node-a", Name: "alpha"},
			{ID: "node-b", Name: "beta"},
		},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "eth0", IP: "192.168.1.10/24", MAC: "aa:bb:cc:dd:ee:01"},
			{NodeID: "node-b", Name: "eth1", IP: "192.168.1.11/24", MAC: "AA:BB:CC:DD:EE:02"},
		},
		Neighbors: []NeighborRecord{
			{NodeID: "node-a", IP: "192.168.1.10", MAC: "aa:bb:cc:dd:ee:01", State: "reachable"},
			{NodeID: "node-a", IP: "192.168.1.99", MAC: "aa:bb:cc:dd:ee:02", State: "stale"},
			{NodeID: "node-a", IP: "192.168.1.50", MAC: "11:22:33:44:55:66", State: "reachable"},
		},
	})

	d := result.Discovery
	if d.Summary.NeighborCount != 3 || d.Summary.KnownCount != 2 {
		t.Fatalf("summary = %+v, want 3 rows and 2 known (by ip and by mac)", d.Summary)
	}
	if d.Summary.UnknownCount != 1 || len(d.UnknownDevices) != 1 {
		t.Fatalf("unknown = %+v", d)
	}
	device := d.UnknownDevices[0]
	if device.IP != "192.168.1.50" || device.MAC != "11:22:33:44:55:66" || device.State != "reachable" {
		t.Fatalf("unknown device = %+v", device)
	}
	if !reflect.DeepEqual(device.SeenBy, []string{"alpha"}) {
		t.Fatalf("seenBy = %v, want [alpha]", device.SeenBy)
	}
}

func TestBuildDiscoveryDedupesUnknownAcrossHosts(t *testing.T) {
	result := Build(Input{
		Nodes: []NodeRecord{
			{ID: "node-a", Name: "alpha"},
			{ID: "node-b", Name: "beta"},
		},
		Neighbors: []NeighborRecord{
			{NodeID: "node-b", IP: "192.168.1.50", MAC: "11:22:33:44:55:66", State: "stale"},
			{NodeID: "node-a", IP: "192.168.1.50", MAC: "11:22:33:44:55:66", State: "reachable"},
			{NodeID: "node-a", IP: "192.168.1.50", MAC: "11:22:33:44:55:66"},
			{NodeID: "node-zzz", IP: "192.168.1.51", MAC: "11:22:33:44:55:67"},
			{NodeID: "node-a", IP: "192.168.1.52", MAC: "11:22:33:44:55:68", State: "reachable"},
			{NodeID: "node-b", IP: "192.168.1.52", MAC: "11:22:33:44:55:68", State: "stale"},
		},
	})

	d := result.Discovery
	if d.Summary.UnknownCount != 3 || len(d.UnknownDevices) != 3 {
		t.Fatalf("unknown = %+v", d)
	}
	merged := findDevice(d.UnknownDevices, "192.168.1.50")
	if merged == nil || !reflect.DeepEqual(merged.SeenBy, []string{"alpha", "beta"}) {
		t.Fatalf("merged device = %+v, want seenBy [alpha beta]", merged)
	}
	if merged.State != "reachable" { // alphabetically first of reachable/stale
		t.Fatalf("state = %q, want reachable", merged.State)
	}
	if fallback := findDevice(d.UnknownDevices, "192.168.1.51"); fallback == nil || !reflect.DeepEqual(fallback.SeenBy, []string{"node-zzz"}) {
		t.Fatalf("fallback device = %+v, want the raw node id", fallback)
	}
	if kept := findDevice(d.UnknownDevices, "192.168.1.52"); kept == nil || kept.State != "reachable" {
		t.Fatalf("device = %+v, want reachable kept over the later stale", kept)
	}
}

func TestBuildDiscoverySkipsUnusableRows(t *testing.T) {
	result := Build(Input{
		Neighbors: []NeighborRecord{
			{NodeID: "node-a", MAC: "aa:bb:cc:dd:ee:01"},
			{NodeID: "node-a", IP: "not-an-ip", MAC: "aa:bb:cc:dd:ee:01"},
			{NodeID: "node-a", IP: "127.0.0.1", MAC: "aa:bb:cc:dd:ee:01"},
			{NodeID: "node-a", IP: "0.0.0.0", MAC: "aa:bb:cc:dd:ee:01"},
			{NodeID: "node-a", IP: "::", MAC: "aa:bb:cc:dd:ee:01"},
			{NodeID: "node-a", IP: "224.0.0.1", MAC: "aa:bb:cc:dd:ee:01"},
			{NodeID: "node-a", IP: "169.254.1.5", MAC: "aa:bb:cc:dd:ee:01"},
			{NodeID: "node-a", IP: "fe80::1", MAC: "aa:bb:cc:dd:ee:01"},
			{NodeID: "node-a", IP: "192.168.1.70", MAC: ""},
			{NodeID: "node-a", IP: "192.168.1.71", MAC: "00:00:00:00:00:00"},
			{NodeID: "node-a", IP: "192.168.1.72", MAC: "not-a-mac"},
		},
	})

	d := result.Discovery
	if d.Summary.NeighborCount != 0 || d.Summary.KnownCount != 0 || d.Summary.UnknownCount != 0 || len(d.UnknownDevices) != 0 {
		t.Fatalf("discovery = %+v, want no valid rows", d)
	}
	if d.Summary.Skipped != 11 {
		t.Fatalf("skipped = %d, want 11: %+v", d.Summary.Skipped, d.Summary.SkippedByReason)
	}
	want := map[string]int{
		SkipEmptyIP:           1,
		SkipInvalidIP:         4, // unparseable, 0.0.0.0, ::, multicast
		SkipLoopback:          1,
		SkipLinkLocal:         2,
		SkipNoHardwareAddress: 3, // empty, placeholder, unparseable
	}
	for reason, count := range want {
		if got := discoverySkipCount(d.Summary, reason); got != count {
			t.Fatalf("skip %q = %d, want %d: %+v", reason, got, count, d.Summary.SkippedByReason)
		}
	}
}

func TestBuildDiscoveryExpiredLeaseDoesNotSuppressNeighbor(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	result := Build(Input{
		Now: now,
		Leases: []LeaseRecord{
			{NodeID: "node-a", IP: "192.168.1.60", MAC: "aa:bb:cc:dd:ee:60", Hostname: "old", ExpiresAt: "2026-12-21T11:59:59Z"},
		},
		Neighbors: []NeighborRecord{
			{NodeID: "node-a", IP: "192.168.1.60", MAC: "aa:bb:cc:dd:ee:60", State: "reachable"},
		},
	})

	if got := skipCount(result.Summary, SkipExpiredLease); got != 1 {
		t.Fatalf("expired-lease skips = %d, want 1", got)
	}
	if result.Discovery.Summary.UnknownCount != 1 || findDevice(result.Discovery.UnknownDevices, "192.168.1.60") == nil {
		t.Fatalf("discovery = %+v, want the neighbor unknown", result.Discovery)
	}
}

func TestBuildDiscoveryCapsUnknownDevices(t *testing.T) {
	rows := make([]NeighborRecord, 0, 201)
	for i := 0; i < 201; i++ {
		rows = append(rows, NeighborRecord{
			NodeID: "node-a",
			IP:     fmt.Sprintf("10.2.%d.%d", i/254, i%254+1),
			MAC:    fmt.Sprintf("02:00:00:00:%02x:%02x", i/256, i%256),
		})
	}
	result := Build(Input{
		Nodes:     []NodeRecord{{ID: "node-a", Name: "alpha"}},
		Neighbors: rows,
	})

	d := result.Discovery
	if d.Summary.NeighborCount != 201 || d.Summary.UnknownCount != 201 || d.Summary.Truncated != 1 {
		t.Fatalf("summary = %+v", d.Summary)
	}
	if len(d.UnknownDevices) != 200 {
		t.Fatalf("devices = %d, want the 200 cap", len(d.UnknownDevices))
	}
	if d.UnknownDevices[0].IP != "10.2.0.1" || d.UnknownDevices[199].IP != "10.2.0.200" {
		t.Fatalf("kept range = %s..%s", d.UnknownDevices[0].IP, d.UnknownDevices[199].IP)
	}
}

func TestBuildDiscoveryOrdersDeterministically(t *testing.T) {
	rows := []NeighborRecord{
		{NodeID: "node-a", IP: "2001:db8::2", MAC: "aa:bb:cc:dd:ee:02"},
		{NodeID: "node-b", IP: "10.0.0.2", MAC: "aa:bb:cc:dd:ee:03"},
		{NodeID: "node-a", IP: "10.0.0.1", MAC: "aa:bb:cc:dd:ee:04"},
		{NodeID: "node-b", IP: "10.0.0.1", MAC: "aa:bb:cc:dd:ee:01"},
		{NodeID: "node-a", IP: "2001:db8::1", MAC: "aa:bb:cc:dd:ee:05"},
	}
	in := Input{
		Nodes:     []NodeRecord{{ID: "node-a", Name: "alpha"}, {ID: "node-b", Name: "beta"}},
		Neighbors: rows,
	}
	first := Build(in)

	reversed := append([]NeighborRecord(nil), rows...)
	for i, j := 0, len(reversed)-1; i < j; i, j = i+1, j-1 {
		reversed[i], reversed[j] = reversed[j], reversed[i]
	}
	in.Neighbors = reversed
	second := Build(in)

	if !reflect.DeepEqual(first.Discovery, second.Discovery) {
		t.Fatalf("discovery is not deterministic:\n%+v\n%+v", first.Discovery, second.Discovery)
	}
	want := []string{"10.0.0.1", "10.0.0.1", "10.0.0.2", "2001:db8::1", "2001:db8::2"}
	got := make([]string, 0, len(first.Discovery.UnknownDevices))
	for _, d := range first.Discovery.UnknownDevices {
		got = append(got, d.IP)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("device order = %v, want %v", got, want)
	}
}

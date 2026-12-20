package ipam

import (
	"net"
	"reflect"
	"strings"
	"testing"
)

// TestParsePrefixRejectsZoneWithoutLaterSlash covers ipam.go:322-323: the zone
// marker follows the only slash, so stripping it would leave no prefix
// separator and the address contributes no subnet.
func TestParsePrefixRejectsZoneWithoutLaterSlash(t *testing.T) {
	if got := parsePrefix("10.0.0.1/24%eth0"); got != nil {
		t.Fatalf("parsePrefix(10.0.0.1/24%%eth0) = %v, want nil", got)
	}
	// The zone-before-prefix form still parses, so only the zone-after-slash
	// shape is rejected.
	if got := parsePrefix("2001:db8::1%eth0/64"); got == nil || got.String() != "2001:db8::/64" {
		t.Fatalf("parsePrefix(2001:db8::1%%eth0/64) = %v, want 2001:db8::/64", got)
	}
}

// TestParsePrefixRejectsInvalidCIDR covers ipam.go:329-330: a string with a
// slash that is not a CIDR address yields no subnet.
func TestParsePrefixRejectsInvalidCIDR(t *testing.T) {
	if got := parsePrefix("not-an-ip/24"); got != nil {
		t.Fatalf("parsePrefix(not-an-ip/24) = %v, want nil", got)
	}
}

// TestComparePrefixOrdersIPv4BeforeIPv6 covers ipam.go:400-401: the family
// tiebreak returns -1 when the first prefix is IPv4 and the second IPv6.
func TestComparePrefixOrdersIPv4BeforeIPv6(t *testing.T) {
	_, v4, err := net.ParseCIDR("10.0.0.0/24")
	if err != nil {
		t.Fatal(err)
	}
	_, v6, err := net.ParseCIDR("2001:db8::/64")
	if err != nil {
		t.Fatal(err)
	}
	if got := comparePrefix(v4, v6); got != -1 {
		t.Fatalf("comparePrefix(ipv4, ipv6) = %d, want -1", got)
	}
	if got := comparePrefix(v6, v4); got != 1 {
		t.Fatalf("comparePrefix(ipv6, ipv4) = %d, want 1", got)
	}
}

// TestDetectConflictsSortsKindThenValue covers ipam.go:443-446: the sort
// comparator's kind tiebreak and its same-kind value ordering. Two IP
// conflicts and one MAC conflict force both branches.
func TestDetectConflictsSortsKindThenValue(t *testing.T) {
	mac := "aa:aa:aa:aa:aa:01"
	conflicts := detectConflicts([]Address{
		{IP: "10.0.0.2", Owner: "alpha"},
		{IP: "10.0.0.2", Owner: "beta"},
		{IP: "10.0.0.1", Owner: "alpha"},
		{IP: "10.0.0.1", Owner: "beta"},
		{IP: "10.0.0.3", Owner: "alpha", MAC: mac},
		{IP: "10.0.0.4", Owner: "beta", MAC: mac},
	})

	got := make([]string, 0, len(conflicts))
	for _, c := range conflicts {
		got = append(got, c.Kind+" "+c.Value)
	}
	want := []string{"ip 10.0.0.1", "ip 10.0.0.2", "mac " + mac}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("conflict order = %v, want %v", got, want)
	}
}

// TestDistinctOwnersFallsBackToNodeID covers ipam.go:457-458: an entry with no
// owner contributes its node ID, deduplicated and sorted.
func TestDistinctOwnersFallsBackToNodeID(t *testing.T) {
	owners := distinctOwners([]Address{
		{IP: "10.0.0.1", NodeID: "node-b"},
		{IP: "10.0.0.1", NodeID: "node-a"},
		{IP: "10.0.0.1", NodeID: "node-b"},
	})
	if want := []string{"node-a", "node-b"}; !reflect.DeepEqual(owners, want) {
		t.Fatalf("owners = %v, want %v", owners, want)
	}
}

// TestSortAddressesBreaksTiesByInterfaceThenMAC covers ipam.go:538-541: two
// addresses equal through owner sort by interface, then by MAC.
func TestSortAddressesBreaksTiesByInterfaceThenMAC(t *testing.T) {
	macA := "aa:aa:aa:aa:aa:01"
	macB := "aa:aa:aa:aa:aa:02"
	macC := "aa:aa:aa:aa:aa:03"
	addresses := []Address{
		{IP: "10.0.0.1", Source: SourceHost, Owner: "alpha", Interface: "eth0", MAC: macB},
		{IP: "10.0.0.1", Source: SourceHost, Owner: "alpha", Interface: "eth0", MAC: macA},
		{IP: "10.0.0.1", Source: SourceHost, Owner: "alpha", Interface: "eth1", MAC: macC},
	}
	sortAddresses(addresses)

	got := make([]string, 0, len(addresses))
	for _, a := range addresses {
		got = append(got, a.Interface+" "+a.MAC)
	}
	want := []string{"eth0 " + macA, "eth0 " + macB, "eth1 " + macC}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("address order = %v, want %v", got, want)
	}
}

// TestCompareIPFallsBackToStringsCompare covers ipam.go:548-549: an unparsable
// address on either side falls back to lexical ordering without panicking.
func TestCompareIPFallsBackToStringsCompare(t *testing.T) {
	for _, tc := range [][2]string{
		{"zzz", "10.0.0.1"},
		{"10.0.0.1", "zzz"},
	} {
		got := compareIP(tc[0], tc[1])
		want := strings.Compare(tc[0], tc[1])
		if got != want {
			t.Fatalf("compareIP(%q, %q) = %d, want %d", tc[0], tc[1], got, want)
		}
	}
}

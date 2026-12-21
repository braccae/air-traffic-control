package ipam

import (
	"reflect"
	"testing"
)

// TestVLANHintRules pins the interface-name heuristics: trailing dot suffix,
// case-insensitive vlan prefix, the 1..4094 range and the fallbacks.
func TestVLANHintRules(t *testing.T) {
	cases := []struct {
		name string
		want int
	}{
		{"", 0},          // no name
		{"eth0", 0},      // no marker
		{"vlan", 0},      // prefix without an id
		{"vlanx", 0},     // non-numeric id
		{"eth0.wan", 0},  // non-numeric dot suffix
		{"eth0.", 0},     // empty dot suffix
		{"eth0.10", 10},  // dot suffix
		{"vmbr0.20", 20}, // dot suffix on a bridge
		{"VLAN30", 30},   // case-insensitive prefix
		{"vlan30", 30},
		{" vlan30 ", 30},  // surrounding space is ignored
		{"vlan30.20", 20}, // the trailing dot suffix wins
		{"vlan30.wan", 0}, // invalid dot suffix falls through to the prefix
		{"eth0.5000", 0},  // out of the 802.1Q range
		{"eth0.0", 0},
		{"vlan4094", 4094}, // upper bound is inclusive
		{"vlan4095", 0},
		{"vlan99999999999999999999", 0}, // digits overflow int
	}
	for _, tc := range cases {
		if got := vlanHint(tc.name); got != tc.want {
			t.Fatalf("vlanHint(%q) = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// TestSegmentIndexLookupWithoutAddress covers the defensive nil parse: no
// address, no segment.
func TestSegmentIndexLookupWithoutAddress(t *testing.T) {
	index := buildSegmentIndex(nil)
	if segment, vlan := index.lookup("not-an-ip"); segment != "" || vlan != 0 {
		t.Fatalf("lookup(not-an-ip) = %q, %d, want empty", segment, vlan)
	}
}

// TestBuildDiscoverySegmentFromDotSuffix: eth0.10 on 10.0.10.0/24 gives the
// device that segment and VLAN 10.
func TestBuildDiscoverySegmentFromDotSuffix(t *testing.T) {
	result := Build(Input{
		Interfaces: []InterfaceRecord{{NodeID: "node-a", Name: "eth0.10", IP: "10.0.10.1/24"}},
		Neighbors:  []NeighborRecord{{NodeID: "node-a", IP: "10.0.10.9", MAC: "aa:bb:cc:dd:ee:09"}},
	})

	device := findDevice(result.Discovery.UnknownDevices, "10.0.10.9")
	if device == nil || device.Segment != "10.0.10.0/24" || device.VLAN != 10 {
		t.Fatalf("device = %+v, want segment 10.0.10.0/24 vlan 10", device)
	}
}

// TestBuildDiscoverySegmentFromVLANPrefix: a vlan30 interface on 10.0.30.0/24
// gives VLAN 30.
func TestBuildDiscoverySegmentFromVLANPrefix(t *testing.T) {
	result := Build(Input{
		Interfaces: []InterfaceRecord{{NodeID: "node-a", Name: "vlan30", IP: "10.0.30.1/24"}},
		Neighbors:  []NeighborRecord{{NodeID: "node-a", IP: "10.0.30.9", MAC: "aa:bb:cc:dd:ee:09"}},
	})

	device := findDevice(result.Discovery.UnknownDevices, "10.0.30.9")
	if device == nil || device.Segment != "10.0.30.0/24" || device.VLAN != 30 {
		t.Fatalf("device = %+v, want segment 10.0.30.0/24 vlan 30", device)
	}
}

// TestBuildDiscoveryIgnoresOutOfRangeVLANHints: out-of-range, non-numeric and
// absent hints leave VLAN empty while the segment still applies.
func TestBuildDiscoveryIgnoresOutOfRangeVLANHints(t *testing.T) {
	result := Build(Input{
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "eth0.5000", IP: "10.0.50.1/24"},
			{NodeID: "node-a", Name: "eth0.0", IP: "10.0.60.1/24"},
			{NodeID: "node-a", Name: "eth0.wan", IP: "10.0.70.1/24"},
			{NodeID: "node-a", Name: "eth0", IP: "10.0.80.1/24"},
		},
		Neighbors: []NeighborRecord{
			{NodeID: "node-a", IP: "10.0.50.9", MAC: "aa:bb:cc:dd:ee:51"},
			{NodeID: "node-a", IP: "10.0.60.9", MAC: "aa:bb:cc:dd:ee:61"},
			{NodeID: "node-a", IP: "10.0.70.9", MAC: "aa:bb:cc:dd:ee:71"},
			{NodeID: "node-a", IP: "10.0.80.9", MAC: "aa:bb:cc:dd:ee:81"},
		},
	})

	for _, tc := range []struct{ ip, segment string }{
		{"10.0.50.9", "10.0.50.0/24"},
		{"10.0.60.9", "10.0.60.0/24"},
		{"10.0.70.9", "10.0.70.0/24"},
		{"10.0.80.9", "10.0.80.0/24"},
	} {
		device := findDevice(result.Discovery.UnknownDevices, tc.ip)
		if device == nil || device.Segment != tc.segment || device.VLAN != 0 {
			t.Fatalf("device %s = %+v, want segment %s and no vlan", tc.ip, device, tc.segment)
		}
	}
}

// TestBuildDiscoverySmallestVLANHintWins: two interfaces on one prefix with
// hints 20 and 10 resolve to 10 in either input order; a prefix first seen
// without a hint is still filled by a later one.
func TestBuildDiscoverySmallestVLANHintWins(t *testing.T) {
	interfaces := []InterfaceRecord{
		{NodeID: "node-a", Name: "eth0.20", IP: "10.0.70.1/24"},
		{NodeID: "node-a", Name: "eth0.10", IP: "10.0.70.2/24"},
		{NodeID: "node-a", Name: "eth0", IP: "10.0.70.3/24"},
		{NodeID: "node-a", Name: "eth0", IP: "10.0.71.1/24"},
		{NodeID: "node-a", Name: "eth0.30", IP: "10.0.71.2/24"},
	}
	neighbors := []NeighborRecord{
		{NodeID: "node-a", IP: "10.0.70.9", MAC: "aa:bb:cc:dd:ee:79"},
		{NodeID: "node-a", IP: "10.0.71.9", MAC: "aa:bb:cc:dd:ee:89"},
	}
	reversed := make([]InterfaceRecord, 0, len(interfaces))
	for i := len(interfaces) - 1; i >= 0; i-- {
		reversed = append(reversed, interfaces[i])
	}

	for name, list := range map[string][]InterfaceRecord{"forward": interfaces, "reversed": reversed} {
		result := Build(Input{Interfaces: list, Neighbors: neighbors})
		if device := findDevice(result.Discovery.UnknownDevices, "10.0.70.9"); device == nil || device.VLAN != 10 || device.Segment != "10.0.70.0/24" {
			t.Fatalf("%s: device = %+v, want vlan 10 on 10.0.70.0/24", name, device)
		}
		if device := findDevice(result.Discovery.UnknownDevices, "10.0.71.9"); device == nil || device.VLAN != 30 || device.Segment != "10.0.71.0/24" {
			t.Fatalf("%s: device = %+v, want vlan 30 on 10.0.71.0/24", name, device)
		}
	}
}

// TestBuildDiscoveryLongestPrefixMatch: the /24 beats the /16, and the VLAN
// comes from an interface in the matched prefix, not from another one.
func TestBuildDiscoveryLongestPrefixMatch(t *testing.T) {
	result := Build(Input{
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "eth0.99", IP: "10.0.0.1/16"},
			{NodeID: "node-a", Name: "eth0.10", IP: "10.0.10.1/24"},
			{NodeID: "node-a", Name: "eth1", IP: "10.0.20.1/24"},
		},
		Neighbors: []NeighborRecord{
			{NodeID: "node-a", IP: "10.0.10.5", MAC: "aa:bb:cc:dd:ee:05"},
			{NodeID: "node-a", IP: "10.0.20.5", MAC: "aa:bb:cc:dd:ee:25"},
			{NodeID: "node-a", IP: "10.0.99.5", MAC: "aa:bb:cc:dd:ee:95"},
		},
	})

	if device := findDevice(result.Discovery.UnknownDevices, "10.0.10.5"); device == nil || device.Segment != "10.0.10.0/24" || device.VLAN != 10 {
		t.Fatalf("device = %+v, want the /24 and vlan 10", device)
	}
	if device := findDevice(result.Discovery.UnknownDevices, "10.0.20.5"); device == nil || device.Segment != "10.0.20.0/24" || device.VLAN != 0 {
		t.Fatalf("device = %+v, want the other /24 without a vlan", device)
	}
	if device := findDevice(result.Discovery.UnknownDevices, "10.0.99.5"); device == nil || device.Segment != "10.0.0.0/16" || device.VLAN != 99 {
		t.Fatalf("device = %+v, want the /16 fallback and vlan 99", device)
	}
}

// TestBuildDiscoveryIPv6Segment: an IPv6 device is matched by an IPv6 prefix.
func TestBuildDiscoveryIPv6Segment(t *testing.T) {
	result := Build(Input{
		Interfaces: []InterfaceRecord{{NodeID: "node-a", Name: "vlan40", IP: "fd00::1/64"}},
		Neighbors:  []NeighborRecord{{NodeID: "node-a", IP: "fd00::9", MAC: "aa:bb:cc:dd:ee:09"}},
	})

	device := findDevice(result.Discovery.UnknownDevices, "fd00::9")
	if device == nil || device.Segment != "fd00::/64" || device.VLAN != 40 {
		t.Fatalf("device = %+v, want segment fd00::/64 vlan 40", device)
	}
}

// TestBuildDiscoveryNoSegmentMatch: an address outside every interface prefix
// keeps both fields empty; an interface without a prefix contributes nothing.
func TestBuildDiscoveryNoSegmentMatch(t *testing.T) {
	result := Build(Input{
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "lo", IP: "127.0.0.1"},
			{NodeID: "node-a", Name: "eth0.10", IP: "10.0.0.1/24"},
		},
		Neighbors: []NeighborRecord{{NodeID: "node-a", IP: "192.168.1.9", MAC: "aa:bb:cc:dd:ee:09"}},
	})

	device := findDevice(result.Discovery.UnknownDevices, "192.168.1.9")
	if device == nil || device.Segment != "" || device.VLAN != 0 {
		t.Fatalf("device = %+v, want no segment and no vlan", device)
	}
}

// TestBuildDiscoverySegmentDoesNotChangeOrder: segment assignment happens
// before ordering but does not alter it; the summary stays unchanged too.
func TestBuildDiscoverySegmentDoesNotChangeOrder(t *testing.T) {
	result := Build(Input{
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "eth0.30", IP: "10.0.30.1/24"},
			{NodeID: "node-a", Name: "eth0.10", IP: "10.0.10.1/24"},
		},
		Neighbors: []NeighborRecord{
			{NodeID: "node-a", IP: "10.0.30.9", MAC: "aa:bb:cc:dd:ee:39"},
			{NodeID: "node-a", IP: "10.0.10.9", MAC: "aa:bb:cc:dd:ee:19"},
		},
	})

	got := make([]string, 0, len(result.Discovery.UnknownDevices))
	for _, device := range result.Discovery.UnknownDevices {
		got = append(got, device.IP)
	}
	if want := []string{"10.0.10.9", "10.0.30.9"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("device order = %v, want %v", got, want)
	}
	if result.Discovery.Summary.UnknownCount != 2 || result.Discovery.Summary.Truncated != 0 || result.Discovery.Summary.Skipped != 0 {
		t.Fatalf("summary = %+v, want two unknown and nothing skipped", result.Discovery.Summary)
	}
}

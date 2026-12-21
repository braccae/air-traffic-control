package ipam

import (
	"fmt"
	"reflect"
	"testing"
)

// lldpNodes is the two-host fixture most LLDP tests report from.
func lldpNodes() []NodeRecord {
	return []NodeRecord{
		{ID: "node-a", Name: "alpha"},
		{ID: "node-b", Name: "beta"},
	}
}

func TestBuildDiscoveryLLDPOnlyDevice(t *testing.T) {
	result := Build(Input{
		Nodes: []NodeRecord{{ID: "node-a", Name: "noodle"}},
		LLDP: []LLDPRecord{
			{NodeID: "node-a", MgmtIPs: []string{"10.0.0.9"}, SystemName: "switch-1", PortID: "Gi0/12"},
		},
	})

	d := result.Discovery
	if d.Summary.LLDPCount != 1 || d.Summary.UnknownCount != 1 || len(d.UnknownDevices) != 1 {
		t.Fatalf("discovery = %+v, want one LLDP-only device", d)
	}
	want := DiscoveredDevice{
		IP:         "10.0.0.9",
		SystemName: "switch-1",
		Port:       "Gi0/12",
		SeenBy:     []string{"noodle"},
	}
	if !reflect.DeepEqual(d.UnknownDevices[0], want) {
		t.Fatalf("device = %+v, want %+v", d.UnknownDevices[0], want)
	}
	if d.Summary.LLDPKnownCount != 0 || d.Summary.LLDPMergedCount != 0 || d.Summary.NeighborCount != 0 {
		t.Fatalf("summary = %+v", d.Summary)
	}
}

func TestBuildDiscoveryLLDPKnownByManagementIP(t *testing.T) {
	result := Build(Input{
		Nodes: []NodeRecord{{ID: "node-a", Name: "alpha"}},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "eth0", IP: "10.0.0.9/24", MAC: "aa:bb:cc:dd:ee:01"},
		},
		LLDP: []LLDPRecord{
			{NodeID: "node-a", MgmtIPs: []string{"10.0.0.9"}, SystemName: "known-by-ip"},
		},
	})

	d := result.Discovery
	if d.Summary.LLDPCount != 1 || d.Summary.LLDPKnownCount != 1 {
		t.Fatalf("summary = %+v, want one known LLDP row", d.Summary)
	}
	if d.Summary.UnknownCount != 0 || len(d.UnknownDevices) != 0 {
		t.Fatalf("unknown = %+v, want none", d.UnknownDevices)
	}
}

func TestBuildDiscoveryLLDPKnownByChassisMAC(t *testing.T) {
	result := Build(Input{
		Nodes: []NodeRecord{{ID: "node-a", Name: "alpha"}},
		Interfaces: []InterfaceRecord{
			{NodeID: "node-a", Name: "eth0", IP: "10.0.0.9/24", MAC: "AA:BB:CC:DD:EE:01"},
		},
		// No management IP: the chassis MAC alone is attributable.
		LLDP: []LLDPRecord{
			{NodeID: "node-a", ChassisID: "aa:bb:cc:dd:ee:01", SystemName: "known-by-mac"},
		},
	})

	d := result.Discovery
	if d.Summary.LLDPCount != 1 || d.Summary.LLDPKnownCount != 1 {
		t.Fatalf("summary = %+v, want one known LLDP row", d.Summary)
	}
	if len(d.UnknownDevices) != 0 {
		t.Fatalf("unknown = %+v, want none", d.UnknownDevices)
	}
}

func TestBuildDiscoveryLLDPMergesIntoARPDeviceByIP(t *testing.T) {
	result := Build(Input{
		Nodes: lldpNodes(),
		Neighbors: []NeighborRecord{
			{NodeID: "node-a", IP: "192.168.1.50", MAC: "11:22:33:44:55:66", State: "reachable"},
		},
		LLDP: []LLDPRecord{
			{NodeID: "node-b", MgmtIPs: []string{"192.168.1.50"}, ChassisID: "aa:bb:cc:dd:ee:99", SystemName: "switch-2", PortID: "Gi0/1"},
		},
	})

	d := result.Discovery
	if d.Summary.UnknownCount != 1 || len(d.UnknownDevices) != 1 || d.Summary.LLDPMergedCount != 1 {
		t.Fatalf("discovery = %+v, want one merged device", d)
	}
	device := d.UnknownDevices[0]
	if device.IP != "192.168.1.50" || device.MAC != "11:22:33:44:55:66" {
		t.Fatalf("device = %+v, want the ARP address and MAC kept", device)
	}
	if device.SystemName != "switch-2" || device.Port != "Gi0/1" || device.State != "reachable" {
		t.Fatalf("device = %+v, want the LLDP identity merged", device)
	}
	if !reflect.DeepEqual(device.SeenBy, []string{"alpha", "beta"}) {
		t.Fatalf("seenBy = %v, want [alpha beta]", device.SeenBy)
	}
}

func TestBuildDiscoveryLLDPMergesIntoARPDeviceByMAC(t *testing.T) {
	result := Build(Input{
		Nodes: lldpNodes(),
		Neighbors: []NeighborRecord{
			{NodeID: "node-a", IP: "192.168.1.50", MAC: "11:22:33:44:55:66"},
		},
		LLDP: []LLDPRecord{
			{NodeID: "node-b", MgmtIPs: []string{"192.168.1.90"}, ChassisID: "11:22:33:44:55:66", SystemName: "switch-3"},
		},
	})

	d := result.Discovery
	if d.Summary.UnknownCount != 1 || len(d.UnknownDevices) != 1 || d.Summary.LLDPMergedCount != 1 {
		t.Fatalf("discovery = %+v, want the LLDP row merged by MAC", d)
	}
	device := d.UnknownDevices[0]
	if device.IP != "192.168.1.50" || device.SystemName != "switch-3" {
		t.Fatalf("device = %+v, want the ARP device enriched", device)
	}
	if !reflect.DeepEqual(device.SeenBy, []string{"alpha", "beta"}) {
		t.Fatalf("seenBy = %v, want [alpha beta]", device.SeenBy)
	}
}

func TestBuildDiscoveryLLDPChassisOnlyMergesByMAC(t *testing.T) {
	result := Build(Input{
		Nodes: lldpNodes(),
		Neighbors: []NeighborRecord{
			{NodeID: "node-a", IP: "192.168.1.50", MAC: "11:22:33:44:55:66"},
		},
		// No management IP: the chassis MAC is attributable to the ARP device.
		LLDP: []LLDPRecord{
			{NodeID: "node-b", ChassisID: "11:22:33:44:55:66", PortID: "Gi0/9"},
		},
	})

	d := result.Discovery
	if d.Summary.LLDPCount != 1 || d.Summary.LLDPMergedCount != 1 || len(d.UnknownDevices) != 1 {
		t.Fatalf("discovery = %+v, want one merged device", d)
	}
	if device := d.UnknownDevices[0]; device.Port != "Gi0/9" || !reflect.DeepEqual(device.SeenBy, []string{"alpha", "beta"}) {
		t.Fatalf("device = %+v", device)
	}
}

func TestBuildDiscoveryLLDPMergesRowsForOneIPDeterministically(t *testing.T) {
	rows := []LLDPRecord{
		{NodeID: "node-b", MgmtIPs: []string{"10.0.0.9"}, SystemName: "zeta", PortID: "Gi0/2"},
		{NodeID: "node-a", MgmtIPs: []string{"10.0.0.9"}, SystemName: "alpha", PortID: "Gi0/1"},
	}
	in := Input{Nodes: lldpNodes(), LLDP: rows}
	first := Build(in)

	in.LLDP = []LLDPRecord{rows[1], rows[0]}
	second := Build(in)

	if !reflect.DeepEqual(first.Discovery, second.Discovery) {
		t.Fatalf("discovery is not deterministic:\n%+v\n%+v", first.Discovery, second.Discovery)
	}
	d := first.Discovery
	if d.Summary.UnknownCount != 1 || len(d.UnknownDevices) != 1 || d.Summary.LLDPMergedCount != 1 {
		t.Fatalf("discovery = %+v, want one device", d)
	}
	device := d.UnknownDevices[0]
	if device.SystemName != "alpha" || device.Port != "Gi0/1" {
		t.Fatalf("device = %+v, want the lexicographically lower identity", device)
	}
	if !reflect.DeepEqual(device.SeenBy, []string{"alpha", "beta"}) {
		t.Fatalf("seenBy = %v, want [alpha beta]", device.SeenBy)
	}
}

func TestBuildDiscoveryLLDPSkipsRowsWithoutIdentity(t *testing.T) {
	result := Build(Input{
		Nodes: lldpNodes(),
		LLDP: []LLDPRecord{
			// A name-like chassis id is not a MAC and there is no mgmt IP.
			{NodeID: "node-a", ChassisID: "switch-1", SystemName: "switch-1"},
			// An unknown real MAC without a management IP identifies nothing.
			{NodeID: "node-a", ChassisID: "aa:bb:cc:dd:ee:99"},
		},
	})

	d := result.Discovery
	if d.Summary.LLDPCount != 0 || len(d.UnknownDevices) != 0 {
		t.Fatalf("discovery = %+v, want no usable rows", d)
	}
	if got := discoverySkipCount(d.Summary, SkipNoLLDPIdentity); got != 2 {
		t.Fatalf("no-lldp-identity skips = %d, want 2: %+v", got, d.Summary.SkippedByReason)
	}
}

func TestBuildDiscoveryLLDPUnusableManagementIPs(t *testing.T) {
	result := Build(Input{
		Nodes: lldpNodes(),
		LLDP: []LLDPRecord{
			{NodeID: "node-a", MgmtIPs: []string{"127.0.0.1"}},
			{NodeID: "node-a", MgmtIPs: []string{"169.254.1.5"}},
			{NodeID: "node-a", MgmtIPs: []string{"fe80::1"}},
			{NodeID: "node-a", MgmtIPs: []string{"224.0.0.1"}},
			{NodeID: "node-a", MgmtIPs: []string{"0.0.0.0", "::"}},
			{NodeID: "node-a", MgmtIPs: []string{"not-an-ip"}},
			{NodeID: "node-a", MgmtIPs: []string{"127.0.0.1", "10.0.0.9"}}, // one usable survives
		},
	})

	d := result.Discovery
	if d.Summary.LLDPCount != 1 || len(d.UnknownDevices) != 1 || d.UnknownDevices[0].IP != "10.0.0.9" {
		t.Fatalf("discovery = %+v, want only the row with one usable IP", d)
	}
	if got := discoverySkipCount(d.Summary, SkipNoLLDPIdentity); got != 6 {
		t.Fatalf("no-lldp-identity skips = %d, want 6: %+v", got, d.Summary.SkippedByReason)
	}
}

func TestBuildDiscoveryLLDPPrefersIPv4(t *testing.T) {
	result := Build(Input{
		Nodes: lldpNodes(),
		LLDP: []LLDPRecord{
			{NodeID: "node-a", MgmtIPs: []string{"2001:db8::5", "10.0.0.9", "10.0.0.9"}}, // repeated IP collapses
			{NodeID: "node-a", MgmtIPs: []string{"2001:db8::6"}},
		},
	})

	d := result.Discovery
	if len(d.UnknownDevices) != 2 {
		t.Fatalf("devices = %+v, want two", d.UnknownDevices)
	}
	if findDevice(d.UnknownDevices, "10.0.0.9") == nil {
		t.Fatalf("IPv4 was not preferred: %+v", d.UnknownDevices)
	}
	if findDevice(d.UnknownDevices, "2001:db8::6") == nil {
		t.Fatalf("IPv6-only row missing: %+v", d.UnknownDevices)
	}
}

func TestBuildDiscoveryLLDPRespectsUnknownDeviceCap(t *testing.T) {
	neighbors := make([]NeighborRecord, 0, 120)
	for i := 0; i < 120; i++ {
		neighbors = append(neighbors, NeighborRecord{
			NodeID: "node-a",
			IP:     fmt.Sprintf("10.2.%d.%d", i/254, i%254+1),
			MAC:    fmt.Sprintf("02:00:00:00:%02x:%02x", i/256, i%256),
		})
	}
	lldp := make([]LLDPRecord, 0, 90)
	for i := 0; i < 90; i++ {
		lldp = append(lldp, LLDPRecord{
			NodeID:     "node-a",
			MgmtIPs:    []string{fmt.Sprintf("10.3.%d.%d", i/254, i%254+1)},
			SystemName: fmt.Sprintf("switch-%d", i),
		})
	}
	result := Build(Input{
		Nodes:     []NodeRecord{{ID: "node-a", Name: "alpha"}},
		Neighbors: neighbors,
		LLDP:      lldp,
	})

	d := result.Discovery
	if d.Summary.UnknownCount != 210 || d.Summary.Truncated != 10 || len(d.UnknownDevices) != maxUnknownDevices {
		t.Fatalf("summary = %+v, devices = %d", d.Summary, len(d.UnknownDevices))
	}
	if d.Summary.LLDPCount != 90 {
		t.Fatalf("lldpCount = %d, want 90", d.Summary.LLDPCount)
	}
}

func TestBuildDiscoveryLLDPChassisPlaceholderIsNotAMAC(t *testing.T) {
	result := Build(Input{
		Nodes: lldpNodes(),
		LLDP: []LLDPRecord{
			{NodeID: "node-a", ChassisID: "00:00:00:00:00:00", MgmtIPs: []string{"10.0.0.9"}},
		},
	})

	device := result.Discovery.UnknownDevices[0]
	if device.MAC != "" {
		t.Fatalf("device = %+v, want the placeholder chassis dropped", device)
	}
}

func TestBuildDiscoveryLLDPMergesByCreatedDeviceMAC(t *testing.T) {
	result := Build(Input{
		Nodes: lldpNodes(),
		LLDP: []LLDPRecord{
			{NodeID: "node-a", ChassisID: "aa:bb:cc:dd:ee:99", MgmtIPs: []string{"10.0.0.9"}},
			{NodeID: "node-b", ChassisID: "aa:bb:cc:dd:ee:99", MgmtIPs: []string{"10.0.0.10"}},
		},
	})

	d := result.Discovery
	if d.Summary.UnknownCount != 1 || len(d.UnknownDevices) != 1 || d.Summary.LLDPMergedCount != 1 {
		t.Fatalf("discovery = %+v, want the second row merged by chassis MAC", d)
	}
	device := d.UnknownDevices[0]
	if device.IP != "10.0.0.9" || device.MAC != "aa:bb:cc:dd:ee:99" {
		t.Fatalf("device = %+v", device)
	}
	if !reflect.DeepEqual(device.SeenBy, []string{"alpha", "beta"}) {
		t.Fatalf("seenBy = %v, want [alpha beta]", device.SeenBy)
	}
}

func TestBuildDiscoveryARPOnlyDeviceKeepsShape(t *testing.T) {
	result := Build(Input{
		Nodes: lldpNodes(),
		Neighbors: []NeighborRecord{
			{NodeID: "node-a", IP: "192.168.1.50", MAC: "11:22:33:44:55:66", State: "stale"},
		},
	})

	device := result.Discovery.UnknownDevices[0]
	if device.SystemName != "" || device.Port != "" {
		t.Fatalf("ARP-only device = %+v, want empty systemName/port", device)
	}
	if result.Discovery.Summary.LLDPCount != 0 {
		t.Fatalf("lldpCount = %d, want 0", result.Discovery.Summary.LLDPCount)
	}
}

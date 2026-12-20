package neighbors

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// TestReadTruncatedNeighborsWarns covers the neighbor row cap warning: more
// valid ARP/NDP rows than maxNeighborRows still yields a capped inventory and
// a warning instead of an error.
func TestReadTruncatedNeighborsWarns(t *testing.T) {
	rows := make([]string, 0, maxNeighborRows+1)
	for i := 0; i < maxNeighborRows+1; i++ {
		rows = append(rows, fmt.Sprintf(
			`{"dst":"10.0.%d.%d","dev":"eth0","lladdr":"aa:bb:cc:dd:ee:ff","family":"inet","state":["REACHABLE"]}`,
			i/250, i%250))
	}
	r := &fakeRunner{fn: func(_ context.Context, cmd string) (string, error) {
		switch cmd {
		case neighborsCommand:
			return "[" + strings.Join(rows, ",") + "]", nil
		case lldpProbeCommand:
			return "/usr/sbin/lldpctl", nil
		case lldpCommand:
			return "", nil
		}
		return "", nil
	}}

	got, err := New().Read(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	inv := got.(Inventory)
	if len(inv.Neighbors) != maxNeighborRows {
		t.Fatalf("neighbors = %d, want capped %d", len(inv.Neighbors), maxNeighborRows)
	}
	want := fmt.Sprintf("ip neigh: neighbor rows truncated at %d", maxNeighborRows)
	if len(inv.Warnings) != 1 || inv.Warnings[0] != want {
		t.Errorf("warnings = %v, want %q", inv.Warnings, want)
	}
}

// TestReadLLDPCommandFailureWarns covers lldpctl failing with empty stdout:
// the inventory is still returned with a warning and a nil error.
func TestReadLLDPCommandFailureWarns(t *testing.T) {
	r := &fakeRunner{fn: func(_ context.Context, cmd string) (string, error) {
		switch cmd {
		case neighborsCommand:
			return `[]`, nil
		case lldpProbeCommand:
			return "/usr/sbin/lldpctl", nil
		case lldpCommand:
			return "", errors.New("lldpctl exploded")
		}
		return "", nil
	}}

	got, err := New().Read(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	inv := got.(Inventory)
	if len(inv.Warnings) != 1 || inv.Warnings[0] != "lldpctl: lldpctl exploded" {
		t.Errorf("warnings = %v", inv.Warnings)
	}
	if len(inv.LLDP) != 0 {
		t.Errorf("lldp = %+v, want none", inv.LLDP)
	}
}

// TestReadTruncatedLLDPWarns covers the LLDP row cap warning.
func TestReadTruncatedLLDPWarns(t *testing.T) {
	entries := make([]string, 0, maxLLDPRows+1)
	for i := 0; i < maxLLDPRows+1; i++ {
		entries = append(entries, fmt.Sprintf(
			`{"chassis":{"id":{"value":"c-%04d"},"name":{"value":"switch-%04d"}},"port":{"id":"p-%04d"}}`,
			i, i, i))
	}
	payload := `{"lldp":{"interface":{"eth0":[` + strings.Join(entries, ",") + `]}}}`
	r := &fakeRunner{fn: func(_ context.Context, cmd string) (string, error) {
		switch cmd {
		case neighborsCommand:
			return `[]`, nil
		case lldpProbeCommand:
			return "/usr/sbin/lldpctl", nil
		case lldpCommand:
			return payload, nil
		}
		return "", nil
	}}

	got, err := New().Read(context.Background(), r, linuxFacts())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	inv := got.(Inventory)
	if len(inv.LLDP) != maxLLDPRows {
		t.Fatalf("lldp = %d, want capped %d", len(inv.LLDP), maxLLDPRows)
	}
	want := fmt.Sprintf("lldpctl: LLDP rows truncated at %d", maxLLDPRows)
	if len(inv.Warnings) != 1 || inv.Warnings[0] != want {
		t.Errorf("warnings = %v, want %q", inv.Warnings, want)
	}
}

// TestDescribeFailure covers the command-error and empty fallbacks; the parse
// error arm is exercised through Read by TestReadMalformedNeighborsKeepsLLDP.
func TestDescribeFailure(t *testing.T) {
	cases := []struct {
		name     string
		cmdErr   error
		parseErr error
		want     string
	}{
		{"parse error wins", errors.New("cmd"), errors.New("parse"), "parse"},
		{"command error", errors.New("boom"), nil, "boom"},
		{"no output", nil, nil, "no output"},
	}
	for _, tc := range cases {
		if got := describeFailure(tc.cmdErr, tc.parseErr); got != tc.want {
			t.Errorf("%s: describeFailure = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestNormalizeStateDefault covers states that are neither a string nor an
// array of strings.
func TestNormalizeStateDefault(t *testing.T) {
	for _, value := range []any{42, nil, map[string]any{"state": "up"}} {
		if got := normalizeState(value); got != "" {
			t.Errorf("normalizeState(%v) = %q, want empty", value, got)
		}
	}
}

// TestDedupeSortNeighborsOrdering covers the MAC, device and state comparator
// arms with pairs that only differ in the field under test.
func TestDedupeSortNeighborsOrdering(t *testing.T) {
	base := Neighbor{Family: "inet", IP: "10.0.0.1", MAC: "aa", Dev: "d0", State: "s0"}

	macLow, macHigh := base, base
	macLow.MAC, macHigh.MAC = "aa", "bb"
	if got, _ := dedupeSortNeighbors([]Neighbor{macHigh, macLow}); len(got) != 2 || got[0].MAC != "aa" {
		t.Errorf("mac order = %+v", got)
	}

	devLow, devHigh := base, base
	devLow.Dev, devHigh.Dev = "d1", "d2"
	if got, _ := dedupeSortNeighbors([]Neighbor{devHigh, devLow}); len(got) != 2 || got[0].Dev != "d1" {
		t.Errorf("dev order = %+v", got)
	}

	stateLow, stateHigh := base, base
	stateLow.State, stateHigh.State = "s1", "s2"
	if got, _ := dedupeSortNeighbors([]Neighbor{stateHigh, stateLow}); len(got) != 2 || got[0].State != "s1" {
		t.Errorf("state order = %+v", got)
	}
}

// TestDedupeSortLLDPDedupes covers the duplicate-row continue: identical rows
// collapse to one.
func TestDedupeSortLLDPDedupes(t *testing.T) {
	row := LLDPNeighbor{LocalPort: "eth0", SystemName: "switch1", ChassisID: "c1", PortID: "p1", MgmtIPs: []string{"10.0.0.1"}}
	got, truncated := dedupeSortLLDP([]LLDPNeighbor{row, row})
	if truncated || len(got) != 1 {
		t.Fatalf("dedupe = %+v, truncated = %v", got, truncated)
	}
}

// TestDedupeSortLLDPOrdering covers the port, chassis and management-address
// comparator arms with pairs that only differ in the field under test.
func TestDedupeSortLLDPOrdering(t *testing.T) {
	base := LLDPNeighbor{LocalPort: "eth0", SystemName: "sw", ChassisID: "c0", PortID: "p0", MgmtIPs: []string{"10.0.0.0"}}

	portLow, portHigh := base, base
	portLow.PortID, portHigh.PortID = "p1", "p2"
	if got, _ := dedupeSortLLDP([]LLDPNeighbor{portHigh, portLow}); len(got) != 2 || got[0].PortID != "p1" {
		t.Errorf("port order = %+v", got)
	}

	chassisLow, chassisHigh := base, base
	chassisLow.ChassisID, chassisHigh.ChassisID = "c1", "c2"
	if got, _ := dedupeSortLLDP([]LLDPNeighbor{chassisHigh, chassisLow}); len(got) != 2 || got[0].ChassisID != "c1" {
		t.Errorf("chassis order = %+v", got)
	}

	ipLow, ipHigh := base, base
	ipLow.MgmtIPs, ipHigh.MgmtIPs = []string{"10.0.0.1"}, []string{"10.0.0.2"}
	if got, _ := dedupeSortLLDP([]LLDPNeighbor{ipHigh, ipLow}); len(got) != 2 || got[0].MgmtIPs[0] != "10.0.0.1" {
		t.Errorf("mgmt ip order = %+v", got)
	}
}

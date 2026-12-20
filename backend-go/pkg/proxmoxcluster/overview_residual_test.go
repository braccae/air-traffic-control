package proxmoxcluster_test

// Residual arm coverage for Build and its helpers. Every arm below is reached
// through the exported API only; the helpers reused here (intPtr,
// warningContains, reverse) live in overview_test.go in the same external test
// package.

import (
	"reflect"
	"testing"

	"air-traffic-control/backend/pkg/proxmoxcluster"
)

// overview.go:204-205 - a second "cluster" row is ignored after the first.
func TestBuildDuplicateClusterRow(t *testing.T) {
	got := proxmoxcluster.Build(proxmoxcluster.Input{
		ClusterStatus: []proxmoxcluster.ClusterStatusEntry{
			{Type: "cluster", Name: "a", Quorate: intPtr(1)},
			{Type: "cluster", Name: "b", Quorate: intPtr(0)},
		},
	})

	warningContains(t, got.Warnings, "duplicate cluster entry")
	if !got.Quorate || !got.QuorumKnown {
		t.Errorf("quorum must come from the first cluster row: %+v", got)
	}
}

// overview.go:220-221 - a repeated member name keeps the first row.
func TestBuildDuplicateClusterMember(t *testing.T) {
	got := proxmoxcluster.Build(proxmoxcluster.Input{
		ClusterStatus: []proxmoxcluster.ClusterStatusEntry{
			{Type: "cluster", Name: "cluster", Quorate: intPtr(1)},
			{Type: "node", Name: "pve1", Online: 1},
			{Type: "node", Name: "pve1", Online: 0},
		},
	})

	warningContains(t, got.Warnings, "duplicate cluster member")
	if len(got.Nodes) != 1 || !got.Nodes[0].Online {
		t.Errorf("first member row must win: %+v", got.Nodes)
	}
}

// overview.go:230-231 - cluster row without a quorate field.
func TestBuildClusterRowWithoutQuorate(t *testing.T) {
	got := proxmoxcluster.Build(proxmoxcluster.Input{
		ClusterStatus: []proxmoxcluster.ClusterStatusEntry{
			{Type: "cluster", Name: "cluster"},
		},
	})

	warningContains(t, got.Warnings, "cluster entry has no quorate field")
	if got.Quorate || got.QuorumKnown {
		t.Errorf("missing quorate field must leave quorum unknown: %+v", got)
	}
}

// overview.go:246 - HA node row with no state is skipped silently.
func TestBuildHANodeStatusWithoutState(t *testing.T) {
	got := proxmoxcluster.Build(proxmoxcluster.Input{
		Nodes: []proxmoxcluster.NodeInfo{{Name: "pve1", Online: true}},
		HAStatus: []proxmoxcluster.HAStatusInfo{
			{Type: "node", Node: "pve1"},
		},
	})

	if len(got.Nodes) != 1 || got.Nodes[0].HAState != "" {
		t.Errorf("HA row without a state must be skipped: %+v", got.Nodes)
	}
}

// overview.go:261-262 - repeated NodeInfo keeps the first metrics.
func TestBuildDuplicateNodeInfo(t *testing.T) {
	got := proxmoxcluster.Build(proxmoxcluster.Input{
		Nodes: []proxmoxcluster.NodeInfo{
			{Name: "pve1", Online: true, CPUUsage: 0.25, CPUCores: 4},
			{Name: "pve1", CPUUsage: 0.95, CPUCores: 99},
		},
	})

	warningContains(t, got.Warnings, "duplicate node info")
	if len(got.Nodes) != 1 {
		t.Fatalf("expected one merged node: %+v", got.Nodes)
	}
	if n := got.Nodes[0]; n.CPUUsage != 0.25 || n.CPUCores != 4 {
		t.Errorf("first node info must win: %+v", n)
	}
}

// overview.go:305-306 - repeated HA resource SID keeps the first entry.
func TestBuildDuplicateHAResource(t *testing.T) {
	got := proxmoxcluster.Build(proxmoxcluster.Input{
		HAResources: []proxmoxcluster.HAResourceInfo{
			{SID: "vm:100", Type: "vm", State: "started"},
			{SID: "vm:100", Type: "vm", State: "stopped"},
		},
	})

	warningContains(t, got.Warnings, "duplicate HA resource")
	if len(got.HAResources) != 1 || got.HAResources[0].State != "started" {
		t.Errorf("first HA resource must win: %+v", got.HAResources)
	}
}

// overview.go:334-338 - HA status for a SID absent from /cluster/ha/resources.
func TestBuildHAServiceMissingFromResources(t *testing.T) {
	got := proxmoxcluster.Build(proxmoxcluster.Input{
		HAStatus: []proxmoxcluster.HAStatusInfo{
			{Type: "service", SID: "vm:200", Node: "pve1", State: "started"},
		},
	})

	warningContains(t, got.Warnings, "missing from /cluster/ha/resources")
	if len(got.HAResources) != 1 {
		t.Fatalf("expected the status-only resource: %+v", got.HAResources)
	}
	if r := got.HAResources[0]; r.ID != "vm:200" || r.Type != "vm" || r.ActiveNode != "pve1" {
		t.Errorf("resource must be synthesised from the SID: %+v", r)
	}
}

// overview.go:437-438, :440-441, :443-444 - the three warning arms of
// nodeLevel: memory ratio, CPU fraction and load above core count.
func TestBuildNodeLevelWarningArms(t *testing.T) {
	for _, tc := range []struct {
		name string
		node proxmoxcluster.NodeInfo
	}{
		{"memory", proxmoxcluster.NodeInfo{Name: "pve1", Online: true, MemUsed: 95, MemTotal: 100}},
		{"cpu", proxmoxcluster.NodeInfo{Name: "pve1", Online: true, CPUUsage: 0.95}},
		{"load", proxmoxcluster.NodeInfo{Name: "pve1", Online: true, CPUCores: 2, LoadAvg: []float64{3}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := proxmoxcluster.Build(proxmoxcluster.Input{Nodes: []proxmoxcluster.NodeInfo{tc.node}})
			if len(got.Nodes) != 1 || got.Nodes[0].Level != proxmoxcluster.LevelWarning {
				t.Errorf("expected warning level: %+v", got.Nodes)
			}
		})
	}
}

// overview.go:471 - a SID without a colon yields no type.
func TestBuildHAResourceTypeWithoutSIDPrefix(t *testing.T) {
	got := proxmoxcluster.Build(proxmoxcluster.Input{
		HAResources: []proxmoxcluster.HAResourceInfo{{SID: "vm100"}},
	})

	if len(got.HAResources) != 1 || got.HAResources[0].Type != "" {
		t.Errorf("a SID without a colon has no type: %+v", got.HAResources)
	}
}

// overview.go:486, :488 - CPU usage is clamped into 0..1.
func TestBuildCPUUsageClamped(t *testing.T) {
	got := proxmoxcluster.Build(proxmoxcluster.Input{
		Nodes: []proxmoxcluster.NodeInfo{
			{Name: "a", CPUUsage: -0.5},
			{Name: "b", CPUUsage: 1.5},
		},
	})

	if len(got.Nodes) != 2 || got.Nodes[0].CPUUsage != 0 || got.Nodes[1].CPUUsage != 1 {
		t.Errorf("CPU usage must be clamped to 0..1: %+v", got.Nodes)
	}
}

// overview.go:496-497 - negative counters floor at zero.
func TestBuildNegativeCountersFloorAtZero(t *testing.T) {
	got := proxmoxcluster.Build(proxmoxcluster.Input{
		Nodes: []proxmoxcluster.NodeInfo{{Name: "pve1", MemUsed: -1, MemTotal: -1, Uptime: -1}},
	})

	n := got.Nodes[0]
	if n.MemUsed != 0 || n.MemTotal != 0 || n.Uptime != 0 {
		t.Errorf("negative counters must floor at 0: %+v", n)
	}
}

// overview.go:525-534 - every comparator arm of sortedHAStatus: a descending
// input makes insertion sort compare rows that share each prefix, and both
// input orders must produce the same overview.
func TestBuildHAStatusSortComparatorChain(t *testing.T) {
	rows := []proxmoxcluster.HAStatusInfo{
		{Type: "service", SID: "vm:101", ID: "b", Node: "pve2", State: "stopped"},
		{Type: "service", SID: "vm:101", ID: "b", Node: "pve2", State: "started"},
		{Type: "service", SID: "vm:101", ID: "b", Node: "pve1", State: "started"},
		{Type: "service", SID: "vm:101", ID: "a", Node: "pve1", State: "started"},
		{Type: "service", SID: "vm:100", ID: "a", Node: "pve1", State: "started"},
		{Type: "node", Node: "pve1", State: "online"},
	}
	in := proxmoxcluster.Input{
		HAStatus: rows,
		HAResources: []proxmoxcluster.HAResourceInfo{
			{SID: "vm:100", Type: "vm"},
			{SID: "vm:101", Type: "vm"},
		},
	}

	forward := proxmoxcluster.Build(in)
	in.HAStatus = reverse(rows)
	backward := proxmoxcluster.Build(in)

	if !reflect.DeepEqual(forward, backward) {
		t.Errorf("HA status order must not change the overview:\n%+v\n%+v", forward, backward)
	}
	if len(forward.HAResources) != 2 {
		t.Errorf("expected both HA resources: %+v", forward.HAResources)
	}
}

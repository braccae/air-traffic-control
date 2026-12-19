package proxmoxcluster_test

import (
	"reflect"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/proxmoxcluster"
)

func intPtr(v int) *int { return &v }

func warningContains(t *testing.T, warnings []string, substr string) {
	t.Helper()
	for _, w := range warnings {
		if strings.Contains(w, substr) {
			return
		}
	}
	t.Fatalf("warnings %q do not contain %q", warnings, substr)
}

func TestBuildEmptyInput(t *testing.T) {
	got := proxmoxcluster.Build(proxmoxcluster.Input{})

	if got.Quorate || got.QuorumKnown {
		t.Errorf("empty input must not claim quorum: %+v", got)
	}
	if got.Nodes == nil || got.HAResources == nil || got.Migrations == nil || got.Warnings == nil {
		t.Fatalf("output slices must be non-nil so JSON encodes []: %+v", got)
	}
	if len(got.Nodes) != 0 || len(got.HAResources) != 0 || len(got.Migrations) != 0 {
		t.Errorf("empty input must produce empty sections: %+v", got)
	}
	warningContains(t, got.Warnings, "quorum state unavailable")
}

func TestBuildOneHealthyNode(t *testing.T) {
	got := proxmoxcluster.Build(proxmoxcluster.Input{
		ClusterStatus: []proxmoxcluster.ClusterStatusEntry{
			{Type: "cluster", Name: "cluster", Quorate: intPtr(1)},
			{Type: "node", Name: "pve1", Online: 1},
		},
		Nodes: []proxmoxcluster.NodeInfo{{
			Name:       "pve1",
			Online:     true,
			CPUUsage:   0.25,
			CPUCores:   8,
			MemUsed:    4 << 30,
			MemTotal:   16 << 30,
			LoadAvg:    []float64{0.5, 0.4, 0.3},
			Uptime:     7200,
			PVEVersion: "pve-manager/8.2.4",
		}},
	})

	if !got.Quorate || !got.QuorumKnown {
		t.Errorf("expected known quorum: %+v", got)
	}
	if len(got.Nodes) != 1 {
		t.Fatalf("expected 1 node, got %+v", got.Nodes)
	}
	n := got.Nodes[0]
	if n.Name != "pve1" || !n.Online || n.Level != proxmoxcluster.LevelOK {
		t.Errorf("unexpected node health: %+v", n)
	}
	if n.CPUUsage != 0.25 || n.CPUCores != 8 || n.MemUsed != 4<<30 || n.MemTotal != 16<<30 {
		t.Errorf("metrics not carried through: %+v", n)
	}
	if n.Uptime != 7200 || n.PVEVersion != "pve-manager/8.2.4" {
		t.Errorf("uptime/version not carried through: %+v", n)
	}
	if len(got.Warnings) != 0 {
		t.Errorf("healthy input should not warn: %q", got.Warnings)
	}
}

func TestBuildLostQuorum(t *testing.T) {
	got := proxmoxcluster.Build(proxmoxcluster.Input{
		ClusterStatus: []proxmoxcluster.ClusterStatusEntry{
			{Type: "cluster", Name: "cluster", Quorate: intPtr(0)},
			{Type: "node", Name: "pve1", Online: 1},
			{Type: "node", Name: "pve2", Online: 0},
		},
	})

	if got.Quorate {
		t.Error("quorate=0 must report lost quorum")
	}
	if !got.QuorumKnown {
		t.Error("an explicit quorate=0 is known, not unknown")
	}
	if len(got.Nodes) != 2 {
		t.Fatalf("expected both members, got %+v", got.Nodes)
	}
	if got.Nodes[1].Name != "pve2" || got.Nodes[1].Online || got.Nodes[1].Level != proxmoxcluster.LevelOffline {
		t.Errorf("offline member must be offline: %+v", got.Nodes[1])
	}
}

func TestBuildHAResourceError(t *testing.T) {
	got := proxmoxcluster.Build(proxmoxcluster.Input{
		ClusterStatus: []proxmoxcluster.ClusterStatusEntry{
			{Type: "cluster", Name: "cluster", Quorate: intPtr(1)},
			{Type: "node", Name: "pve1", Online: 1},
		},
		HAResources: []proxmoxcluster.HAResourceInfo{
			{SID: "vm:100", Type: "vm", State: "started", Node: "pve1"},
		},
		HAStatus: []proxmoxcluster.HAStatusInfo{
			{Type: "service", SID: "vm:100", Node: "pve2", State: "error", Status: "resource failed"},
			{Type: "node", Node: "pve1", State: "error"},
		},
	})

	if len(got.HAResources) != 1 {
		t.Fatalf("expected 1 HA resource, got %+v", got.HAResources)
	}
	r := got.HAResources[0]
	if !r.Error {
		t.Errorf("HA error state must set Error: %+v", r)
	}
	if r.ActiveNode != "pve2" || r.RequestedNode != "pve1" {
		t.Errorf("active/requested node mismatch: %+v", r)
	}
	if r.State != "error" || r.StatusText != "resource failed" {
		t.Errorf("runtime state not merged: %+v", r)
	}
	if got.Nodes[0].HAState != "error" || got.Nodes[0].Level != proxmoxcluster.LevelError {
		t.Errorf("node HA state must surface on node health: %+v", got.Nodes[0])
	}
}

func TestBuildMigrationsSorted(t *testing.T) {
	got := proxmoxcluster.Build(proxmoxcluster.Input{
		Tasks: []proxmoxcluster.TaskInfo{
			{UPID: "UPID:pve1:running", Type: "qmigrate", ID: "100", Node: "pve1", StartTime: 300},
			{UPID: "UPID:pve1:ok", Type: "vzmigrate", ID: "101", Node: "pve1", StartTime: 200, EndTime: 210, Status: "OK"},
			{UPID: "UPID:pve1:failed", Type: "qmigrate", ID: "102", Node: "pve1", StartTime: 100, EndTime: 110, Status: "migration aborted"},
			{UPID: "UPID:pve1:backup", Type: "vzdump", ID: "103", Node: "pve1", StartTime: 400, EndTime: 410, Status: "OK"},
		},
	})

	if len(got.Migrations) != 3 {
		t.Fatalf("non-migration tasks must be filtered, got %+v", got.Migrations)
	}
	if got.Migrations[0].TaskID != "UPID:pve1:running" || !got.Migrations[0].Running {
		t.Errorf("newest running migration must come first: %+v", got.Migrations[0])
	}
	if got.Migrations[1].TaskID != "UPID:pve1:ok" || !got.Migrations[1].OK || got.Migrations[1].Failed {
		t.Errorf("finished OK migration: %+v", got.Migrations[1])
	}
	if got.Migrations[2].TaskID != "UPID:pve1:failed" || !got.Migrations[2].Failed || got.Migrations[2].OK {
		t.Errorf("failed migration: %+v", got.Migrations[2])
	}
	if got.Migrations[0].VMID != 100 || got.Migrations[1].VMID != 101 {
		t.Errorf("VMID must be parsed from the task id: %+v", got.Migrations)
	}
}

func TestBuildMigrationTiebreakIsStable(t *testing.T) {
	tasks := []proxmoxcluster.TaskInfo{
		{UPID: "UPID:z", Type: "qmigrate", ID: "100", StartTime: 100, EndTime: 110, Status: "OK"},
		{UPID: "UPID:a", Type: "qmigrate", ID: "101", StartTime: 100, EndTime: 110, Status: "OK"},
	}
	got := proxmoxcluster.Build(proxmoxcluster.Input{Tasks: tasks})
	if got.Migrations[0].TaskID != "UPID:a" || got.Migrations[1].TaskID != "UPID:z" {
		t.Errorf("equal start times must tiebreak by task id: %+v", got.Migrations)
	}
}

func TestBuildMalformedEntriesBecomeWarnings(t *testing.T) {
	got := proxmoxcluster.Build(proxmoxcluster.Input{
		ClusterStatus: []proxmoxcluster.ClusterStatusEntry{
			{Type: "node", Name: ""},
		},
		Nodes: []proxmoxcluster.NodeInfo{{Name: ""}},
		HAResources: []proxmoxcluster.HAResourceInfo{
			{SID: ""},
		},
		HAStatus: []proxmoxcluster.HAStatusInfo{
			{Type: "service", SID: ""},
			{Type: "node", Node: ""},
		},
		Tasks: []proxmoxcluster.TaskInfo{
			{UPID: "", Type: "qmigrate", ID: "100"},
			{UPID: "UPID:no-vmid", Type: "vzmigrate", ID: "not-a-number"},
			{UPID: "UPID:no-status", Type: "qmigrate", ID: "101", EndTime: 10},
		},
	})

	warningContains(t, got.Warnings, "node entry has no name")
	warningContains(t, got.Warnings, "node info entry has no name")
	warningContains(t, got.Warnings, "HA resource entry has no sid")
	warningContains(t, got.Warnings, "HA service status entry has no resource id")
	warningContains(t, got.Warnings, "HA status node entry has no node name")
	warningContains(t, got.Warnings, "migration task of type")
	warningContains(t, got.Warnings, "no parseable VMID")
	warningContains(t, got.Warnings, "finished without a status")
	if len(got.Migrations) != 2 {
		t.Errorf("tasks with a UPID are still reported: %+v", got.Migrations)
	}
}

func TestBuildDeterministicAcrossInputOrder(t *testing.T) {
	quorate := 1
	forward := proxmoxcluster.Input{
		ClusterStatus: []proxmoxcluster.ClusterStatusEntry{
			{Type: "cluster", Name: "cluster", Quorate: &quorate},
			{Type: "node", Name: "pve2", Online: 0},
			{Type: "node", Name: "pve1", Online: 1},
		},
		Nodes: []proxmoxcluster.NodeInfo{
			{Name: "pve1", Online: true, MemUsed: 1, MemTotal: 2},
			{Name: "pve2", Online: false},
		},
		HAResources: []proxmoxcluster.HAResourceInfo{
			{SID: "vm:101", State: "started"},
			{SID: "vm:100", State: "stopped"},
		},
		HAStatus: []proxmoxcluster.HAStatusInfo{
			{Type: "service", SID: "vm:101", Node: "pve1", State: "started"},
			{Type: "node", Node: "pve1", State: "online"},
		},
		Tasks: []proxmoxcluster.TaskInfo{
			{UPID: "UPID:b", Type: "qmigrate", ID: "100", StartTime: 10, EndTime: 20, Status: "OK"},
			{UPID: "UPID:a", Type: "vzmigrate", ID: "101", StartTime: 20},
		},
	}
	reversed := proxmoxcluster.Input{
		ClusterStatus: reverse(forward.ClusterStatus),
		Nodes:         reverse(forward.Nodes),
		HAResources:   reverse(forward.HAResources),
		HAStatus:      reverse(forward.HAStatus),
		Tasks:         reverse(forward.Tasks),
	}

	first := proxmoxcluster.Build(forward)
	for i := 0; i < 5; i++ {
		again := proxmoxcluster.Build(forward)
		if !reflect.DeepEqual(first, again) {
			t.Fatalf("run %d differs:\n%+v\n%+v", i, first, again)
		}
	}
	if different := proxmoxcluster.Build(reversed); !reflect.DeepEqual(first, different) {
		t.Errorf("input order must not change the overview:\n%+v\n%+v", first, different)
	}
}

func reverse[T any](in []T) []T {
	out := make([]T, len(in))
	for i := range in {
		out[len(in)-1-i] = in[i]
	}
	return out
}

func TestIsMigrationTaskType(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"qmigrate", true},
		{"vzmigrate", true},
		{" QMigrate ", true},
		{"vzdump", false},
		{"", false},
	} {
		if got := proxmoxcluster.IsMigrationTaskType(tc.in); got != tc.want {
			t.Errorf("IsMigrationTaskType(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestParseVMID(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int
	}{
		{"100", 100},
		{"101:foo", 101},
		{"", 0},
		{"abc", 0},
		{"0", 0},
		{"-5", 0},
	} {
		if got := proxmoxcluster.ParseVMID(tc.in); got != tc.want {
			t.Errorf("ParseVMID(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

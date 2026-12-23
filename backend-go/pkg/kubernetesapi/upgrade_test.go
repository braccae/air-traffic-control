package kubernetesapi

import (
	"reflect"
	"testing"
)

func testNode(name string, ready bool, roles []string, version string) Node {
	return Node{Name: name, Ready: ready, Roles: roles, KubeletVersion: version}
}

func testStep(order int, node, role, from, to string, ready bool) UpgradeStep {
	return UpgradeStep{Order: order, Node: node, Role: role, From: from, To: to, Ready: ready}
}

func testPlan(version string) UpgradePlan {
	return UpgradePlan{Name: "k3s-server", Namespace: "system-upgrade", Version: version}
}

func TestParseKubeVersion(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want parsedVersion
		ok   bool
	}{
		{name: "k3s flavor", raw: "v1.29.3+k3s1", want: parsedVersion{major: 1, minor: 29, patch: 3, flavor: "k3s1"}, ok: true},
		{name: "plain release", raw: "v1.29.3", want: parsedVersion{major: 1, minor: 29, patch: 3}, ok: true},
		{name: "major minor only", raw: "1.29", want: parsedVersion{major: 1, minor: 29}, ok: true},
		{name: "prerelease and flavor", raw: "v1.30.0-rc1+k3s1", want: parsedVersion{major: 1, minor: 30, prerelease: "rc1", flavor: "k3s1"}, ok: true},
		{name: "prerelease only", raw: "v1.29.3-rc1", want: parsedVersion{major: 1, minor: 29, patch: 3, prerelease: "rc1"}, ok: true},
		{name: "trailing build separator", raw: "v1.29.3+", want: parsedVersion{major: 1, minor: 29, patch: 3}, ok: true},
		{name: "empty", raw: ""},
		{name: "garbage", raw: "garbage"},
		{name: "non-numeric component", raw: "v1.x.3"},
		{name: "too many components", raw: "v1.29.3.4"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseKubeVersion(tt.raw)
			if ok != tt.ok || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("parseKubeVersion(%q) = %+v, %v; want %+v, %v", tt.raw, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestCompareKubeVersions(t *testing.T) {
	parse := func(t *testing.T, raw string) parsedVersion {
		t.Helper()
		v, ok := parseKubeVersion(raw)
		if !ok {
			t.Fatalf("parseKubeVersion(%q) failed", raw)
		}
		return v
	}

	tests := []struct {
		a, b string
		want int
	}{
		{"v1.29.3", "v1.29.4", -1},          // patch
		{"v1.30.0", "v1.29.9", 1},           // minor
		{"v2.0.0", "v1.99.99", 1},           // major
		{"v1.29.3-rc1", "v1.29.3", -1},      // prerelease before release
		{"v1.29.3", "v1.29.3-rc1", 1},       // release after prerelease
		{"v1.29.3-rc2", "v1.29.3-rc1", 1},   // prerelease lexical
		{"v1.29.3+k3s1", "v1.29.3+k3s2", 0}, // flavor ignored
		{"v1.29.3", "v1.29.3", 0},           // equal
	}

	for _, tt := range tests {
		a, b := parse(t, tt.a), parse(t, tt.b)
		if got := compareKubeVersions(a, b); got != tt.want {
			t.Fatalf("compareKubeVersions(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
		if got := compareKubeVersions(b, a); got != -tt.want {
			t.Fatalf("compareKubeVersions(%q, %q) = %d, want %d", tt.b, tt.a, got, -tt.want)
		}
	}
}

func TestBuildUpgradeState(t *testing.T) {
	tests := []struct {
		name   string
		server string
		nodes  []Node
		plans  []UpgradePlan
		want   UpgradeState
	}{
		{
			name: "no versions at all",
			want: UpgradeState{Plan: []UpgradeStep{}},
		},
		{
			name:   "all current",
			server: "v1.29.3+k3s1",
			nodes:  []Node{testNode("cp-1", true, []string{"control-plane", "master"}, "v1.29.3+k3s1"), testNode("worker-a", true, []string{"worker"}, "v1.29.3+k3s1")},
			want:   UpgradeState{TargetVersion: "v1.29.3+k3s1", TargetSource: "observed", NodesTotal: 2, NodesCurrent: 2, Plan: []UpgradeStep{}},
		},
		{
			// Without a plan the target is the highest version seen, so no node
			// can be "ahead" of it (pre-plan regression behaviour).
			name:   "newest worker becomes the target",
			server: "v1.29.3",
			nodes:  []Node{testNode("worker-b", true, []string{"worker"}, "v1.30.0"), testNode("cp-1", true, []string{"control-plane"}, "v1.29.1"), testNode("worker-a", true, []string{"worker"}, "v1.29.1")},
			want:   UpgradeState{TargetVersion: "v1.30.0", TargetSource: "observed", NodesTotal: 3, NodesCurrent: 1, NodesBehind: 2, Outdated: true, Plan: []UpgradeStep{testStep(1, "cp-1", "control-plane", "v1.29.1", "v1.30.0", true), testStep(2, "worker-a", "worker", "v1.29.1", "v1.30.0", true)}},
		},
		{
			name:   "plan order is control plane, worker, unknown",
			server: "v1.30.0",
			nodes:  []Node{testNode("z-unknown", true, nil, "v1.29.0"), testNode("b-worker", true, []string{"worker"}, "v1.29.0"), testNode("a-cp", true, []string{"control-plane", "master", "etcd"}, "v1.29.0")},
			want:   UpgradeState{TargetVersion: "v1.30.0", TargetSource: "observed", NodesTotal: 3, NodesBehind: 3, Outdated: true, Plan: []UpgradeStep{testStep(1, "a-cp", "control-plane", "v1.29.0", "v1.30.0", true), testStep(2, "b-worker", "worker", "v1.29.0", "v1.30.0", true), testStep(3, "z-unknown", "unknown", "v1.29.0", "v1.30.0", true)}},
		},
		{
			name:   "unready node still gets a step",
			server: "v1.29.4",
			nodes:  []Node{testNode("worker-a", false, []string{"worker"}, "v1.29.1")},
			want:   UpgradeState{TargetVersion: "v1.29.4", TargetSource: "observed", NodesTotal: 1, NodesBehind: 1, Outdated: true, Plan: []UpgradeStep{testStep(1, "worker-a", "worker", "v1.29.1", "v1.29.4", false)}},
		},
		{
			name:   "garbage node version is unknown and keeps its raw text",
			server: "v1.29.4",
			nodes:  []Node{testNode("worker-a", true, []string{"worker"}, "v1.29.4"), testNode("worker-b", true, []string{"worker"}, "garbage")},
			want:   UpgradeState{TargetVersion: "v1.29.4", TargetSource: "observed", NodesTotal: 2, NodesCurrent: 1, NodesUnknown: 1, Outdated: true, Plan: []UpgradeStep{testStep(1, "worker-b", "worker", "garbage", "v1.29.4", true)}},
		},
		{
			name:   "server unparseable falls back to the nodes",
			server: "garbage",
			nodes:  []Node{testNode("worker-a", true, []string{"worker"}, "v1.29.2")},
			want:   UpgradeState{TargetVersion: "v1.29.2", TargetSource: "observed", NodesTotal: 1, NodesCurrent: 1, Plan: []UpgradeStep{}},
		},
		{
			name:   "prerelease sorts before the release",
			server: "v1.29.3",
			nodes:  []Node{testNode("worker-a", true, []string{"worker"}, "v1.29.3-rc1")},
			want:   UpgradeState{TargetVersion: "v1.29.3", TargetSource: "observed", NodesTotal: 1, NodesBehind: 1, Outdated: true, Plan: []UpgradeStep{testStep(1, "worker-a", "worker", "v1.29.3-rc1", "v1.29.3", true)}},
		},
		{
			// A node above the plan target is a skew note: no downgrade step,
			// not outdated.
			name:   "plan target lower than a node makes it ahead",
			server: "v1.30.2",
			nodes:  []Node{testNode("worker-a", true, []string{"worker"}, "v1.30.2+k3s1")},
			plans:  []UpgradePlan{testPlan("v1.29.4+k3s1")},
			want:   UpgradeState{TargetVersion: "v1.29.4+k3s1", TargetSource: "plan", NodesTotal: 1, NodesAhead: 1, Plan: []UpgradeStep{}},
		},
		{
			name:   "plan target higher than every node drives every step",
			server: "v1.29.0",
			nodes:  []Node{testNode("cp-1", true, []string{"control-plane"}, "v1.29.0"), testNode("worker-a", true, []string{"worker"}, "v1.28.0")},
			plans:  []UpgradePlan{testPlan("v1.30.0")},
			want:   UpgradeState{TargetVersion: "v1.30.0", TargetSource: "plan", NodesTotal: 2, NodesBehind: 2, Outdated: true, Plan: []UpgradeStep{testStep(1, "cp-1", "control-plane", "v1.29.0", "v1.30.0", true), testStep(2, "worker-a", "worker", "v1.28.0", "v1.30.0", true)}},
		},
		{
			name:   "highest of several plan versions wins",
			server: "v1.29.0",
			nodes:  []Node{testNode("worker-a", true, []string{"worker"}, "v1.29.0")},
			plans:  []UpgradePlan{testPlan("v1.30.0"), testPlan("v1.30.1")},
			want:   UpgradeState{TargetVersion: "v1.30.1", TargetSource: "plan", NodesTotal: 1, NodesBehind: 1, Outdated: true, Plan: []UpgradeStep{testStep(1, "worker-a", "worker", "v1.29.0", "v1.30.1", true)}},
		},
		{
			name:  "unparseable plan versions fall back to the observed target",
			nodes: []Node{testNode("worker-a", true, []string{"worker"}, "v1.29.3")},
			plans: []UpgradePlan{testPlan(""), testPlan("garbage")},
			want:  UpgradeState{TargetVersion: "v1.29.3", TargetSource: "observed", NodesTotal: 1, NodesCurrent: 1, Plan: []UpgradeStep{}},
		},
		{
			name:   "unknown node under a plan target gets a step to the target",
			server: "v1.29.0",
			nodes:  []Node{testNode("worker-a", true, []string{"worker"}, "garbage")},
			plans:  []UpgradePlan{testPlan("v1.30.0")},
			want:   UpgradeState{TargetVersion: "v1.30.0", TargetSource: "plan", NodesTotal: 1, NodesUnknown: 1, Outdated: true, Plan: []UpgradeStep{testStep(1, "worker-a", "worker", "garbage", "v1.30.0", true)}},
		},
		{
			name:   "every node ahead of the plan is not outdated",
			server: "v1.30.0",
			nodes:  []Node{testNode("worker-a", true, []string{"worker"}, "v1.30.0"), testNode("worker-b", true, []string{"worker"}, "v1.31.0")},
			plans:  []UpgradePlan{testPlan("v1.29.0")},
			want:   UpgradeState{TargetVersion: "v1.29.0", TargetSource: "plan", NodesTotal: 2, NodesAhead: 2, Plan: []UpgradeStep{}},
		},
		{
			name:   "nothing parseable even with plans",
			server: "garbage",
			nodes:  []Node{testNode("worker-a", true, []string{"worker"}, "garbage")},
			plans:  []UpgradePlan{testPlan("garbage")},
			want:   UpgradeState{Plan: []UpgradeStep{}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildUpgradeState(tt.server, tt.nodes, tt.plans)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("buildUpgradeState() = %+v, want %+v", got, tt.want)
			}
			if got.Plan == nil {
				t.Fatal("plan must never be nil")
			}
		})
	}
}

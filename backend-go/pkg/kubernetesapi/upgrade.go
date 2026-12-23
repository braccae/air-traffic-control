package kubernetesapi

import (
	"sort"
	"strconv"
	"strings"
)

// UpgradeState is the read-only upgrade assessment of one host's cluster,
// computed purely from cached server, kubelet and Plan versions. The zero state
// (no parseable version at all) says nothing and leaves Outdated false.
type UpgradeState struct {
	// TargetVersion is the upgrade target of this host's cluster: the highest
	// parseable system-upgrade-controller Plan version when one exists,
	// otherwise the highest parseable version seen (server + nodes); "" when
	// nothing parsed.
	TargetVersion string `json:"targetVersion,omitempty"`
	// TargetSource says where TargetVersion came from: "plan" for a cached
	// system-upgrade-controller Plan, "observed" for the cluster itself and ""
	// when nothing parsed.
	TargetSource string        `json:"targetSource,omitempty"`
	NodesTotal   int           `json:"nodesTotal"`
	NodesCurrent int           `json:"nodesCurrent"` // equal to TargetVersion
	NodesBehind  int           `json:"nodesBehind"`  // lower than TargetVersion
	NodesAhead   int           `json:"nodesAhead"`   // higher than TargetVersion (skew note)
	NodesUnknown int           `json:"nodesUnknown"` // unparseable kubeletVersion
	Outdated     bool          `json:"outdated"`     // any node behind or unknown
	Plan         []UpgradeStep `json:"plan"`         // empty slice, never nil
}

// UpgradeStep is one advisory step of the ordered upgrade plan. The plan is
// not an executor: it carries no drain, cordon or reboot command, only the
// order in which nodes should be upgraded (control plane first, one at a time).
type UpgradeStep struct {
	Order int    `json:"order"`
	Node  string `json:"node"`
	Role  string `json:"role"` // "control-plane", "worker" or "unknown"
	From  string `json:"from"`
	To    string `json:"to"`
	Ready bool   `json:"ready"`
}

// parsedVersion is a tolerant semver-ish Kubernetes version.
type parsedVersion struct {
	major, minor, patch int
	prerelease          string // e.g. "rc1", empty for a release
	flavor              string // the "+..." build suffix, e.g. "k3s1"
}

// String renders the normalized form vX.Y.Z[-pre][+flavor]; the flavor is
// kept for display even though it never affects ordering.
func (v parsedVersion) String() string {
	var b strings.Builder
	b.WriteByte('v')
	b.WriteString(strconv.Itoa(v.major))
	b.WriteByte('.')
	b.WriteString(strconv.Itoa(v.minor))
	b.WriteByte('.')
	b.WriteString(strconv.Itoa(v.patch))
	if v.prerelease != "" {
		b.WriteByte('-')
		b.WriteString(v.prerelease)
	}
	if v.flavor != "" {
		b.WriteByte('+')
		b.WriteString(v.flavor)
	}
	return b.String()
}

// parseKubeVersion parses a Kubernetes version tolerantly: a leading "v" is
// optional, "1.29" counts as "1.29.0", and the "+build" and "-pre" suffixes are
// split off before the numeric components are parsed. It never panics and
// reports false for an empty or non-numeric version instead of guessing one.
func parseKubeVersion(raw string) (parsedVersion, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return parsedVersion{}, false
	}
	s = strings.TrimPrefix(s, "v")

	var out parsedVersion
	// Split the build flavor first so a '-' inside it is not mistaken for a
	// prerelease separator (e.g. "v1.29.3+k3s-1").
	if i := strings.IndexByte(s, '+'); i >= 0 {
		out.flavor = s[i+1:]
		s = s[:i]
	}
	if i := strings.IndexByte(s, '-'); i >= 0 {
		out.prerelease = s[i+1:]
		s = s[:i]
	}

	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return parsedVersion{}, false
	}
	numbers := [3]int{}
	for i, part := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || n < 0 {
			return parsedVersion{}, false
		}
		numbers[i] = n
	}
	out.major, out.minor, out.patch = numbers[0], numbers[1], numbers[2]
	return out, true
}

// compareKubeVersions orders two versions numerically and then by prerelease,
// where a release sorts after its prereleases. The build flavor is ignored.
func compareKubeVersions(a, b parsedVersion) int {
	if c := compareInts(a.major, b.major); c != 0 {
		return c
	}
	if c := compareInts(a.minor, b.minor); c != 0 {
		return c
	}
	if c := compareInts(a.patch, b.patch); c != 0 {
		return c
	}
	switch {
	case a.prerelease == "" && b.prerelease != "":
		return 1
	case a.prerelease != "" && b.prerelease == "":
		return -1
	case a.prerelease < b.prerelease:
		return -1
	case a.prerelease > b.prerelease:
		return 1
	}
	return 0
}

func compareInts(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// buildUpgradeState compares every node kubelet version with the upgrade target
// and builds an advisory, ordered plan. The target is the highest parseable
// Plan version (the intended upgrade) when one exists, else the highest version
// observed in the cluster; a node above the target is a skew note, not work.
// It is a pure function: no store, no context, no host access.
func buildUpgradeState(serverVersion string, nodes []Node, plans []UpgradePlan) UpgradeState {
	state := UpgradeState{Plan: []UpgradeStep{}}

	parsed := make([]parsedVersion, len(nodes))
	valid := make([]bool, len(nodes))
	target := parsedVersion{}
	haveTarget := false
	if v, ok := parseKubeVersion(serverVersion); ok {
		target, haveTarget = v, true
	}
	for i, n := range nodes {
		parsed[i], valid[i] = parseKubeVersion(n.KubeletVersion)
		if valid[i] && (!haveTarget || compareKubeVersions(parsed[i], target) > 0) {
			target, haveTarget = parsed[i], true
		}
	}
	targetSource := ""
	if haveTarget {
		targetSource = "observed"
	}
	// The Plan's spec.version is the intended target, so it wins over anything
	// observed even when it is lower (a node already ahead is not downgraded).
	if planTarget, ok := highestPlanVersion(plans); ok {
		target, haveTarget, targetSource = planTarget, true, "plan"
	}
	if !haveTarget {
		return state
	}
	state.TargetVersion = target.String()
	state.TargetSource = targetSource

	steps := make([]UpgradeStep, 0, len(nodes))
	for i, n := range nodes {
		state.NodesTotal++
		role := roleFor(n.Roles)

		if !valid[i] {
			state.NodesUnknown++
			steps = append(steps, UpgradeStep{
				Node:  n.Name,
				Role:  role,
				From:  n.KubeletVersion,
				To:    state.TargetVersion,
				Ready: n.Ready,
			})
			continue
		}

		cmp := compareKubeVersions(parsed[i], target)
		if cmp == 0 {
			state.NodesCurrent++
			continue
		}
		if cmp > 0 {
			// Already newer than the plan intends: no step, so the plan never
			// renders a downgrade row.
			state.NodesAhead++
			continue
		}
		state.NodesBehind++
		steps = append(steps, UpgradeStep{
			Node:  n.Name,
			Role:  role,
			From:  parsed[i].String(),
			To:    state.TargetVersion,
			Ready: n.Ready,
		})
	}
	state.Outdated = state.NodesBehind > 0 || state.NodesUnknown > 0

	// Control plane first (the documented K3s order), then workers, then
	// unknown roles; within a role by node name so the plan is deterministic.
	sort.SliceStable(steps, func(i, j int) bool {
		ri, rj := roleRank(steps[i].Role), roleRank(steps[j].Role)
		if ri != rj {
			return ri < rj
		}
		return steps[i].Node < steps[j].Node
	})
	for i := range steps {
		steps[i].Order = i + 1
	}
	state.Plan = steps
	return state
}

// highestPlanVersion returns the highest parseable spec.version across the
// cached upgrade plans: the version the upgrade controller intends to roll out.
// A Plan with an empty or garbage version is skipped, and latestVersion is
// never considered because it is display-only.
func highestPlanVersion(plans []UpgradePlan) (parsedVersion, bool) {
	var target parsedVersion
	found := false
	for _, plan := range plans {
		v, ok := parseKubeVersion(plan.Version)
		if !ok {
			continue
		}
		if !found || compareKubeVersions(v, target) > 0 {
			target, found = v, true
		}
	}
	return target, found
}

// roleFor classifies a node from its role labels.
func roleFor(roles []string) string {
	if len(roles) == 0 {
		return "unknown"
	}
	for _, role := range roles {
		switch strings.TrimSpace(role) {
		case "control-plane", "master":
			return "control-plane"
		}
	}
	return "worker"
}

// roleRank is the plan order of a role: control plane, worker, unknown.
func roleRank(role string) int {
	switch role {
	case "control-plane":
		return 0
	case "worker":
		return 1
	}
	return 2
}

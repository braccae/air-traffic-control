package podman

import (
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/ssh"
	"air-traffic-control/backend/pkg/types"
)

// TestGroupAndSynthesizePods_FallbacksAndPortPropagation covers the synthesis
// branches: a container with only PodName gets ID=PodName, a container with
// only PodID gets Name=PodID, and a matched pod with no ports inherits the
// container's ports.
func TestGroupAndSynthesizePods_FallbacksAndPortPropagation(t *testing.T) {
	existing := []types.PodmanPod{{ID: "p1", Name: "existing"}}
	containers := []types.PodmanContainer{
		{PodName: "name-only", Status: "Running", Ports: "9000->90/tcp"},
		{PodID: "id-only", Status: "Up 3 minutes"},
		{PodID: "p1", Status: "running", Ports: "8080->80/tcp"},
	}

	pods := groupAndSynthesizePods(containers, existing, "deployer", 1000)
	if len(pods) != 3 {
		t.Fatalf("expected 3 pods (1 existing + 2 synthesized), got %d: %+v", len(pods), pods)
	}

	if pods[0].ID != "p1" || pods[0].Ports != "8080->80/tcp" {
		t.Errorf("expected existing pod p1 to inherit container ports, got %+v", pods[0])
	}
	if pods[0].ContainersRunningCount != 1 || len(pods[0].Containers) != 1 {
		t.Errorf("expected p1 to own one running container, got %+v", pods[0])
	}

	byID := make(map[string]types.PodmanPod)
	for _, p := range pods {
		byID[p.ID] = p
	}
	nameOnly, ok := byID["name-only"]
	if !ok || nameOnly.Name != "name-only" || nameOnly.Ports != "9000->90/tcp" || nameOnly.User != "deployer" || !nameOnly.Rootless {
		t.Errorf("unexpected PodName-only synthesized pod: %+v (ok=%v)", nameOnly, ok)
	}
	idOnly, ok := byID["id-only"]
	if !ok || idOnly.Name != "id-only" || idOnly.ContainersRunningCount != 1 {
		t.Errorf("unexpected PodID-only synthesized pod: %+v (ok=%v)", idOnly, ok)
	}
}

// TestMatchesPod_StripsPodPrefixFromEitherSide covers the normalized compare
// where the exact name compare fails but "pod:" prefixes can be stripped.
func TestMatchesPod_StripsPodPrefixFromEitherSide(t *testing.T) {
	cases := []struct {
		name string
		c    types.PodmanContainer
		p    types.PodmanPod
	}{
		{"pod prefix on pod side", types.PodmanContainer{PodName: "media"}, types.PodmanPod{Name: "pod:media"}},
		{"pod prefix on container side", types.PodmanContainer{PodName: "pod:media"}, types.PodmanPod{Name: "media"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !matchesPod(tc.c, tc.p) {
				t.Errorf("matchesPod(%+v, %+v) = false, want true", tc.c, tc.p)
			}
		})
	}
}

// TestFormatLibpodPorts_UniqueStringEntries covers the string-entry branch
// where the trimmed entry has not been seen before.
func TestFormatLibpodPorts_UniqueStringEntries(t *testing.T) {
	got := FormatLibpodPorts([]any{"9090->90/tcp", " 9090->90/tcp ", ""})
	if got != "9090->90/tcp" {
		t.Errorf("FormatLibpodPorts() = %q, want %q", got, "9090->90/tcp")
	}
}

// TestListPods_RootPodIDFallbacks covers the ID/ID-lowercase fallbacks for root
// pods whose JSON uses "ID" or "id" instead of "Id".
func TestListPods_RootPodIDFallbacks(t *testing.T) {
	runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "/pods/json"):
			return `[{"ID":"pod-upper"},{"id":"pod-lower"},{"Id":"pod-id"}]`, nil
		case strings.Contains(cmd, "/containers/json"):
			return `[]`, nil
		case strings.Contains(cmd, "ps -eo"):
			return "", nil
		default:
			return "[]", nil
		}
	}}

	pods, err := NewManager(runner, ssh.Config{}).ListPods()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(pods) != 3 {
		t.Fatalf("expected 3 root pods, got %d: %+v", len(pods), pods)
	}
	want := []string{"pod-upper", "pod-lower", "pod-id"}
	for i, id := range want {
		if pods[i].ID != id || pods[i].User != "root" || pods[i].Rootless {
			t.Errorf("pods[%d] = %+v, want ID %q owned by root", i, pods[i], id)
		}
	}
}

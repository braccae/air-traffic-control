package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// TestReadContextCancelledAfterEachSection cancels the context from inside the
// runner as each kubectl section finishes, exercising the four post-section
// ctx.Err() checks (nodes, workloads, plans and current-context).
func TestReadContextCancelledAfterEachSection(t *testing.T) {
	cases := []struct {
		name   string
		target string
		out    string
	}{
		{"after nodes", cmdNodes.String(), nodesFixture},
		{"after workloads", cmdWorkloads.String(), workloadsFixture},
		{"after plans", cmdPlans.String(), plansFixture},
		{"after current context", cmdCurrentContext.String(), "k3s-default\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			responses := healthyResponses()
			r := &fakeRunner{fn: func(_ context.Context, cmd string) (string, error) {
				if cmd == tc.target {
					cancel()
					return tc.out, nil
				}
				resp, ok := responses[cmd]
				if !ok {
					return "", fmt.Errorf("unexpected command %q", cmd)
				}
				return resp.out, resp.err
			}}
			got, err := New().Read(ctx, r, linuxFacts())
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Read = %+v, %v; want context.Canceled", got, err)
			}
		})
	}
}

func TestReadSkipsNodeWithEmptyName(t *testing.T) {
	responses := healthyResponses()
	responses[cmdNodes.String()] = commandResponse{out: `{"items": [
		{"metadata": {"name": "  "}, "status": {"conditions": [{"type": "Ready", "status": "True"}]}},
		{"metadata": {"name": "real-node"}, "status": {"conditions": [{"type": "Ready", "status": "True"}]}}
	]}`}
	state := readState(t, scriptedRunner(responses))
	if len(state.Nodes) != 1 || state.Nodes[0].Name != "real-node" {
		t.Fatalf("nodes = %+v, want only real-node", state.Nodes)
	}
}

func TestReadSkipsConditionWithEmptyType(t *testing.T) {
	responses := healthyResponses()
	responses[cmdNodes.String()] = commandResponse{out: `{"items": [
		{"metadata": {"name": "node-a"}, "status": {"conditions": [
			{"type": "", "status": "True"},
			{"type": "Ready", "status": "True"}
		]}}
	]}`}
	state := readState(t, scriptedRunner(responses))
	if len(state.Nodes) != 1 {
		t.Fatalf("nodes = %+v", state.Nodes)
	}
	if !state.Nodes[0].Ready {
		t.Error("the Ready condition after the empty type must still be honored")
	}
	if len(state.Nodes[0].Conditions) != 0 {
		t.Errorf("conditions = %v, want none for an empty type", state.Nodes[0].Conditions)
	}
}

func TestReadSkipsWorkloadWithEmptyName(t *testing.T) {
	responses := healthyResponses()
	responses[cmdWorkloads.String()] = commandResponse{out: `{"items": [
		{"kind": "Deployment", "metadata": {"name": "", "namespace": "apps"}},
		{"kind": "Deployment", "metadata": {"name": "kept", "namespace": "apps"}, "spec": {"replicas": 2}}
	]}`}
	state := readState(t, scriptedRunner(responses))
	if len(state.Workloads) != 1 || state.Workloads[0].Name != "kept" {
		t.Fatalf("workloads = %+v, want only kept", state.Workloads)
	}
}

// TestParseWorkloadsSortOrder exercises every arm of the (kind, namespace,
// name) comparator, including the namespace tiebreak between same-kind items.
func TestParseWorkloadsSortOrder(t *testing.T) {
	out := `{"items": [
		{"kind": "Deployment", "metadata": {"name": "b", "namespace": "ns-2"}},
		{"kind": "Deployment", "metadata": {"name": "z", "namespace": "ns-1"}},
		{"kind": "Deployment", "metadata": {"name": "a", "namespace": "ns-1"}},
		{"kind": "DaemonSet", "metadata": {"name": "ds", "namespace": "ns-1"}}
	]}`
	got, err := parseWorkloads(out)
	if err != nil {
		t.Fatalf("parseWorkloads: %v", err)
	}
	var order []string
	for _, w := range got {
		order = append(order, w.Kind+"/"+w.Namespace+"/"+w.Name)
	}
	want := []string{"DaemonSet/ns-1/ds", "Deployment/ns-1/a", "Deployment/ns-1/z", "Deployment/ns-2/b"}
	if fmt.Sprint(order) != fmt.Sprint(want) {
		t.Errorf("order = %v, want %v", order, want)
	}
}

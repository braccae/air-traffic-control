package iptables_test

import (
	"context"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/plugins/firewall/iptables"
)

func TestCompileTask_ActionFromParams(t *testing.T) {
	p := iptables.New()
	task, err := p.CompileTask(context.Background(), plugin.HostFacts{NodeID: "node1"}, newapi.TaskRequest{
		Params: map[string]any{"action": "allow_port", "port": "8080"},
	})
	if err != nil {
		t.Fatalf("CompileTask failed: %v", err)
	}
	if len(task.Steps) != 1 || task.Steps[0].Params["destination_port"] != "8080" {
		t.Fatalf("unexpected task: %+v", task)
	}
}

func TestCompileTask_MissingActionFails(t *testing.T) {
	p := iptables.New()
	for _, req := range []newapi.TaskRequest{
		{},
		{Params: map[string]any{"action": 42}},
	} {
		if _, err := p.CompileTask(context.Background(), plugin.HostFacts{NodeID: "node1"}, req); err == nil {
			t.Fatalf("expected an error for request without a string action: %+v", req)
		}
	}
}

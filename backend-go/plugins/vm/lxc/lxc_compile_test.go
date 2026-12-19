package lxc_test

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

func TestLXCPlugin_CompileTaskRequiresAction(t *testing.T) {
	p, ok := plugin.Get("vm/lxc")
	if !ok {
		t.Fatalf("vm/lxc not registered")
	}
	tcp, ok := p.(newapi.TaskCompileProvider)
	if !ok {
		t.Fatalf("vm/lxc does not implement newapi.TaskCompileProvider")
	}

	_, err := tcp.CompileTask(context.Background(), plugin.HostFacts{NodeID: "node-1"}, newapi.TaskRequest{})
	if err == nil {
		t.Fatal("expected an error when no action is provided")
	}
	if !strings.Contains(err.Error(), "action is required") {
		t.Fatalf("unexpected error: %v", err)
	}
}

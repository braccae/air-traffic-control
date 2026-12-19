package docker_test

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

func TestDockerCompile_EdgeCases(t *testing.T) {
	actor := dockerActor(t)
	facts := plugin.HostFacts{NodeID: "likes-it-cold", OSFamily: "linux"}

	stopTask, err := actor.Compile(facts, "stop", map[string]any{"name": "web"})
	if err != nil {
		t.Fatalf("compile stop failed: %v", err)
	}
	if stopTask.Steps[0].Params["state"] != "stopped" || stopTask.Name != "Stop container web" {
		t.Fatalf("unexpected stop task: %+v", stopTask)
	}

	rmTask, err := actor.Compile(facts, "rm", map[string]any{"container": "old"})
	if err != nil {
		t.Fatalf("compile rm failed: %v", err)
	}
	if rmTask.Steps[0].Params["state"] != "absent" || rmTask.Steps[0].Params["name"] != "old" {
		t.Fatalf("unexpected rm task: %+v", rmTask)
	}

	if _, err := actor.Compile(facts, "start", map[string]any{}); err == nil || !strings.Contains(err.Error(), "container name is required") {
		t.Fatalf("expected container name error, got %v", err)
	}
	if _, err := actor.Compile(facts, "pull", map[string]any{}); err == nil || !strings.Contains(err.Error(), "image reference is required") {
		t.Fatalf("expected image reference error, got %v", err)
	}
	if _, err := actor.Compile(facts, "bogus", map[string]any{"name": "web"}); err == nil || !strings.Contains(err.Error(), "unsupported docker action") {
		t.Fatalf("expected unsupported action error, got %v", err)
	}
}

func TestDockerCompileTask_RequiresAction(t *testing.T) {
	tcp, ok := dockerPlugin(t).(newapi.TaskCompileProvider)
	if !ok {
		t.Fatal("container/docker does not implement newapi.TaskCompileProvider")
	}
	_, err := tcp.CompileTask(context.Background(), plugin.HostFacts{OSFamily: "linux"}, newapi.TaskRequest{
		Type:     newapi.TaskTypePluginAction,
		PluginID: "container/docker",
	})
	if err == nil || !strings.Contains(err.Error(), "action is required") {
		t.Fatalf("expected action-required error, got %v", err)
	}
}

func TestDockerValidateAction_AliasesAndTrimming(t *testing.T) {
	mgmt, ok := dockerPlugin(t).(newapi.ManagementPlugin)
	if !ok {
		t.Fatal("container/docker does not implement newapi.ManagementPlugin")
	}
	facts := plugin.HostFacts{NodeID: "likes-it-cold", OSFamily: "linux"}

	cases := []struct {
		name   string
		action string
		opts   map[string]any
	}{
		{"delete alias", "delete", map[string]any{"name": "web"}},
		{"rm alias", "rm", map[string]any{"name": "web"}},
		{"pull_image alias", "pull_image", map[string]any{"image": "alpine:latest"}},
		{"trimmed name", "start", map[string]any{"name": "  web  "}},
		{"trimmed image", "pull", map[string]any{"image": "  alpine:latest  "}},
		{"container alias", "restart", map[string]any{"container": "web"}},
	}
	for _, tc := range cases {
		if err := mgmt.ValidateAction(facts, tc.action, tc.opts); err != nil {
			t.Errorf("%s: expected valid options, got %v", tc.name, err)
		}
	}
}

package taskapi_test

import (
	"context"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/taskapi"
)

// plainTestPlugin implements only the base plugin.Plugin interface.
type plainTestPlugin struct{}

func (p *plainTestPlugin) Meta() plugin.Meta {
	return plugin.Meta{ID: "system/plain-test", Kind: plugin.KindSystem, Name: "plain-test", Label: "Plain Test"}
}
func (p *plainTestPlugin) Compatible(plugin.HostFacts) bool  { return true }
func (p *plainTestPlugin) Requirements() plugin.Requirements { return plugin.Requirements{} }
func (p *plainTestPlugin) Probe(context.Context, plugin.Runner, plugin.HostFacts) (plugin.Detection, error) {
	return plugin.Detection{Detected: true}, nil
}

// actorOnlyTestPlugin implements plugin.Actor but not newapi.TaskCompileProvider.
type actorOnlyTestPlugin struct{}

func (p *actorOnlyTestPlugin) Meta() plugin.Meta {
	return plugin.Meta{ID: "system/actor-only-test", Kind: plugin.KindSystem, Name: "actor-only-test", Label: "Actor Only Test"}
}
func (p *actorOnlyTestPlugin) Compatible(plugin.HostFacts) bool  { return true }
func (p *actorOnlyTestPlugin) Requirements() plugin.Requirements { return plugin.Requirements{} }
func (p *actorOnlyTestPlugin) Probe(context.Context, plugin.Runner, plugin.HostFacts) (plugin.Detection, error) {
	return plugin.Detection{Detected: true}, nil
}
func (p *actorOnlyTestPlugin) Actions() []plugin.ActionSpec { return nil }
func (p *actorOnlyTestPlugin) Compile(_ plugin.HostFacts, action string, opts map[string]any) (plugin.TaskSpec, error) {
	pool, _ := opts["pool"].(string)
	return plugin.TaskSpec{Name: action + " " + pool}, nil
}

// globalActorPlugin is registered in the process-wide plugin registry so the
// nil-pluginRegistry lookup fallback can be exercised.
type globalActorPlugin struct{ *testStoragePlugin }

func (p *globalActorPlugin) Meta() plugin.Meta {
	meta := p.testStoragePlugin.Meta()
	meta.ID = "storage/global-actor-test"
	meta.Name = "global-actor-test"
	return meta
}

func (p *globalActorPlugin) TaskTypes() []newapi.TaskTypeSpec { return nil }

func TestFuncExecutorFallbacks(t *testing.T) {
	ctx := context.Background()
	facts := plugin.HostFacts{NodeID: "node-1"}

	noCompile := taskapi.NewFuncExecutor(taskapi.TaskTypeCustom, nil, nil)
	if _, err := noCompile.Compile(ctx, facts, taskapi.TaskParams{}); err == nil {
		t.Error("expected Compile without a compile callback to fail")
	}

	compileOnly := taskapi.NewFuncExecutor(taskapi.TaskTypeCustom,
		func(context.Context, plugin.HostFacts, taskapi.TaskParams) (plugin.TaskSpec, error) {
			return plugin.TaskSpec{Name: "compiled"}, nil
		}, nil)
	res, err := compileOnly.Execute(ctx, facts, taskapi.TaskParams{ID: "t-1", NodeID: "node-1", DryRun: true})
	if err != nil || !res.Success || res.Compiled == nil || res.Compiled.Name != "compiled" {
		t.Fatalf("expected compile fallback to succeed, got %+v err=%v", res, err)
	}
	if res.Changed {
		t.Error("dry-run fallback should not report Changed")
	}
	if res.TaskID != "t-1" || res.NodeID != "node-1" || res.Type != taskapi.TaskTypeCustom {
		t.Errorf("expected result metadata to be populated, got %+v", res)
	}

	failing := taskapi.NewFuncExecutor(taskapi.TaskTypeCustom,
		func(context.Context, plugin.HostFacts, taskapi.TaskParams) (plugin.TaskSpec, error) {
			return plugin.TaskSpec{}, context.DeadlineExceeded
		}, nil)
	res, err = failing.Execute(ctx, facts, taskapi.TaskParams{ID: "t-2", NodeID: "node-1"})
	if err == nil || res.Success || res.Error == "" {
		t.Fatalf("expected compile fallback error to surface, got %+v err=%v", res, err)
	}

	partial := taskapi.NewFuncExecutor(taskapi.TaskTypeHostProbe, nil,
		func(context.Context, plugin.HostFacts, taskapi.TaskParams) (taskapi.TaskResult, error) {
			return taskapi.TaskResult{Success: true}, nil
		})
	res, err = partial.Execute(ctx, facts, taskapi.TaskParams{ID: "t-3", NodeID: "node-3"})
	if err != nil || !res.Success {
		t.Fatalf("expected execute callback to succeed, got %+v err=%v", res, err)
	}
	if res.Type != taskapi.TaskTypeHostProbe || res.NodeID != "node-3" || res.TaskID != "t-3" {
		t.Errorf("expected empty result fields to be filled from the executor, got %+v", res)
	}

	full := taskapi.NewFuncExecutor(taskapi.TaskTypeHostProbe, nil,
		func(context.Context, plugin.HostFacts, taskapi.TaskParams) (taskapi.TaskResult, error) {
			return taskapi.TaskResult{Success: true, Type: "explicit", NodeID: "explicit-node", TaskID: "explicit-id", DurationMs: 5}, nil
		})
	res, err = full.Execute(ctx, facts, taskapi.TaskParams{ID: "ignored", NodeID: "ignored"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Type != "explicit" || res.NodeID != "explicit-node" || res.TaskID != "explicit-id" || res.DurationMs != 5 {
		t.Errorf("expected explicit result fields to be preserved, got %+v", res)
	}

	execErr := taskapi.NewFuncExecutor(taskapi.TaskTypeHostProbe, nil,
		func(context.Context, plugin.HostFacts, taskapi.TaskParams) (taskapi.TaskResult, error) {
			return taskapi.TaskResult{Success: false}, context.Canceled
		})
	if _, err := execErr.Execute(ctx, facts, taskapi.TaskParams{}); err == nil {
		t.Error("expected execute callback error to propagate")
	}
}

func TestPluginActionExecutorResolution(t *testing.T) {
	ctx := context.Background()
	facts := plugin.HostFacts{NodeID: "node-1"}
	pReg := plugin.NewRegistry()
	for _, p := range []plugin.Plugin{&testStoragePlugin{}, &plainTestPlugin{}, &actorOnlyTestPlugin{}} {
		if err := pReg.Register(p); err != nil {
			t.Fatalf("register %s: %v", p.Meta().ID, err)
		}
	}

	if got := taskapi.NewPluginActionExecutor(pReg, "").Type(); got != taskapi.TaskTypePluginAction {
		t.Errorf("empty task type should default to plugin_action, got %q", got)
	}
	exec := taskapi.NewPluginActionExecutor(pReg, taskapi.TaskTypePluginAction)

	if _, err := exec.Compile(ctx, facts, taskapi.TaskParams{}); err == nil {
		t.Error("expected missing pluginId to fail compilation")
	}
	if _, err := exec.Compile(ctx, facts, taskapi.TaskParams{PluginID: "storage/missing"}); err == nil {
		t.Error("expected unknown plugin to fail compilation")
	}

	// pluginId supplied through Options instead of the top-level field.
	spec, err := exec.Compile(ctx, facts, taskapi.TaskParams{Options: map[string]any{"pluginId": "storage/zfs-test"}})
	if err != nil || spec.Name != "ZFS  on " {
		t.Errorf("expected options pluginId to resolve via TaskCompileProvider, got %q err=%v", spec.Name, err)
	}

	// Explicit action on TaskTypePluginAction prefers Actor.Compile.
	spec, err = exec.Compile(ctx, facts, taskapi.TaskParams{
		PluginID: "storage/zfs-test",
		Action:   "scrub",
		Options:  map[string]any{"pool": "tank"},
	})
	if err != nil || spec.Name != "Scrub tank" {
		t.Errorf("expected Actor compile, got %q err=%v", spec.Name, err)
	}

	// Actor compile with nil Options must not panic.
	spec, err = exec.Compile(ctx, facts, taskapi.TaskParams{PluginID: "storage/zfs-test", Action: "scrub"})
	if err != nil || spec.Name != "Scrub " {
		t.Errorf("expected Actor compile with nil options, got %q err=%v", spec.Name, err)
	}

	// No action: the TaskCompileProvider path wins.
	spec, err = exec.Compile(ctx, facts, taskapi.TaskParams{
		PluginID: "storage/zfs-test",
		Options:  map[string]any{"pool": "tank", "operation": "trim"},
	})
	if err != nil || spec.Name != "ZFS trim on tank" {
		t.Errorf("expected TaskCompileProvider compile, got %q err=%v", spec.Name, err)
	}

	// Actor-only plugin takes the action from Options.
	spec, err = exec.Compile(ctx, facts, taskapi.TaskParams{
		PluginID: "system/actor-only-test",
		Options:  map[string]any{"action": "restart", "pool": "tank"},
	})
	if err != nil || spec.Name != "restart tank" {
		t.Errorf("expected actor compile from options action, got %q err=%v", spec.Name, err)
	}
	if _, err := exec.Compile(ctx, facts, taskapi.TaskParams{PluginID: "system/actor-only-test"}); err == nil {
		t.Error("expected missing action on actor-only plugin to fail")
	}

	// Plugin implementing neither Actor nor TaskCompileProvider.
	if _, err := exec.Compile(ctx, facts, taskapi.TaskParams{PluginID: "system/plain-test", Action: "x"}); err == nil {
		t.Error("expected plugin without Actor or TaskCompileProvider to fail")
	}

	res, err := exec.Execute(ctx, facts, taskapi.TaskParams{
		ID:       "exec-1",
		NodeID:   "node-1",
		PluginID: "storage/zfs-test",
		Action:   "scrub",
		Options:  map[string]any{"pool": "tank"},
	})
	if err != nil || !res.Success || res.Compiled == nil || !res.Changed {
		t.Fatalf("expected plugin action execution to succeed, got %+v err=%v", res, err)
	}

	dryRun, err := exec.Execute(ctx, facts, taskapi.TaskParams{
		PluginID: "storage/zfs-test",
		Action:   "scrub",
		DryRun:   true,
		Options:  map[string]any{"pool": "tank"},
	})
	if err != nil || dryRun.Changed {
		t.Errorf("dry-run execution should not report Changed, got %+v err=%v", dryRun, err)
	}

	badRes, err := exec.Execute(ctx, facts, taskapi.TaskParams{PluginID: "storage/missing"})
	if err == nil || badRes.Success || badRes.Error == "" {
		t.Errorf("expected execute failure to be structured, got %+v err=%v", badRes, err)
	}
}

func TestPluginActionExecutorGlobalRegistryFallback(t *testing.T) {
	const pluginID = "storage/global-actor-test"
	if _, ok := plugin.Get(pluginID); !ok {
		if err := plugin.Register(&globalActorPlugin{&testStoragePlugin{}}); err != nil {
			t.Fatalf("register global plugin: %v", err)
		}
	}

	exec := taskapi.NewPluginActionExecutor(nil, taskapi.TaskTypePluginAction)
	spec, err := exec.Compile(context.Background(), plugin.HostFacts{}, taskapi.TaskParams{
		PluginID: pluginID,
		Action:   "scrub",
		Options:  map[string]any{"pool": "global"},
	})
	if err != nil || spec.Name != "Scrub global" {
		t.Errorf("expected global plugin lookup to compile, got %q err=%v", spec.Name, err)
	}
}

package taskapi_test

import (
	"context"
	"sync"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/taskapi"
)

// globalProviderPlugin contributes a task type without a PluginID so the
// registry's plugin-sync fallback can be exercised.
type globalProviderPlugin struct{ *testStoragePlugin }

func (p *globalProviderPlugin) Meta() plugin.Meta {
	meta := p.testStoragePlugin.Meta()
	meta.ID = "storage/global-provider-test"
	meta.Name = "global-provider-test"
	return meta
}

func (p *globalProviderPlugin) TaskTypes() []newapi.TaskTypeSpec {
	return []newapi.TaskTypeSpec{{Type: "global_provider_task", Label: "Global Provider Task"}}
}

func TestRegisterTypeAndExecutor(t *testing.T) {
	reg := taskapi.NewRegistry()

	if err := reg.RegisterType(taskapi.TaskTypeSpec{}); err == nil {
		t.Error("expected empty task type to be rejected")
	}
	if err := reg.RegisterType(taskapi.TaskTypeSpec{Type: "custom_x"}); err == nil {
		t.Error("expected empty label to be rejected")
	}

	pluginSpec := taskapi.TaskTypeSpec{Type: "custom_x", Label: "Plugin X", PluginID: "storage/zfs-test"}
	if err := reg.RegisterType(pluginSpec); err != nil {
		t.Fatalf("register plugin-specific spec: %v", err)
	}
	if spec, ok := reg.GetType("custom_x", "storage/zfs-test"); !ok || spec.PluginID != "storage/zfs-test" {
		t.Errorf("expected plugin-specific lookup to succeed, got %+v ok=%v", spec, ok)
	}
	if spec, ok := reg.GetType("custom_x", "other/plugin"); !ok || spec.PluginID != "storage/zfs-test" {
		t.Errorf("expected lookup to fall back to specsByType, got %+v ok=%v", spec, ok)
	}
	if spec, ok := reg.GetType("custom_x", "   "); !ok || spec.PluginID != "storage/zfs-test" {
		t.Errorf("expected blank pluginID to be ignored, got %+v ok=%v", spec, ok)
	}

	if err := reg.RegisterType(taskapi.TaskTypeSpec{Type: "custom_x", Label: "Plain X"}); err != nil {
		t.Fatalf("register plain spec: %v", err)
	}
	if spec, ok := reg.GetType("custom_x"); !ok || spec.Label != "Plain X" {
		t.Errorf("expected plain registration to replace specsByType, got %+v ok=%v", spec, ok)
	}

	if err := reg.RegisterType(taskapi.TaskTypeSpec{Type: "custom_x", Label: "Second Plugin X", PluginID: "storage/second"}); err != nil {
		t.Fatalf("register second plugin-specific spec: %v", err)
	}
	if spec, ok := reg.GetType("custom_x"); !ok || spec.Label != "Plain X" {
		t.Errorf("plugin-specific registration must not overwrite specsByType, got %+v", spec)
	}

	if err := reg.RegisterExecutor(nil); err == nil {
		t.Error("expected nil executor to be rejected")
	}
	if err := reg.RegisterExecutor(taskapi.NewFuncExecutor("", nil, nil)); err == nil {
		t.Error("expected empty executor type to be rejected")
	}
	exec := taskapi.NewFuncExecutor("custom_x", nil, nil)
	if err := reg.RegisterExecutor(exec); err != nil {
		t.Fatalf("register executor: %v", err)
	}
	if got, ok := reg.GetExecutor("custom_x"); !ok || got != exec {
		t.Errorf("expected registered executor to be returned, got %+v ok=%v", got, ok)
	}
}

func TestRegistryCompileAndExecuteBranches(t *testing.T) {
	ctx := context.Background()
	facts := plugin.HostFacts{NodeID: "node-1", OSFamily: "linux"}
	reg := taskapi.NewRegistry()

	if _, err := reg.Compile(ctx, facts, taskapi.TaskParams{Type: "unknown_type", NodeID: "node-1"}); err == nil {
		t.Error("expected unknown type to fail compilation")
	}
	if _, err := reg.Compile(ctx, facts, taskapi.TaskParams{Type: taskapi.TaskTypeServiceControl, NodeID: "node-1"}); err == nil {
		t.Error("expected validation failure for missing required parameters")
	}
	spec, err := reg.Compile(ctx, facts, taskapi.TaskParams{
		Type:    taskapi.TaskTypeServiceControl,
		NodeID:  "node-1",
		Options: map[string]any{"service": "sshd.service", "state": "started"},
	})
	if err != nil || len(spec.Steps) != 1 {
		t.Fatalf("expected service control compilation to succeed, got %+v err=%v", spec, err)
	}

	res, err := reg.Execute(ctx, facts, taskapi.TaskParams{ID: "u-1", Type: "unknown_type", NodeID: "node-1"})
	if err == nil || res.Success || res.Error == "" || res.TaskID != "u-1" {
		t.Errorf("expected structured unknown-type failure, got %+v err=%v", res, err)
	}
	res, err = reg.Execute(ctx, facts, taskapi.TaskParams{ID: "u-2", Type: taskapi.TaskTypeServiceControl, NodeID: "node-1"})
	if err == nil || res.Success || res.Error == "" || res.TaskID != "u-2" {
		t.Errorf("expected structured validation failure, got %+v err=%v", res, err)
	}

	pReg := plugin.NewRegistry()
	if err := pReg.Register(&testStoragePlugin{}); err != nil {
		t.Fatalf("register plugin: %v", err)
	}
	reg = taskapi.NewRegistry(pReg)
	if err := reg.RegisterType(taskapi.TaskTypeSpec{Type: "plugin_orphan", Label: "Plugin Orphan", PluginID: "storage/zfs-test"}); err != nil {
		t.Fatalf("register orphan type: %v", err)
	}
	if err := reg.RegisterType(taskapi.TaskTypeSpec{Type: "plain_orphan", Label: "Plain Orphan"}); err != nil {
		t.Fatalf("register plain orphan type: %v", err)
	}

	spec, err = reg.Compile(ctx, facts, taskapi.TaskParams{
		Type:     "plugin_orphan",
		NodeID:   "node-1",
		PluginID: "storage/zfs-test",
		Options:  map[string]any{"pool": "tank"},
	})
	if err != nil || spec.Name != "ZFS  on tank" {
		t.Errorf("expected plugin executor fallback to compile, got %q err=%v", spec.Name, err)
	}
	if _, err := reg.Compile(ctx, facts, taskapi.TaskParams{Type: "plain_orphan", NodeID: "node-1"}); err == nil {
		t.Error("expected missing executor without pluginID to fail compilation")
	}

	res, err = reg.Execute(ctx, facts, taskapi.TaskParams{
		ID:       "orphan-1",
		Type:     "plugin_orphan",
		NodeID:   "node-1",
		PluginID: "storage/zfs-test",
		Options:  map[string]any{"pool": "tank"},
	})
	if err != nil || !res.Success || res.Compiled == nil {
		t.Errorf("expected plugin executor fallback to execute, got %+v err=%v", res, err)
	}
	res, err = reg.Execute(ctx, facts, taskapi.TaskParams{ID: "orphan-2", Type: "plain_orphan", NodeID: "node-1"})
	if err == nil || res.Success || res.Error == "" {
		t.Errorf("expected missing executor without pluginID to fail execution, got %+v err=%v", res, err)
	}
}

func TestNewAPIUsesProvidedRegistries(t *testing.T) {
	reg := taskapi.NewRegistry()
	api := taskapi.NewAPI(taskapi.APIOptions{Registry: reg})
	if api.Registry() != reg {
		t.Error("expected explicit registry to be used")
	}
	if got := taskapi.NewAPI().Registry(); got != taskapi.DefaultRegistry() {
		t.Error("expected the default registry when no options are given")
	}
}

func TestDefaultRegistrySyncsGlobalPlugins(t *testing.T) {
	if taskapi.DefaultRegistry() == nil {
		t.Fatal("expected a process-wide default registry")
	}

	const pluginID = "storage/global-provider-test"
	if _, ok := plugin.Get(pluginID); !ok {
		if err := plugin.Register(&globalProviderPlugin{&testStoragePlugin{}}); err != nil {
			t.Fatalf("register global provider plugin: %v", err)
		}
	}

	found := false
	for _, spec := range taskapi.DefaultRegistry().ListTypes() {
		if spec.Type == "global_provider_task" {
			found = true
			if spec.PluginID != pluginID {
				t.Errorf("expected plugin ID %q to be filled in, got %q", pluginID, spec.PluginID)
			}
		}
	}
	if !found {
		t.Error("expected globally registered provider task type in the default registry")
	}
}

func TestRegistryConcurrentAccess(t *testing.T) {
	reg := taskapi.NewRegistry()
	specs := []taskapi.TaskTypeSpec{
		{Type: "conc_a", Label: "Conc A"},
		{Type: "conc_b", Label: "Conc B", PluginID: "storage/concurrent"},
	}
	exec := taskapi.NewFuncExecutor("conc_a", nil, nil)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				spec := specs[(worker+j)%len(specs)]
				_ = reg.RegisterType(spec)
				_, _ = reg.GetType(spec.Type)
				_ = reg.ListTypes()
				_ = reg.RegisterExecutor(exec)
				_, _ = reg.GetExecutor("conc_a")
			}
		}(i)
	}
	wg.Wait()

	if got := len(reg.ListTypes()); got < len(specs) {
		t.Errorf("expected at least %d types after concurrent registration, got %d", len(specs), got)
	}
}

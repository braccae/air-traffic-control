package plugin

import (
	"context"
	"testing"
)

type settingsOnlyPlugin struct {
	unitPlugin
	page SettingsPage
}

func (p *settingsOnlyPlugin) SettingsPage() SettingsPage { return p.page }

type categorizedOnlyPlugin struct {
	unitPlugin
	page SettingsPage
	cat  CategorizedSettingsPage
}

func (p *categorizedOnlyPlugin) SettingsPage() SettingsPage { return p.page }

func (p *categorizedOnlyPlugin) CategorizedSettingsPage() CategorizedSettingsPage { return p.cat }

type nodeTypePlugin struct {
	unitPlugin
	types []NodeTypeSpec
}

func (p *nodeTypePlugin) NodeTypes() []NodeTypeSpec { return p.types }

type taskTypePlugin struct {
	unitPlugin
	types []TaskTypeSpec
}

func (p *taskTypePlugin) TaskTypes() []TaskTypeSpec { return p.types }

type cmProvider struct {
	entries []ContextMenuEntry
}

func (p *cmProvider) ContextMenuEntries(ctx context.Context, h HostFacts) []ContextMenuEntry {
	return p.entries
}

func TestRegistry_RegisterErrorBranches(t *testing.T) {
	reg := NewRegistry()

	if err := reg.Register(nil); err == nil {
		t.Fatal("expected nil plugin to be rejected")
	}
	if err := reg.Register(&unitPlugin{}); err == nil {
		t.Fatal("expected an empty plugin ID to be rejected")
	}
	for _, id := range []string{"a/b/c", "/name", "kind/"} {
		if err := reg.Register(&unitPlugin{meta: Meta{ID: id}}); err == nil {
			t.Errorf("expected plugin ID %q to be rejected", id)
		}
	}

	badScope := &settingsOnlyPlugin{
		unitPlugin: unitPlugin{meta: Meta{ID: "demo/bad-scope", Kind: "demo"}},
		page:       SettingsPage{ID: "demo/bad-scope", Scope: "bogus", Category: "x"},
	}
	if err := reg.Register(badScope); err == nil {
		t.Fatal("expected an invalid settings page scope to be rejected")
	}

	badNodeType := &nodeTypePlugin{
		unitPlugin: unitPlugin{meta: Meta{ID: "demo/bad-node", Kind: "demo"}},
		types:      []NodeTypeSpec{{Label: "No type", DefaultOSFamily: "linux"}},
	}
	if err := reg.Register(badNodeType); err == nil {
		t.Fatal("expected an invalid node type to be rejected")
	}

	badTaskType := &taskTypePlugin{
		unitPlugin: unitPlugin{meta: Meta{ID: "demo/bad-task", Kind: "demo"}},
		types:      []TaskTypeSpec{{Label: "No type"}},
	}
	if err := reg.Register(badTaskType); err == nil {
		t.Fatal("expected a task type without a type to be rejected")
	}
	badTaskLabel := &taskTypePlugin{
		unitPlugin: unitPlugin{meta: Meta{ID: "demo/bad-task-label", Kind: "demo"}},
		types:      []TaskTypeSpec{{Type: TaskTypeCustom}},
	}
	if err := reg.Register(badTaskLabel); err == nil {
		t.Fatal("expected a task type without a label to be rejected")
	}

	// A page with no scope/category defaults from its page ID.
	defaults := &settingsOnlyPlugin{
		unitPlugin: unitPlugin{meta: Meta{ID: "demo/defaults", Kind: "demo"}},
		page:       SettingsPage{ID: "demo/defaults"},
	}
	if err := reg.Register(defaults); err != nil {
		t.Fatalf("register defaults: %v", err)
	}
	cat, ok := reg.GetCategorizedSettingsPage("demo/defaults")
	if !ok || cat.Scope != SettingsScopeDatacenter || cat.Category != "demo" {
		t.Fatalf("unexpected defaults: %+v (ok=%v)", cat, ok)
	}
}

func TestRegistry_NodeTypeValidation(t *testing.T) {
	reg := NewRegistry()
	cases := []struct {
		name string
		spec NodeTypeSpec
	}{
		{"empty type", NodeTypeSpec{}},
		{"empty label", NodeTypeSpec{Type: "x"}},
		{"empty os family", NodeTypeSpec{Type: "x", Label: "X"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := reg.RegisterNodeType(tc.spec); err == nil {
				t.Fatalf("expected %+v to be rejected", tc.spec)
			}
		})
	}
}

func TestRegistry_ContextMenuProviders(t *testing.T) {
	reg := NewRegistry()

	if err := reg.RegisterContextMenuProvider("", &cmProvider{}); err == nil {
		t.Fatal("expected an empty provider ID to be rejected")
	}
	if err := reg.RegisterContextMenuProvider("p", nil); err == nil {
		t.Fatal("expected a nil provider to be rejected")
	}

	beta := &cmProvider{entries: []ContextMenuEntry{
		{ID: "node-1", Target: TargetNode, Label: "Node", Order: 5},
		{ID: "any", Label: "Any", Order: 5},
	}}
	alpha := &cmProvider{entries: []ContextMenuEntry{
		{ID: "container-1", Target: TargetContainer, Label: "Container", Order: 1},
	}}
	if err := reg.RegisterContextMenuProvider("beta", beta); err != nil {
		t.Fatalf("register beta: %v", err)
	}
	if err := reg.RegisterContextMenuProvider("alpha", alpha); err != nil {
		t.Fatalf("register alpha: %v", err)
	}
	if err := reg.RegisterContextMenuProvider("beta", beta); err == nil {
		t.Fatal("expected a duplicate provider ID to be rejected")
	}

	providers := reg.ListContextMenuProviders()
	if len(providers) != 2 || providers[0] != alpha || providers[1] != beta {
		t.Fatalf("providers not sorted by ID: %+v", providers)
	}

	all := reg.ListContextMenuEntries(context.Background(), "", HostFacts{})
	if len(all) != 3 {
		t.Fatalf("expected 3 entries, got %+v", all)
	}
	if all[0].ID != "container-1" || all[0].PluginID != "alpha" {
		t.Errorf("entry 0 = %+v, want container-1 from alpha", all[0])
	}
	if all[1].ID != "any" || all[2].ID != "node-1" {
		t.Errorf("unexpected order: %+v", all)
	}
	if all[1].Target != "" {
		t.Errorf("target-less entry should keep its empty target when no filter is set: %+v", all[1])
	}

	nodeEntries := reg.ListContextMenuEntries(context.Background(), TargetNode, HostFacts{})
	if len(nodeEntries) != 2 {
		t.Fatalf("expected 2 node entries, got %+v", nodeEntries)
	}
	for _, entry := range nodeEntries {
		if entry.Target != TargetNode {
			t.Errorf("entry %s target = %q, want node", entry.ID, entry.Target)
		}
	}
}

func TestRegistry_TaskTypeErrorsAndSorting(t *testing.T) {
	reg := NewRegistry()

	if err := reg.RegisterTaskType(TaskTypeSpec{}); err == nil {
		t.Fatal("expected a task type without a type to be rejected")
	}
	if err := reg.RegisterTaskType(TaskTypeSpec{Type: TaskTypeCustom}); err == nil {
		t.Fatal("expected a task type without a label to be rejected")
	}

	spec := TaskTypeSpec{Type: TaskTypeCustom, Label: "Custom", PluginID: "demo/x"}
	if err := reg.RegisterTaskType(spec); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := reg.RegisterTaskType(spec); err == nil {
		t.Fatal("expected a duplicate task type to be rejected")
	}

	// Same Type with different PluginIDs sorts by PluginID.
	if err := reg.RegisterTaskType(TaskTypeSpec{Type: TaskTypeHostProbe, Label: "Probe"}); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := reg.RegisterTaskType(TaskTypeSpec{Type: TaskTypeHostProbe, Label: "Probe 2", PluginID: "aaa/x"}); err != nil {
		t.Fatalf("register: %v", err)
	}
	list := reg.ListTaskTypes()
	if len(list) != 3 {
		t.Fatalf("expected 3 task types, got %+v", list)
	}
	if list[0].Type != TaskTypeCustom || list[1].Type != TaskTypeHostProbe || list[1].PluginID != "" || list[2].PluginID != "aaa/x" {
		t.Fatalf("unexpected task type order: %+v", list)
	}
}

func TestResolveCategorizedSettingsPage(t *testing.T) {
	if got := ResolveCategorizedSettingsPage(nil); got.Scope != SettingsScopeDatacenter || got.Category != "general" {
		t.Fatalf("nil provider = %+v, want datacenter/general", got)
	}

	plain := &settingsOnlyPlugin{page: SettingsPage{ID: "network/interfaces"}}
	if got := ResolveCategorizedSettingsPage(plain); got.Scope != SettingsScopeDatacenter || got.Category != "network" {
		t.Fatalf("plain = %+v, want datacenter/network", got)
	}

	scoped := &settingsOnlyPlugin{page: SettingsPage{ID: "network/interfaces", Scope: SettingsScopeNode, Category: "  "}}
	if got := ResolveCategorizedSettingsPage(scoped); got.Scope != SettingsScopeNode || got.Category != "network" {
		t.Fatalf("scoped = %+v, want node/network", got)
	}

	emptyCat := &categorizedOnlyPlugin{
		page: SettingsPage{ID: "demo/x"},
		cat:  CategorizedSettingsPage{},
	}
	if got := ResolveCategorizedSettingsPage(emptyCat); got.ID != "demo/x" || got.Scope != SettingsScopeDatacenter || got.Category != "demo" {
		t.Fatalf("categorized empty = %+v, want demo/x datacenter/demo", got)
	}

	blankCat := &categorizedOnlyPlugin{
		cat: CategorizedSettingsPage{SettingsPage: SettingsPage{ID: "storage/zfs"}, Scope: SettingsScopeNode, Category: "  "},
	}
	if got := ResolveCategorizedSettingsPage(blankCat); got.ID != "storage/zfs" || got.Scope != SettingsScopeNode || got.Category != "storage" {
		t.Fatalf("categorized blank = %+v, want storage/zfs node/storage", got)
	}

	explicit := &categorizedOnlyPlugin{
		cat: CategorizedSettingsPage{SettingsPage: SettingsPage{ID: "demo/y"}, Scope: SettingsScopeNode, Category: "explicit"},
	}
	if got := ResolveCategorizedSettingsPage(explicit); got.Category != "explicit" || got.Scope != SettingsScopeNode {
		t.Fatalf("categorized explicit = %+v, want node/explicit", got)
	}
}

func TestValidateCategorizedSettingsPage(t *testing.T) {
	cases := []struct {
		name    string
		page    CategorizedSettingsPage
		wantErr bool
	}{
		{"empty id", CategorizedSettingsPage{Scope: SettingsScopeNode, Category: "x"}, true},
		{"bad scope", CategorizedSettingsPage{ID: "a/b", Scope: "bogus", Category: "x"}, true},
		{"empty category", CategorizedSettingsPage{ID: "a/b", Scope: SettingsScopeNode}, true},
		{"valid", CategorizedSettingsPage{ID: "a/b", Scope: SettingsScopeNode, Category: "x"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateCategorizedSettingsPage(tc.page); (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestRegistry_SettingsPageListing(t *testing.T) {
	reg := NewRegistry()
	for _, page := range []SettingsPage{
		{ID: "demo/b", Order: 5},
		{ID: "demo/a", Order: 5},
		{ID: "demo/c", Order: 1},
	} {
		if err := reg.Register(&settingsOnlyPlugin{
			unitPlugin: unitPlugin{meta: Meta{ID: page.ID, Kind: "demo"}},
			page:       page,
		}); err != nil {
			t.Fatalf("register %s: %v", page.ID, err)
		}
	}

	pages := reg.ListCategorizedSettingsPages()
	if len(pages) != 3 || pages[0].ID != "demo/c" || pages[1].ID != "demo/a" || pages[2].ID != "demo/b" {
		t.Fatalf("unexpected order: %+v", pages)
	}
	if all := reg.ListSettingsPagesByCategory(""); len(all) != 3 {
		t.Fatalf("empty category filter should return all pages, got %+v", all)
	}
	if byCat := reg.ListSettingsPagesByCategory("DEMO"); len(byCat) != 3 {
		t.Fatalf("category filter should be case-insensitive, got %+v", byCat)
	}
	if allScopes := reg.ListSettingsPagesByScope(""); len(allScopes) != 3 {
		t.Fatalf("empty scope filter should return all pages, got %+v", allScopes)
	}
}

func TestGlobalRegistryWrappers(t *testing.T) {
	swapDefaultRegistry(t)
	if DefaultRegistry() != defaultRegistry {
		t.Fatal("DefaultRegistry did not return the process registry")
	}

	p := &settingsOnlyPlugin{
		unitPlugin: unitPlugin{meta: Meta{ID: "storage/global-test", Kind: KindStorage, Name: "global-test", Order: 1}},
		page:       SettingsPage{ID: "storage/global-settings", Order: 2},
	}
	if err := Register(p); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if _, ok := Get("storage/global-test"); !ok {
		t.Fatal("Get did not find the global plugin")
	}
	if len(List()) != 1 || len(ListByKind(KindStorage)) != 1 || len(FilterCompatible(HostFacts{OSFamily: "linux"})) != 1 {
		t.Fatal("global plugin listings are inconsistent")
	}

	if len(ListSettingsPages()) != 1 || len(ListCategorizedSettingsPages()) != 1 ||
		len(ListSettingsPagesByScope(SettingsScopeDatacenter)) != 1 || len(ListSettingsPagesByCategory("storage")) != 1 {
		t.Fatal("global settings listings are inconsistent")
	}
	if _, ok := GetSettingsPage("storage/global-settings"); !ok {
		t.Fatal("GetSettingsPage did not find the global page")
	}
	if _, ok := GetCategorizedSettingsPage("storage/global-settings"); !ok {
		t.Fatal("GetCategorizedSettingsPage did not find the global page")
	}

	if err := RegisterNodeType(NodeTypeSpec{Type: NodeTypeProxmox, Label: "Proxmox", DefaultOSFamily: "linux"}); err != nil {
		t.Fatalf("RegisterNodeType: %v", err)
	}
	if _, ok := GetNodeType(NodeTypeProxmox); !ok || len(ListNodeTypes()) != 1 {
		t.Fatal("global node types are inconsistent")
	}

	if err := RegisterContextMenuProvider("menu", &cmProvider{entries: []ContextMenuEntry{{ID: "m", Target: TargetNode, Label: "M"}}}); err != nil {
		t.Fatalf("RegisterContextMenuProvider: %v", err)
	}
	if len(ListContextMenuProviders()) != 1 || len(ListContextMenuEntries(context.Background(), TargetNode, HostFacts{})) != 1 {
		t.Fatal("global context menus are inconsistent")
	}

	if err := RegisterTaskType(TaskTypeSpec{Type: TaskTypeCustom, Label: "Custom"}); err != nil {
		t.Fatalf("RegisterTaskType: %v", err)
	}
	if _, ok := GetTaskType(TaskTypeCustom); !ok || len(ListTaskTypes()) != 1 {
		t.Fatal("global task types are inconsistent")
	}
}

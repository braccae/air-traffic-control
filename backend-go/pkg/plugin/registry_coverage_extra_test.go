package plugin

import (
	"context"
	"testing"
)

// TestRegistryCoverageSortAndScopeBranches covers the node-scope dispatch of
// ListSettingsPagesByCategory and the final tie-breakers of the node-type and
// context-menu sorts.
func TestRegistryCoverageSortAndScopeBranches(t *testing.T) {
	reg := NewRegistry()

	// Node scope dispatch, even with no pages registered.
	if got := reg.ListSettingsPagesByCategory(string(SettingsScopeNode)); len(got) != 0 {
		t.Fatalf("node-scope listing = %+v, want empty", got)
	}

	// Equal Order sorts node types by Type.
	for _, spec := range []NodeTypeSpec{
		{Type: NodeTypeProxmox, Label: "Proxmox", DefaultOSFamily: "linux", Order: 1},
		{Type: NodeTypeContainerHost, Label: "Container Host", DefaultOSFamily: "linux", Order: 1},
	} {
		if err := reg.RegisterNodeType(spec); err != nil {
			t.Fatalf("RegisterNodeType(%s): %v", spec.Type, err)
		}
	}
	types := reg.ListNodeTypes()
	if len(types) != 2 || types[0].Type != NodeTypeContainerHost || types[1].Type != NodeTypeProxmox {
		t.Fatalf("node types not sorted by Type on equal Order: %+v", types)
	}

	// Equal Order and Label sorts context-menu entries by ID.
	menuReg := NewRegistry()
	if err := menuReg.RegisterContextMenuProvider("provider", &cmProvider{entries: []ContextMenuEntry{
		{ID: "b-entry", Label: "Same", Order: 1},
		{ID: "a-entry", Label: "Same", Order: 1},
	}}); err != nil {
		t.Fatalf("RegisterContextMenuProvider: %v", err)
	}
	entries := menuReg.ListContextMenuEntries(context.Background(), "", HostFacts{})
	if len(entries) != 2 || entries[0].ID != "a-entry" || entries[1].ID != "b-entry" {
		t.Fatalf("context menu entries not sorted by ID: %+v", entries)
	}
}

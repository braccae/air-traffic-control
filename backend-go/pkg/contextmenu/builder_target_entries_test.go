package contextmenu_test

import (
	"testing"

	"air-traffic-control/backend/pkg/contextmenu"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

func TestBuilder_WithTargetOverridesDefaultForSubsequentItems(t *testing.T) {
	b := contextmenu.NewBuilder("storage/zfs", contextmenu.TargetStorage)

	b.WithTarget(contextmenu.TargetNode)
	items := b.AddAction("node-op", "Node Op", "terminal", "open", 1).Build()
	if len(items) != 1 {
		t.Fatalf("expected 1 item, got %d", len(items))
	}
	if items[0].Target != contextmenu.TargetNode {
		t.Fatalf("expected item target to follow WithTarget, got %q", items[0].Target)
	}

	// An empty target must not clobber the previously configured one.
	b.WithTarget("")
	b.AddAction("storage-op", "Storage Op", "database", "scrub", 2)
	items = b.Build()
	if got := items[1].Target; got != contextmenu.TargetNode {
		t.Fatalf("expected empty WithTarget to keep the previous target, got %q", got)
	}
}

func TestBuilder_AddEntriesConvertsNewAPIEntries(t *testing.T) {
	b := contextmenu.NewBuilder("storage/zfs", contextmenu.TargetStorage)
	got := b.AddEntries(
		newapi.ContextMenuEntry{ID: "scrub", Label: "Scrub", Target: contextmenu.TargetStorage, Order: 2},
		newapi.ContextMenuEntry{
			ID:     "snapshots",
			Label:  "Snapshots",
			Target: contextmenu.TargetStorage,
			Order:  1,
			Children: []newapi.ContextMenuEntry{
				{ID: "snap-create", Label: "Create Snapshot"},
			},
		},
	)
	if got != b {
		t.Fatal("expected AddEntries to return the builder for chaining")
	}

	items := b.Build()
	if len(items) != 2 || items[0].ID != "snapshots" || items[1].ID != "scrub" {
		t.Fatalf("expected converted entries sorted by order, got %+v", items)
	}
	if items[0].PluginID != "storage/zfs" {
		t.Errorf("expected builder plugin ID on converted entries, got %q", items[0].PluginID)
	}
	if len(items[0].Children) != 1 || items[0].Children[0].ID != "snap-create" {
		t.Fatalf("expected nested entry to be converted, got %+v", items[0].Children)
	}
	if items[0].Kind != contextmenu.ItemKindSubmenu {
		t.Errorf("expected entry with children to become a submenu, got %q", items[0].Kind)
	}
}

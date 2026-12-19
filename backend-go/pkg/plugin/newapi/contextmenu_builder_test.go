package newapi_test

import (
	"testing"

	"air-traffic-control/backend/pkg/plugin/newapi"
)

func TestContextMenuBuilder_AddEntryDefaultsAndOverrides(t *testing.T) {
	builder := newapi.NewContextMenuBuilder("  storage/zfs  ").
		WithTarget(newapi.TargetStorage).
		WithGroup("  zfs  ")

	builder.AddEntry(newapi.ContextMenuEntry{ID: "defaults", Label: "Defaults", Order: 1})
	builder.AddEntry(newapi.ContextMenuEntry{
		ID:       "explicit",
		PluginID: "network/nftables",
		Target:   newapi.TargetFirewall,
		Group:    "firewall",
		Label:    "Explicit",
		Order:    2,
	})

	entries := builder.Build()
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}

	defaults := entries[0]
	if defaults.PluginID != "storage/zfs" {
		t.Errorf("expected trimmed plugin ID default, got %q", defaults.PluginID)
	}
	if defaults.Target != newapi.TargetStorage {
		t.Errorf("expected target storage default, got %q", defaults.Target)
	}
	if defaults.Group != "zfs" {
		t.Errorf("expected trimmed group default, got %q", defaults.Group)
	}

	explicit := entries[1]
	if explicit.PluginID != "network/nftables" || explicit.Target != newapi.TargetFirewall || explicit.Group != "firewall" {
		t.Errorf("expected explicit entry fields preserved, got %+v", explicit)
	}
}

func TestContextMenuBuilder_AddEntryLeavesGroupEmptyWithoutBuilderGroup(t *testing.T) {
	builder := newapi.NewContextMenuBuilder("storage/zfs")
	builder.AddEntry(newapi.ContextMenuEntry{ID: "no-group", Label: "No Group"})
	builder.AddEntry(newapi.ContextMenuEntry{ID: "own-group", Label: "Own Group", Group: "custom"})

	entries := builder.Build()
	if entries[0].Group != "" {
		t.Errorf("expected empty group when builder has none, got %q", entries[0].Group)
	}
	if entries[1].Group != "custom" {
		t.Errorf("expected entry group preserved, got %q", entries[1].Group)
	}
	if entries[0].PluginID != "storage/zfs" || entries[0].Target != newapi.TargetNode {
		t.Errorf("expected plugin ID and default node target, got %+v", entries[0])
	}
}

func TestContextMenuBuilder_SortTiebreakers(t *testing.T) {
	builder := newapi.NewContextMenuBuilder("storage/zfs")
	builder.AddEntry(newapi.ContextMenuEntry{ID: "b", Label: "Beta", Order: 5})
	builder.AddEntry(newapi.ContextMenuEntry{ID: "a", Label: "Alpha", Order: 5})
	builder.AddEntry(newapi.ContextMenuEntry{ID: "z", Label: "Alpha", Order: 5})
	builder.AddEntry(newapi.ContextMenuEntry{ID: "first", Label: "Zulu", Order: 1})

	entries := builder.Build()
	got := make([]string, 0, len(entries))
	for _, entry := range entries {
		got = append(got, entry.ID)
	}
	want := []string{"first", "a", "z", "b"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("expected sort order %v, got %v", want, got)
		}
	}
}

func TestContextMenuBuilder_BuildReturnsCopy(t *testing.T) {
	builder := newapi.NewContextMenuBuilder("storage/zfs")
	builder.AddEntry(newapi.ContextMenuEntry{ID: "one", Label: "One"})

	first := builder.Build()
	first[0].Label = "Mutated"
	first = append(first, newapi.ContextMenuEntry{ID: "extra"})

	second := builder.Build()
	if len(second) != 1 {
		t.Fatalf("expected builder to be unaffected by caller mutation, got %d entries", len(second))
	}
	if second[0].Label != "One" {
		t.Errorf("expected original label preserved, got %q", second[0].Label)
	}
}

func TestContextMenuBuilder_AddSubmenuNormalizesChildren(t *testing.T) {
	builder := newapi.NewContextMenuBuilder("storage/zfs").
		WithTarget(newapi.TargetStorage).
		WithGroup("zfs")

	builder.AddSubmenu("snapshots", "Snapshots", "photo_camera", 10,
		newapi.ContextMenuEntry{ID: "create", Label: "Create", Order: 2},
		newapi.ContextMenuEntry{ID: "rollback", Label: "Rollback", Order: 1},
		newapi.ContextMenuEntry{ID: "pinned", Label: "Pinned", Order: 2, PluginID: "core", Target: newapi.TargetNode},
	)

	entries := builder.Build()
	if len(entries) != 1 {
		t.Fatalf("expected one submenu entry, got %d", len(entries))
	}
	submenu := entries[0]
	if submenu.PluginID != "storage/zfs" || submenu.Target != newapi.TargetStorage || submenu.Group != "zfs" {
		t.Errorf("expected submenu defaults, got %+v", submenu)
	}
	if len(submenu.Children) != 3 {
		t.Fatalf("expected three children, got %d", len(submenu.Children))
	}
	if submenu.Children[0].ID != "rollback" || submenu.Children[1].ID != "create" || submenu.Children[2].ID != "pinned" {
		t.Errorf("expected children sorted by order with stable ties, got %+v", submenu.Children)
	}
	for _, child := range submenu.Children[:2] {
		if child.PluginID != "storage/zfs" || child.Target != newapi.TargetStorage {
			t.Errorf("expected child defaults applied, got %+v", child)
		}
	}
	if submenu.Children[2].PluginID != "core" || submenu.Children[2].Target != newapi.TargetNode {
		t.Errorf("expected explicit child fields preserved, got %+v", submenu.Children[2])
	}
}

func TestContextMenuBuilder_AddSubmenuWithoutChildren(t *testing.T) {
	entries := newapi.NewContextMenuBuilder("storage/zfs").
		AddSubmenu("empty", "Empty", "", 1).
		Build()

	if len(entries) != 1 {
		t.Fatalf("expected one entry, got %d", len(entries))
	}
	if entries[0].Children == nil {
		t.Error("expected non-nil empty children slice")
	}
	if len(entries[0].Children) != 0 {
		t.Errorf("expected no children, got %d", len(entries[0].Children))
	}
}

func TestContextMenuBuilder_AddDangerActionSetsMetadata(t *testing.T) {
	entries := newapi.NewContextMenuBuilder("storage/zfs").
		WithTarget(newapi.TargetStorage).
		AddDangerAction("destroy", "Destroy", "delete", "destroy_dataset", "Are you sure?", 7).
		Build()

	entry := entries[0]
	if !entry.Danger || entry.ConfirmPrompt != "Are you sure?" || entry.Action != "destroy_dataset" {
		t.Errorf("expected danger metadata, got %+v", entry)
	}
	if entry.Target != newapi.TargetStorage {
		t.Errorf("expected target storage, got %q", entry.Target)
	}
}

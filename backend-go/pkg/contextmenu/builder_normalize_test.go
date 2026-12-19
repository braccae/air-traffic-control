package contextmenu_test

import (
	"testing"

	"air-traffic-control/backend/pkg/contextmenu"
)

func TestBuilder_AddItemInfersKindWhenOmitted(t *testing.T) {
	cases := []struct {
		name string
		item contextmenu.MenuItem
		want contextmenu.MenuItemKind
	}{
		{
			name: "children without action become submenu",
			item: contextmenu.MenuItem{ID: "snapshots", Children: []contextmenu.MenuItem{{ID: "create"}}},
			want: contextmenu.ItemKindSubmenu,
		},
		{
			name: "dash label becomes separator",
			item: contextmenu.MenuItem{ID: "divider", Label: "-"},
			want: contextmenu.ItemKindSeparator,
		},
		{
			name: "plain item becomes action",
			item: contextmenu.MenuItem{ID: "scrub", Label: "Scrub"},
			want: contextmenu.ItemKindAction,
		},
		{
			name: "children with action stay action",
			item: contextmenu.MenuItem{ID: "run", Label: "Run", Action: "run", Children: []contextmenu.MenuItem{{ID: "child"}}},
			want: contextmenu.ItemKindAction,
		},
		{
			name: "explicit kind is preserved",
			item: contextmenu.MenuItem{ID: "explicit", Kind: contextmenu.ItemKindSeparator, Label: "Explicit"},
			want: contextmenu.ItemKindSeparator,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			items := contextmenu.NewBuilder("test/plugin").AddItem(tc.item).Build()
			if len(items) != 1 {
				t.Fatalf("expected 1 item, got %d", len(items))
			}
			if items[0].Kind != tc.want {
				t.Fatalf("expected kind %q, got %q", tc.want, items[0].Kind)
			}
		})
	}
}

func TestBuilder_NormalizesNestedChildren(t *testing.T) {
	items := contextmenu.NewBuilder("container/podman", contextmenu.TargetContainer).
		WithGroup("lifecycle").
		AddItem(contextmenu.MenuItem{
			ID: "logs",
			Children: []contextmenu.MenuItem{
				{ID: "follow", Label: "Follow", Order: 2},
				{ID: "tail", Label: "Tail", Order: 1},
			},
		}).
		Build()

	if len(items) != 1 || len(items[0].Children) != 2 {
		t.Fatalf("expected submenu with 2 children, got %+v", items)
	}
	if items[0].Children[0].ID != "tail" || items[0].Children[1].ID != "follow" {
		t.Errorf("expected children sorted by order, got %+v", items[0].Children)
	}
	for _, child := range items[0].Children {
		if child.PluginID != "container/podman" {
			t.Errorf("expected child plugin ID to be filled, got %q", child.PluginID)
		}
		if child.Target != contextmenu.TargetContainer {
			t.Errorf("expected child target to be filled, got %q", child.Target)
		}
		if child.Group != "lifecycle" {
			t.Errorf("expected child group to be filled, got %q", child.Group)
		}
		if child.Kind != contextmenu.ItemKindAction {
			t.Errorf("expected child kind to default to action, got %q", child.Kind)
		}
	}
}

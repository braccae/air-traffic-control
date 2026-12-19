package contextmenu_test

import (
	"testing"

	"air-traffic-control/backend/pkg/contextmenu"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

func TestFromNewAPIEntry_DefaultsTargetToNode(t *testing.T) {
	item := contextmenu.FromNewAPIEntry(newapi.ContextMenuEntry{ID: "x", Label: "X"})
	if item.Target != contextmenu.TargetNode {
		t.Fatalf("expected empty target to default to node, got %q", item.Target)
	}
}

func TestFromNewAPIEntry_DetectsKinds(t *testing.T) {
	cases := []struct {
		name  string
		entry newapi.ContextMenuEntry
		want  contextmenu.MenuItemKind
	}{
		{
			name:  "children imply submenu",
			entry: newapi.ContextMenuEntry{ID: "sub", Children: []newapi.ContextMenuEntry{{ID: "child"}}},
			want:  contextmenu.ItemKindSubmenu,
		},
		{
			name:  "dash label implies separator",
			entry: newapi.ContextMenuEntry{ID: "divider", Label: "-"},
			want:  contextmenu.ItemKindSeparator,
		},
		{
			name:  "dash id implies separator",
			entry: newapi.ContextMenuEntry{ID: "-"},
			want:  contextmenu.ItemKindSeparator,
		},
		{
			name:  "sep prefix implies separator",
			entry: newapi.ContextMenuEntry{ID: "sep-1"},
			want:  contextmenu.ItemKindSeparator,
		},
		{
			name:  "separator prefix implies separator",
			entry: newapi.ContextMenuEntry{ID: "separator-2"},
			want:  contextmenu.ItemKindSeparator,
		},
		{
			name:  "separator with action stays action",
			entry: newapi.ContextMenuEntry{ID: "sep-1", Action: "run"},
			want:  contextmenu.ItemKindAction,
		},
		{
			name:  "plain entry is action",
			entry: newapi.ContextMenuEntry{ID: "plain", Label: "Plain"},
			want:  contextmenu.ItemKindAction,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := contextmenu.FromNewAPIEntry(tc.entry).Kind; got != tc.want {
				t.Fatalf("expected kind %q, got %q", tc.want, got)
			}
		})
	}
}

func TestFromNewAPIEntry_ConvertsChildrenRecursively(t *testing.T) {
	item := contextmenu.FromNewAPIEntry(newapi.ContextMenuEntry{
		ID:     "parent",
		Target: contextmenu.TargetStorage,
		Children: []newapi.ContextMenuEntry{
			{ID: "child", Label: "-"},
		},
	})

	if item.Kind != contextmenu.ItemKindSubmenu {
		t.Fatalf("expected parent to be a submenu, got %q", item.Kind)
	}
	if len(item.Children) != 1 {
		t.Fatalf("expected 1 child, got %+v", item.Children)
	}
	if item.Children[0].Kind != contextmenu.ItemKindSeparator {
		t.Errorf("expected nested separator kind, got %q", item.Children[0].Kind)
	}
	if item.Target != contextmenu.TargetStorage {
		t.Errorf("expected parent target preserved, got %q", item.Target)
	}
}

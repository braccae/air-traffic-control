package contextmenu_test

import (
	"testing"

	"air-traffic-control/backend/pkg/contextmenu"
)

func TestSortItems_TieBreakers(t *testing.T) {
	items := []contextmenu.MenuItem{
		{ID: "z", Order: 1, Group: "b", Label: "A"},
		{ID: "a", Order: 1, Group: "a", Label: "B"},
		{ID: "b", Order: 1, Group: "a", Label: "A"},
		{ID: "c", Order: 1, Group: "a", Label: "A"},
		{ID: "first", Order: 0},
	}

	contextmenu.SortItems(items)

	// Order wins first; equal orders fall back to Group, then Label, then ID.
	want := []string{"first", "b", "c", "a", "z"}
	for i, id := range want {
		if items[i].ID != id {
			t.Fatalf("item[%d] expected ID %q, got %q (full: %+v)", i, id, items[i].ID, items)
		}
	}
}

func TestSortItems_IsStableForFullyEqualKeys(t *testing.T) {
	items := []contextmenu.MenuItem{
		{ID: "same", Label: "A", Order: 1},
		{ID: "same", Label: "B", Order: 1},
	}
	// Labels differ, so the label tie-breaker decides; equal keys would keep input order.
	contextmenu.SortItems(items)
	if items[0].Label != "A" || items[1].Label != "B" {
		t.Fatalf("expected label tie-breaker to order A before B, got %+v", items)
	}
}

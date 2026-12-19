package contextmenu_test

import (
	"testing"

	"air-traffic-control/backend/pkg/contextmenu"
)

func TestGroupItemsIntoSections_EmptyInputReturnsEmptySlice(t *testing.T) {
	sections := contextmenu.GroupItemsIntoSections(nil)
	if sections == nil {
		t.Fatal("expected a non-nil empty section slice")
	}
	if len(sections) != 0 {
		t.Fatalf("expected no sections, got %+v", sections)
	}
}

func TestGroupItemsIntoSections_OrdersSectionsByOrderThenID(t *testing.T) {
	sections := contextmenu.GroupItemsIntoSections([]contextmenu.MenuItem{
		{ID: "beta", Group: "beta", Order: 5},
		{ID: "alpha-late", Group: "alpha", Order: 9},
		{ID: "alpha-early", Group: "alpha", Order: 5},
		{ID: "general", Order: 1},
	})

	wantIDs := []string{"general", "alpha", "beta"}
	wantLabels := []string{"General", "Alpha", "Beta"}
	if len(sections) != len(wantIDs) {
		t.Fatalf("expected %d sections, got %+v", len(wantIDs), sections)
	}
	for i := range wantIDs {
		if sections[i].ID != wantIDs[i] {
			t.Errorf("section[%d] expected ID %q, got %q", i, wantIDs[i], sections[i].ID)
		}
		if sections[i].Label != wantLabels[i] {
			t.Errorf("section[%d] expected label %q, got %q", i, wantLabels[i], sections[i].Label)
		}
	}

	// The section order is the minimum order of its items, not the first one seen.
	if sections[1].Order != 5 {
		t.Errorf("expected alpha section order 5, got %d", sections[1].Order)
	}
	if len(sections[1].Items) != 2 {
		t.Errorf("expected both alpha items grouped together, got %+v", sections[1].Items)
	}
}

func TestGroupItemsIntoSections_FormatsGroupLabels(t *testing.T) {
	sections := contextmenu.GroupItemsIntoSections([]contextmenu.MenuItem{
		{ID: "fw", Group: "network-firewall", Order: 2},
		{ID: "pool", Group: " pool_ops ", Order: 1},
	})

	if len(sections) != 2 {
		t.Fatalf("expected 2 sections, got %+v", sections)
	}
	if sections[0].ID != "pool_ops" || sections[0].Label != "Pool Ops" {
		t.Errorf("unexpected pool section: %+v", sections[0])
	}
	if sections[1].ID != "network-firewall" || sections[1].Label != "Network Firewall" {
		t.Errorf("unexpected firewall section: %+v", sections[1])
	}
}

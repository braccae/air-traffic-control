package contextmenu_test

import (
	"context"
	"testing"

	"air-traffic-control/backend/pkg/contextmenu"
	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// stubMenuProvider is a standalone newapi.ContextMenuProvider registered
// directly on a DefaultRenderer rather than through the plugin registry.
type stubMenuProvider struct {
	entries []newapi.ContextMenuEntry
}

func (p *stubMenuProvider) ContextMenuEntries(_ context.Context, _ plugin.HostFacts) []newapi.ContextMenuEntry {
	return p.entries
}

func TestRegisterProvider_ValidatesIDAndProvider(t *testing.T) {
	r := contextmenu.NewRenderer(contextmenu.RendererOptions{})
	provider := &stubMenuProvider{}

	if err := r.RegisterProvider("", provider); err == nil {
		t.Fatal("expected error for empty provider ID")
	}
	if err := r.RegisterProvider("   ", provider); err == nil {
		t.Fatal("expected error for whitespace-only provider ID")
	}
	if err := r.RegisterProvider("storage/provider", nil); err == nil {
		t.Fatal("expected error for nil provider")
	}
	if err := r.RegisterProvider(" storage/provider ", provider); err != nil {
		t.Fatalf("expected trimmed provider ID to register, got: %v", err)
	}
}

func TestRegisterProvider_TrimsIDAndRenderUsesIt(t *testing.T) {
	r := contextmenu.NewRenderer(contextmenu.RendererOptions{})
	provider := &stubMenuProvider{entries: []newapi.ContextMenuEntry{
		{ID: "standalone-action", Target: contextmenu.TargetNode, Label: "Standalone"},
		{ID: "storage-only", Target: contextmenu.TargetStorage, Label: "Storage Only"},
	}}
	if err := r.RegisterProvider("  storage/provider  ", provider); err != nil {
		t.Fatalf("failed to register provider: %v", err)
	}

	menu, err := r.Render(context.Background(), contextmenu.RenderRequest{Target: contextmenu.TargetNode})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	if len(menu.Items) != 1 {
		t.Fatalf("expected 1 node item, got %d: %+v", len(menu.Items), menu.Items)
	}
	if menu.Items[0].ID != "standalone-action" {
		t.Errorf("expected standalone-action, got %q", menu.Items[0].ID)
	}
	if menu.Items[0].PluginID != "storage/provider" {
		t.Errorf("expected trimmed provider ID on entry, got %q", menu.Items[0].PluginID)
	}
}

func TestRegisterProvider_RenderRespectsPluginFilter(t *testing.T) {
	r := contextmenu.NewRenderer(contextmenu.RendererOptions{})
	if err := r.RegisterProvider("storage/a", &stubMenuProvider{entries: []newapi.ContextMenuEntry{
		{ID: "a-item", Target: contextmenu.TargetNode, Label: "A", Order: 1},
	}}); err != nil {
		t.Fatalf("failed to register provider a: %v", err)
	}
	if err := r.RegisterProvider("storage/b", &stubMenuProvider{entries: []newapi.ContextMenuEntry{
		{ID: "b-item", Target: contextmenu.TargetNode, Label: "B", Order: 1},
	}}); err != nil {
		t.Fatalf("failed to register provider b: %v", err)
	}

	menu, err := r.Render(context.Background(), contextmenu.RenderRequest{
		Target:   contextmenu.TargetNode,
		PluginID: "storage/b",
	})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	if len(menu.Items) != 1 || menu.Items[0].ID != "b-item" {
		t.Fatalf("expected only b-item from filtered provider, got %+v", menu.Items)
	}
}

func TestRegisterStaticItems_NormalizesDefaults(t *testing.T) {
	r := contextmenu.NewRenderer(contextmenu.RendererOptions{})
	r.RegisterStaticItems(contextmenu.MenuItem{ID: "defaulted", Label: "Defaulted"})

	menu, err := r.Render(context.Background(), contextmenu.RenderRequest{})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	if len(menu.Items) != 1 {
		t.Fatalf("expected 1 static item, got %d", len(menu.Items))
	}
	item := menu.Items[0]
	if item.Target != contextmenu.TargetNode {
		t.Errorf("expected empty target to default to node, got %q", item.Target)
	}
	if item.Kind != contextmenu.ItemKindAction {
		t.Errorf("expected empty kind to default to action, got %q", item.Kind)
	}
}

func TestRegisterStaticItems_ClonesParamsAndChildren(t *testing.T) {
	params := map[string]any{"owner": "original"}
	childParams := map[string]any{"depth": 1}
	item := contextmenu.MenuItem{
		ID:     "parent",
		Params: params,
		Children: []contextmenu.MenuItem{
			{ID: "child", Params: childParams},
		},
	}

	r := contextmenu.NewRenderer(contextmenu.RendererOptions{})
	r.RegisterStaticItems(item)

	// Mutating the caller's maps after registration must not leak into the renderer.
	params["owner"] = "mutated"
	childParams["depth"] = 99

	menu, err := r.Render(context.Background(), contextmenu.RenderRequest{})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	if len(menu.Items) != 1 || len(menu.Items[0].Children) != 1 {
		t.Fatalf("unexpected rendered items: %+v", menu.Items)
	}
	if got := menu.Items[0].Params["owner"]; got != "original" {
		t.Errorf("expected cloned parent params, got %v", got)
	}
	if got := menu.Items[0].Children[0].Params["depth"]; got != 1 {
		t.Errorf("expected cloned child params, got %v", got)
	}
}

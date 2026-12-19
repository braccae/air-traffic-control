package contextmenu_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/contextmenu"
	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// failingNodeResolver returns an error for every lookup.
type failingNodeResolver struct {
	err error
}

func (f failingNodeResolver) ResolveNode(string) (plugin.HostFacts, bool, error) {
	return plugin.HostFacts{}, false, f.err
}

// missingNodeResolver reports every node as unknown without erroring.
type missingNodeResolver struct{}

func (missingNodeResolver) ResolveNode(string) (plugin.HostFacts, bool, error) {
	return plugin.HostFacts{}, false, nil
}

// plainMenuPlugin implements plugin.Plugin but not newapi.ContextMenuProvider.
type plainMenuPlugin struct {
	id string
}

func (p plainMenuPlugin) Meta() plugin.Meta {
	return plugin.Meta{ID: p.id, Kind: plugin.KindStorage, Name: "plain", Label: "Plain"}
}

func (plainMenuPlugin) Compatible(plugin.HostFacts) bool { return true }

func (plainMenuPlugin) Requirements() plugin.Requirements { return plugin.Requirements{} }

func (plainMenuPlugin) Probe(context.Context, plugin.Runner, plugin.HostFacts) (plugin.Detection, error) {
	return plugin.Detection{Detected: true, Status: "ONLINE"}, nil
}

// entryPlugin is a registry plugin that contributes raw entries, including
// entries with no PluginID set.
type entryPlugin struct {
	id      string
	entries []newapi.ContextMenuEntry
}

func (p *entryPlugin) Meta() plugin.Meta {
	return plugin.Meta{ID: p.id, Kind: plugin.KindStorage, Name: "custom", Label: "Custom"}
}

func (p *entryPlugin) Compatible(plugin.HostFacts) bool { return true }

func (p *entryPlugin) Requirements() plugin.Requirements { return plugin.Requirements{} }

func (p *entryPlugin) Probe(context.Context, plugin.Runner, plugin.HostFacts) (plugin.Detection, error) {
	return plugin.Detection{Detected: true, Status: "ONLINE"}, nil
}

func (p *entryPlugin) ContextMenuEntries(context.Context, plugin.HostFacts) []newapi.ContextMenuEntry {
	return p.entries
}

func TestRender_RejectsInvalidTarget(t *testing.T) {
	r := contextmenu.NewRenderer(contextmenu.RendererOptions{})
	if _, err := r.Render(context.Background(), contextmenu.RenderRequest{Target: "bogus"}); err == nil {
		t.Fatal("expected error for unsupported target")
	}
}

func TestRender_DefaultsEmptyTargetToNode(t *testing.T) {
	r := contextmenu.NewRenderer(contextmenu.RendererOptions{})
	menu, err := r.Render(context.Background(), contextmenu.RenderRequest{})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	if menu.Target != contextmenu.TargetNode {
		t.Errorf("expected node target, got %q", menu.Target)
	}
	if menu.Items == nil || menu.Sections == nil {
		t.Errorf("expected non-nil empty slices, got items=%v sections=%v", menu.Items, menu.Sections)
	}
}

func TestRender_PropagatesNodeResolverError(t *testing.T) {
	r := contextmenu.NewRenderer(contextmenu.RendererOptions{
		NodeResolver: failingNodeResolver{err: errors.New("ssh refused")},
	})
	_, err := r.Render(context.Background(), contextmenu.RenderRequest{
		Target: contextmenu.TargetNode,
		NodeID: "node-1",
	})
	if err == nil || !strings.Contains(err.Error(), "failed to resolve node") {
		t.Fatalf("expected wrapped resolver error, got: %v", err)
	}
}

func TestRender_UsesLinuxFallbackFactsWithoutResolver(t *testing.T) {
	reg := plugin.NewRegistry()
	if err := reg.Register(&testMenuPlugin{id: "storage/zfs", kind: plugin.KindStorage, osFamily: "linux"}); err != nil {
		t.Fatalf("failed to register plugin: %v", err)
	}
	r := contextmenu.NewRenderer(contextmenu.RendererOptions{Registry: reg})

	menu, err := r.Render(context.Background(), contextmenu.RenderRequest{
		Target: contextmenu.TargetStorage,
		NodeID: "node-unknown",
	})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	if len(menu.Items) == 0 {
		t.Fatal("expected linux fallback facts to keep linux plugin entries")
	}
}

func TestRender_UsesLinuxFallbackFactsWhenNodeUnknown(t *testing.T) {
	reg := plugin.NewRegistry()
	if err := reg.Register(&testMenuPlugin{id: "storage/zfs", kind: plugin.KindStorage, osFamily: "linux"}); err != nil {
		t.Fatalf("failed to register plugin: %v", err)
	}
	r := contextmenu.NewRenderer(contextmenu.RendererOptions{
		Registry:     reg,
		NodeResolver: missingNodeResolver{},
	})

	menu, err := r.Render(context.Background(), contextmenu.RenderRequest{
		Target: contextmenu.TargetStorage,
		NodeID: "node-unknown",
	})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	if len(menu.Items) == 0 {
		t.Fatal("expected linux fallback facts for unresolved node")
	}
}

func TestRender_FiltersRegistryPluginsByPluginID(t *testing.T) {
	reg := plugin.NewRegistry()
	if err := reg.Register(&testMenuPlugin{id: "storage/zfs", kind: plugin.KindStorage}); err != nil {
		t.Fatalf("failed to register zfs plugin: %v", err)
	}
	if err := reg.Register(&testMenuPlugin{id: "storage/btrfs", kind: plugin.KindStorage}); err != nil {
		t.Fatalf("failed to register btrfs plugin: %v", err)
	}
	r := contextmenu.NewRenderer(contextmenu.RendererOptions{Registry: reg})

	menu, err := r.Render(context.Background(), contextmenu.RenderRequest{
		Target:   contextmenu.TargetStorage,
		PluginID: "storage/btrfs",
	})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	if len(menu.Items) == 0 {
		t.Fatal("expected entries from the filtered plugin")
	}
	for _, item := range menu.Items {
		if item.PluginID != "storage/btrfs" {
			t.Errorf("expected only btrfs entries, got %+v", item)
		}
	}
}

func TestRender_SkipsPluginsWithoutContextMenuProvider(t *testing.T) {
	reg := plugin.NewRegistry()
	if err := reg.Register(plainMenuPlugin{id: "storage/plain"}); err != nil {
		t.Fatalf("failed to register plain plugin: %v", err)
	}
	r := contextmenu.NewRenderer(contextmenu.RendererOptions{Registry: reg})

	menu, err := r.Render(context.Background(), contextmenu.RenderRequest{Target: contextmenu.TargetStorage})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	if len(menu.Items) != 0 {
		t.Fatalf("expected no entries from non-provider plugin, got %+v", menu.Items)
	}
}

func TestRender_AssignsPluginIDAndFiltersEntriesByTarget(t *testing.T) {
	reg := plugin.NewRegistry()
	if err := reg.Register(&entryPlugin{
		id: "storage/custom",
		entries: []newapi.ContextMenuEntry{
			{ID: "node-entry", Target: contextmenu.TargetNode, Label: "Node Entry"},
			{ID: "storage-entry", Target: contextmenu.TargetStorage, Label: "Storage Entry"},
		},
	}); err != nil {
		t.Fatalf("failed to register entry plugin: %v", err)
	}
	r := contextmenu.NewRenderer(contextmenu.RendererOptions{Registry: reg})

	menu, err := r.Render(context.Background(), contextmenu.RenderRequest{Target: contextmenu.TargetNode})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	if len(menu.Items) != 1 || menu.Items[0].ID != "node-entry" {
		t.Fatalf("expected only the node entry, got %+v", menu.Items)
	}
	if menu.Items[0].PluginID != "storage/custom" {
		t.Errorf("expected plugin ID to be filled from plugin metadata, got %q", menu.Items[0].PluginID)
	}
}

func TestRender_StaticItemsRespectPluginFilterAndTarget(t *testing.T) {
	r := contextmenu.NewRenderer(contextmenu.RendererOptions{})
	r.RegisterStaticItems(
		contextmenu.MenuItem{ID: "ssh", PluginID: "connection/ssh", Target: contextmenu.TargetNode, Label: "SSH"},
		contextmenu.MenuItem{ID: "podman", PluginID: "container/podman", Target: contextmenu.TargetNode, Label: "Podman"},
		contextmenu.MenuItem{ID: "ssh-vm", PluginID: "connection/ssh", Target: contextmenu.TargetVM, Label: "SSH VM"},
	)

	menu, err := r.Render(context.Background(), contextmenu.RenderRequest{
		Target:   contextmenu.TargetNode,
		PluginID: "connection/ssh",
	})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	if len(menu.Items) != 1 || menu.Items[0].ID != "ssh" {
		t.Fatalf("expected only the matching ssh node item, got %+v", menu.Items)
	}
}

func TestRender_BindsResourceParams(t *testing.T) {
	t.Run("separator is left untouched", func(t *testing.T) {
		r := contextmenu.NewRenderer(contextmenu.RendererOptions{})
		r.RegisterStaticItems(contextmenu.MenuItem{
			ID:     "sep",
			Target: contextmenu.TargetNode,
			Kind:   contextmenu.ItemKindSeparator,
			Label:  "-",
		})

		menu, err := r.Render(context.Background(), contextmenu.RenderRequest{NodeID: "node-1"})
		if err != nil {
			t.Fatalf("Render failed: %v", err)
		}
		if len(menu.Items) != 1 || menu.Items[0].Params != nil {
			t.Fatalf("expected separator without bound params, got %+v", menu.Items)
		}
	})

	t.Run("existing params win over request values", func(t *testing.T) {
		r := contextmenu.NewRenderer(contextmenu.RendererOptions{})
		r.RegisterStaticItems(contextmenu.MenuItem{
			ID:     "keep",
			Target: contextmenu.TargetNode,
			Params: map[string]any{"nodeId": "explicit-node", "resourceId": "explicit-resource"},
		})

		menu, err := r.Render(context.Background(), contextmenu.RenderRequest{
			NodeID:     "node-1",
			ResourceID: "resource-1",
		})
		if err != nil {
			t.Fatalf("Render failed: %v", err)
		}
		params := menu.Items[0].Params
		if params["nodeId"] != "explicit-node" || params["resourceId"] != "explicit-resource" {
			t.Fatalf("expected explicit params to be preserved, got %+v", params)
		}
	})

	t.Run("children are bound recursively", func(t *testing.T) {
		r := contextmenu.NewRenderer(contextmenu.RendererOptions{})
		r.RegisterStaticItems(contextmenu.MenuItem{
			ID:     "parent",
			Target: contextmenu.TargetNode,
			Children: []contextmenu.MenuItem{
				{ID: "child", Label: "Child"},
			},
		})

		menu, err := r.Render(context.Background(), contextmenu.RenderRequest{NodeID: "node-1"})
		if err != nil {
			t.Fatalf("Render failed: %v", err)
		}
		if got := menu.Items[0].Children[0].Params["nodeId"]; got != "node-1" {
			t.Fatalf("expected child nodeId param, got %v", got)
		}
	})
}

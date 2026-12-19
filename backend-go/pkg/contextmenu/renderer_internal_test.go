package contextmenu

import (
	"context"
	"testing"
)

// RegisterProvider rejects nil providers, but the renderer still guards
// against a nil stored value; a broken entry must be skipped, not panic.
func TestRender_SkipsNilStandaloneProvider(t *testing.T) {
	r := NewRenderer(RendererOptions{})
	r.providers["broken/provider"] = nil

	menu, err := r.Render(context.Background(), RenderRequest{Target: TargetNode})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	if len(menu.Items) != 0 {
		t.Fatalf("expected nil provider to contribute no items, got %+v", menu.Items)
	}
}

func TestFormatGroupLabel_EmptyInputsFallBackToGeneral(t *testing.T) {
	for _, in := range []string{"", "   "} {
		if got := formatGroupLabel(in); got != "General" {
			t.Errorf("formatGroupLabel(%q) = %q, want %q", in, got, "General")
		}
	}
}

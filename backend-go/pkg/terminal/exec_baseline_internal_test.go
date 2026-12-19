package terminal

import (
	"testing"

	"air-traffic-control/backend/pkg/nodeapi"
)

// TestResolveFallbackNodeEmptyQueryPrefersBaselineLocalhost covers the branch
// where the grounded baseline inventory already contains a localhost node: an
// empty query must reuse that baseline object instead of synthesising one.
// LiveTailnetNodes is the exported inventory backing BaselineNodeObjects, so the
// test temporarily extends it and restores it via t.Cleanup.
func TestResolveFallbackNodeEmptyQueryPrefersBaselineLocalhost(t *testing.T) {
	original := nodeapi.LiveTailnetNodes
	t.Cleanup(func() { nodeapi.LiveTailnetNodes = original })

	nodeapi.LiveTailnetNodes = append([]nodeapi.BaselineNode{{
		ID:        "node-localhost",
		Name:      "localhost",
		ShortName: "localhost",
		IP:        "127.0.0.1",
	}}, original...)

	got := resolveFallbackNode("")
	if got == nil {
		t.Fatal(`resolveFallbackNode("") = nil, want the baseline localhost node`)
	}
	if id, _ := got.GetString("id"); id != "node-localhost" {
		t.Fatalf(`resolveFallbackNode("") id = %q, want node-localhost`, id)
	}
}

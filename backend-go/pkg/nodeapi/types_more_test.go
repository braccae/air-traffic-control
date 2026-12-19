package nodeapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/types"
)

func TestMergeNodeTypeSpecsSkipsInvalidExtras(t *testing.T) {
	merged := MergeNodeTypeSpecs([]newapi.NodeTypeSpec{{Type: "broken"}})
	for _, spec := range merged {
		if spec.Type == "broken" {
			t.Fatalf("invalid extra spec was merged: %+v", spec)
		}
	}

	custom := newapi.NodeTypeSpec{Type: "custom_type", Label: "Custom", DefaultOSFamily: "linux"}
	got, ok := LookupNodeTypeSpec("custom_type", []newapi.NodeTypeSpec{custom})
	if !ok || got.Type != "custom_type" {
		t.Fatalf("LookupNodeTypeSpec(custom) = %+v, %v", got, ok)
	}
	if normalized, err := NormalizeNodeType("custom type", []newapi.NodeTypeSpec{custom}); err != nil || normalized != "custom_type" {
		t.Fatalf("NormalizeNodeType(custom) = %q, %v", normalized, err)
	}

	// Equal Order values fall back to sorting by Type.
	specs := []newapi.NodeTypeSpec{
		{Type: "z", Order: 1},
		{Type: "a", Order: 1},
	}
	sortNodeTypeSpecs(specs)
	if specs[0].Type != "a" || specs[1].Type != "z" {
		t.Fatalf("tie-break order = %+v", specs)
	}
}

func TestInferNodeTypeFallbacks(t *testing.T) {
	cases := []struct {
		node types.Node
		want NodeType
	}{
		{types.Node{Name: "edge-router"}, NodeTypeRouterSwitch},
		{types.Node{OSDescription: "Windows Server 2022"}, NodeTypeWindows},
		{types.Node{NodeType: "linux"}, NodeTypeLinux},
	}
	for _, tc := range cases {
		if got := InferNodeType(tc.node); got != tc.want {
			t.Errorf("InferNodeType(%+v) = %q, want %q", tc.node, got, tc.want)
		}
	}
}

func TestFromTypesNodeDefaultsAndTags(t *testing.T) {
	meta := FromTypesNode(types.Node{ID: "n1"})
	if meta.Status != "offline" || meta.Group != "Ungrouped" || meta.Datacenter != "default" {
		t.Errorf("defaults = status %q group %q dc %q", meta.Status, meta.Group, meta.Datacenter)
	}

	meta = FromTypesNode(types.Node{ID: "n2", HasCockpit: true, HasRestic: true})
	tags := map[string]bool{}
	for _, tag := range meta.Tags {
		tags[tag] = true
	}
	if !tags["cockpit"] || !tags["restic"] {
		t.Errorf("tags = %v, want cockpit and restic", meta.Tags)
	}
}

func TestGroupNodesSortsByNameThenID(t *testing.T) {
	groups := GroupNodes([]NodeMetadata{
		{ID: "b", Name: "same", Group: "g"},
		{ID: "a", Name: "same", Group: "g"},
	}, "group")
	if len(groups) != 1 || groups[0].Nodes[0].ID != "a" || groups[0].Nodes[1].ID != "b" {
		t.Fatalf("sorted nodes = %+v", groups)
	}
}

func TestNodeTypesHandlerMethodGuards(t *testing.T) {
	handler := NewHandler(nil)

	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodPost, "/api/node-types", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST status = %d, want 405", rec.Code)
	}

	rec = httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodOptions, "/api/node-types", nil))
	if rec.Code != http.StatusNoContent {
		t.Errorf("OPTIONS status = %d, want 204", rec.Code)
	}
}

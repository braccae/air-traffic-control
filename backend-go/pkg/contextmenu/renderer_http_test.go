package contextmenu_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"air-traffic-control/backend/pkg/contextmenu"
)

// recordingRenderer captures the RenderRequest it receives and returns a
// canned menu or error.
type recordingRenderer struct {
	req  contextmenu.RenderRequest
	menu contextmenu.RenderedMenu
	err  error
}

func (r *recordingRenderer) Render(_ context.Context, req contextmenu.RenderRequest) (contextmenu.RenderedMenu, error) {
	r.req = req
	if r.err != nil {
		return contextmenu.RenderedMenu{}, r.err
	}
	return r.menu, nil
}

func newMenuMux(renderer contextmenu.Renderer) *http.ServeMux {
	mux := http.NewServeMux()
	contextmenu.NewAPI(renderer).Register(mux)
	return mux
}

func TestHandleContextMenus_RejectsNonGET(t *testing.T) {
	mux := newMenuMux(&recordingRenderer{})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/context-menus", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rec.Code)
	}
}

func TestHandleContextMenus_ListsTargets(t *testing.T) {
	mux := newMenuMux(&recordingRenderer{})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/context-menus/targets", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("expected application/json, got %q", ct)
	}
	var targets []contextmenu.MenuTarget
	if err := json.Unmarshal(rec.Body.Bytes(), &targets); err != nil {
		t.Fatalf("failed to decode targets: %v", err)
	}
	if len(targets) != len(contextmenu.AllTargets()) {
		t.Fatalf("expected %d targets, got %d", len(contextmenu.AllTargets()), len(targets))
	}
}

func TestHandleContextMenus_PathTargetTrimsQueryParams(t *testing.T) {
	renderer := &recordingRenderer{menu: contextmenu.RenderedMenu{Target: contextmenu.TargetStorage}}
	mux := newMenuMux(renderer)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"/api/context-menus/storage/?nodeId=%20node-1%20&resourceId=%20tank/data%20&pluginId=%20storage/zfs%20", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if renderer.req.Target != contextmenu.TargetStorage {
		t.Errorf("expected storage target from path, got %q", renderer.req.Target)
	}
	if renderer.req.NodeID != "node-1" {
		t.Errorf("expected trimmed nodeId, got %q", renderer.req.NodeID)
	}
	if renderer.req.ResourceID != "tank/data" {
		t.Errorf("expected trimmed resourceId, got %q", renderer.req.ResourceID)
	}
	if renderer.req.PluginID != "storage/zfs" {
		t.Errorf("expected trimmed pluginId, got %q", renderer.req.PluginID)
	}
}

func TestHandleContextMenus_InvalidPathTarget(t *testing.T) {
	mux := newMenuMux(&recordingRenderer{})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/context-menus/bogus", nil))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("failed to decode error body: %v", err)
	}
	if body["success"] != false || body["error"] == nil {
		t.Errorf("unexpected error body: %+v", body)
	}
}

func TestHandleContextMenus_RendererErrorReturns500(t *testing.T) {
	mux := newMenuMux(&recordingRenderer{err: errors.New("render exploded")})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/context-menus?target=node", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("failed to decode error body: %v", err)
	}
	if body["error"] != "render exploded" {
		t.Errorf("unexpected error body: %+v", body)
	}
}

func TestNewAPI_NilRendererUsesDefaultRenderer(t *testing.T) {
	mux := http.NewServeMux()
	contextmenu.NewAPI(nil).RegisterRoutes(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/context-menus?target=node", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 from default renderer, got %d: %s", rec.Code, rec.Body.String())
	}
}

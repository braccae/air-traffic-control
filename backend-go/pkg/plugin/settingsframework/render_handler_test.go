package settingsframework_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

// errorReader always fails so request-body read errors can be exercised.
type errorReader struct{}

func (errorReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func registerSettingsPage(t *testing.T, reg *plugin.Registry, id string, kind plugin.Kind, name string, page newapi.CategorizedSettingsPage) {
	t.Helper()
	if err := reg.Register(&testCategorizedPlugin{id: id, kind: kind, name: name, page: page}); err != nil {
		t.Fatalf("register %s: %v", id, err)
	}
}

func newSettingsMux(handler *settingsframework.Handler) *http.ServeMux {
	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)
	return mux
}

func TestHandler_MethodNotAllowed(t *testing.T) {
	reg := plugin.NewRegistry()
	registerSettingsPage(t, reg, "backup/restic", plugin.KindBackup, "restic",
		settingsframework.NewPageBuilder("backup/restic", "Restic").BuildCategorized())
	mux := newSettingsMux(settingsframework.NewHandler(reg, settingsframework.NewMemoryStore()))

	cases := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/settings/categories"},
		{http.MethodPost, "/api/settings/datacenter"},
		{http.MethodDelete, "/api/settings/datacenter/backup/restic"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s status = %d, want 405", tc.method, tc.path, rec.Code)
		}
	}
}

func TestHandler_DatacenterPages(t *testing.T) {
	reg := plugin.NewRegistry()
	registerSettingsPage(t, reg, "backup/restic", plugin.KindBackup, "restic",
		settingsframework.NewPageBuilder("backup/restic", "Restic").BuildCategorized())
	registerSettingsPage(t, reg, "connection/agent", plugin.KindConnection, "agent",
		settingsframework.NewPageBuilder("connection/agent", "Agent").
			WithScope(newapi.SettingsScopeNode).
			BuildCategorized())

	mux := newSettingsMux(settingsframework.NewHandler(reg, settingsframework.NewMemoryStore()))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/settings/datacenter", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/settings/datacenter status = %d: %s", rec.Code, rec.Body.String())
	}
	var views []settingsframework.CategorizedPageView
	if err := json.Unmarshal(rec.Body.Bytes(), &views); err != nil {
		t.Fatalf("decode views: %v", err)
	}
	if len(views) != 1 || views[0].ID != "backup/restic" {
		t.Fatalf("views = %+v, want only the datacenter page", views)
	}

	// A handler without a registry renders an empty list rather than failing.
	noRegMux := newSettingsMux(settingsframework.NewHandler(nil, nil))
	rec = httptest.NewRecorder()
	noRegMux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/settings/datacenter", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET without registry status = %d: %s", rec.Code, rec.Body.String())
	}
	if views = nil; json.Unmarshal(rec.Body.Bytes(), &views) != nil || len(views) != 0 {
		t.Fatalf("views without registry = %+v, want none", views)
	}

	// Store failures surface as 500 responses.
	errMux := newSettingsMux(settingsframework.NewHandler(reg, &failingStore{loadErr: errStoreUnavailable}))
	rec = httptest.NewRecorder()
	errMux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/settings/datacenter", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET with failing store status = %d, want 500", rec.Code)
	}
}

func TestHandler_CategoriesStoreError(t *testing.T) {
	reg := plugin.NewRegistry()
	registerSettingsPage(t, reg, "backup/restic", plugin.KindBackup, "restic",
		settingsframework.NewPageBuilder("backup/restic", "Restic").BuildCategorized())
	mux := newSettingsMux(settingsframework.NewHandler(reg, &failingStore{loadErr: errStoreUnavailable}))

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/settings/categories", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET /api/settings/categories status = %d, want 500", rec.Code)
	}
}

func TestHandler_DatacenterPageRoute_Branches(t *testing.T) {
	reg := plugin.NewRegistry()
	registerSettingsPage(t, reg, "connection/tailscale", plugin.KindConnection, "tailscale",
		settingsframework.NewPageBuilder("connection/tailscale", "Tailscale").
			StringField("hostname", "Hostname", "default-host").
			BuildCategorized())
	store := settingsframework.NewMemoryStore()
	mux := newSettingsMux(settingsframework.NewHandler(reg, store))
	route := "/api/settings/datacenter/connection/tailscale"

	t.Run("get renders values", func(t *testing.T) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, route, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
		}
		var view settingsframework.CategorizedPageView
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode view: %v", err)
		}
		if view.Values["hostname"] != "default-host" {
			t.Errorf("hostname = %#v, want default-host", view.Values["hostname"])
		}
	})

	t.Run("unknown page is 404", func(t *testing.T) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/settings/datacenter/missing/page", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
	})

	t.Run("empty page id is 404", func(t *testing.T) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/settings/datacenter/", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
	})

	t.Run("nil registry is 404", func(t *testing.T) {
		noRegMux := newSettingsMux(settingsframework.NewHandler(nil, nil))
		rec := httptest.NewRecorder()
		noRegMux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, route, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
	})

	t.Run("get with failing store is 500", func(t *testing.T) {
		errMux := newSettingsMux(settingsframework.NewHandler(reg, &failingStore{loadErr: errStoreUnavailable}))
		rec := httptest.NewRecorder()
		errMux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, route, nil))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
	})

	t.Run("put without store is 503", func(t *testing.T) {
		noStoreMux := newSettingsMux(settingsframework.NewHandler(reg, nil))
		rec := httptest.NewRecorder()
		body := bytes.NewReader([]byte(`{"values":{"hostname":"x"}}`))
		noStoreMux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, route, body))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("put with invalid values is 400", func(t *testing.T) {
		rec := httptest.NewRecorder()
		body := bytes.NewReader([]byte(`{"values":{"bogus":"x"}}`))
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, route, body))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("put accepts a flat payload", func(t *testing.T) {
		rec := httptest.NewRecorder()
		body := bytes.NewReader([]byte(`{"hostname":"flat-host"}`))
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, route, body))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if got, ok := store.Value("connection/tailscale", "hostname"); !ok || got != "flat-host" {
			t.Fatalf("hostname = %q (ok=%v), want flat-host", got, ok)
		}
	})

	t.Run("put with empty body saves nothing", func(t *testing.T) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, route, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("put with unreadable body is 400", func(t *testing.T) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, route, errorReader{}))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("put reload failure is 500", func(t *testing.T) {
		reloadFailMux := newSettingsMux(settingsframework.NewHandler(reg, &failingStore{loadErr: errStoreUnavailable}))
		rec := httptest.NewRecorder()
		body := bytes.NewReader([]byte(`{"values":{"hostname":"saved"}}`))
		reloadFailMux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, route, body))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
		}
	})
}

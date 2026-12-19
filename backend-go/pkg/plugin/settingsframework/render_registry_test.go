package settingsframework_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

// aliasSettingsIDPlugin reports a SettingsPage ID that differs from the ID it
// was registered under, so the handler's registry lookup cannot resolve it.
type aliasSettingsIDPlugin struct {
	*testCategorizedPlugin
	settingsPage plugin.SettingsPage
}

func (p *aliasSettingsIDPlugin) SettingsPage() plugin.SettingsPage {
	return p.settingsPage
}

func TestHandler_CategoriesFallbackForUnresolvablePage(t *testing.T) {
	reg := plugin.NewRegistry()
	registered := settingsframework.NewPageBuilder("connection/mismatch", "Mismatch").BuildCategorized()

	aliased := registered.SettingsPage
	aliased.ID = "connection/alias"
	aliased.Title = "Alias"

	if err := reg.Register(&aliasSettingsIDPlugin{
		testCategorizedPlugin: &testCategorizedPlugin{
			id:   "connection/mismatch",
			kind: plugin.KindConnection,
			name: "mismatch",
			page: registered,
		},
		settingsPage: aliased,
	}); err != nil {
		t.Fatalf("register plugin: %v", err)
	}

	mux := newSettingsMux(settingsframework.NewHandler(reg, settingsframework.NewMemoryStore()))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/settings/categories", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}

	var groups []settingsframework.CategoryGroup
	if err := json.Unmarshal(rec.Body.Bytes(), &groups); err != nil {
		t.Fatalf("decode groups: %v", err)
	}
	if len(groups) != 1 || groups[0].Category != "general" {
		t.Fatalf("groups = %+v, want a single general fallback group", groups)
	}
	if len(groups[0].Pages) != 1 || groups[0].Pages[0].ID != "connection/alias" {
		t.Fatalf("fallback pages = %+v, want connection/alias", groups[0].Pages)
	}
}

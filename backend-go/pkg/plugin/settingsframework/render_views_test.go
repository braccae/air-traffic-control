package settingsframework_test

import (
	"errors"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

var errStoreUnavailable = errors.New("store unavailable")

// failingStore is a Store whose Load and/or Save can be forced to fail so the
// rendering and handler error branches are exercised without a real database.
type failingStore struct {
	loadErr error
	saveErr error
}

func (s *failingStore) Load(string) (map[string]any, error) {
	if s.loadErr != nil {
		return nil, s.loadErr
	}
	return map[string]any{}, nil
}

func (s *failingStore) Save(string, map[string]any) error { return s.saveErr }

func (s *failingStore) Value(string, string) (string, bool) { return "", false }

func (s *failingStore) Close() error { return nil }

func TestRenderPageView_NilStoreAndLoadFailure(t *testing.T) {
	page := settingsframework.NewPageBuilder("demo/page", "Demo").
		StringField("name", "Name", "default-name").
		SecretField("token", "Token").
		Build()

	view, err := settingsframework.RenderPageView(page, nil)
	if err != nil {
		t.Fatalf("RenderPageView(nil store): %v", err)
	}
	if got := view.Values["name"]; got != "default-name" {
		t.Errorf("name = %#v, want default-name", got)
	}
	if got := view.Values["token"]; got != "" {
		t.Errorf("token = %#v, want empty", got)
	}

	if _, err := settingsframework.RenderPageView(page, &failingStore{loadErr: errStoreUnavailable}); !errors.Is(err, errStoreUnavailable) {
		t.Fatalf("RenderPageView error = %v, want %v", err, errStoreUnavailable)
	}
}

func TestRenderCategorizedView_DefaultsAndLoadFailure(t *testing.T) {
	page := newapi.CategorizedSettingsPage{
		SettingsPage: plugin.SettingsPage{
			ID:    "backup/restic",
			Title: "Restic",
			Fields: []plugin.SettingsField{
				{Name: "repo", Type: plugin.SettingsFieldString, Default: "/backups"},
			},
		},
	}

	view, err := settingsframework.RenderCategorizedView(page, nil, "")
	if err != nil {
		t.Fatalf("RenderCategorizedView: %v", err)
	}
	if view.Scope != newapi.SettingsScopeDatacenter {
		t.Errorf("Scope = %q, want datacenter default", view.Scope)
	}
	if view.Category != "backup" {
		t.Errorf("Category = %q, want backup inferred from ID", view.Category)
	}
	if got := view.Values["repo"]; got != "/backups" {
		t.Errorf("repo = %#v, want schema default", got)
	}

	// A page with no ID exercises the provider fallback back to its embedded
	// SettingsPage when normalizing scope and category.
	emptyID := newapi.CategorizedSettingsPage{
		SettingsPage: plugin.SettingsPage{Title: "No ID"},
	}
	view, err = settingsframework.RenderCategorizedView(emptyID, nil, "")
	if err != nil {
		t.Fatalf("RenderCategorizedView(empty ID): %v", err)
	}
	if view.Category != "general" {
		t.Errorf("Category = %q, want general", view.Category)
	}

	if _, err := settingsframework.RenderCategorizedView(page, &failingStore{loadErr: errStoreUnavailable}, ""); !errors.Is(err, errStoreUnavailable) {
		t.Fatalf("RenderCategorizedView error = %v, want %v", err, errStoreUnavailable)
	}
}

func TestRenderCategoryGroups_FilterOrderAndErrors(t *testing.T) {
	pages := []newapi.CategorizedSettingsPage{
		{SettingsPage: plugin.SettingsPage{ID: "z/page", Title: "Z", Order: 2}, Scope: newapi.SettingsScopeDatacenter, Category: "alpha"},
		{SettingsPage: plugin.SettingsPage{ID: "a/page", Title: "A", Order: 2}, Scope: newapi.SettingsScopeDatacenter, Category: "alpha"},
		{SettingsPage: plugin.SettingsPage{ID: "m/page", Title: "M", Order: 1}, Scope: newapi.SettingsScopeDatacenter, Category: "alpha"},
		{SettingsPage: plugin.SettingsPage{ID: "node/page", Title: "N"}, Scope: newapi.SettingsScopeNode, Category: "beta"},
	}

	groups, err := settingsframework.RenderCategoryGroups(pages, settingsframework.NewMemoryStore(), "", "")
	if err != nil {
		t.Fatalf("RenderCategoryGroups: %v", err)
	}
	if len(groups) != 2 || groups[0].Category != "alpha" || groups[1].Category != "beta" {
		t.Fatalf("unexpected groups: %+v", groups)
	}
	if groups[0].Scope != newapi.SettingsScopeDatacenter {
		t.Errorf("inferred group scope = %q, want datacenter", groups[0].Scope)
	}
	gotOrder := []string{groups[0].Pages[0].ID, groups[0].Pages[1].ID, groups[0].Pages[2].ID}
	wantOrder := []string{"m/page", "a/page", "z/page"}
	for i := range wantOrder {
		if gotOrder[i] != wantOrder[i] {
			t.Fatalf("page order = %v, want %v", gotOrder, wantOrder)
		}
	}

	nodeGroups, err := settingsframework.RenderCategoryGroups(pages, nil, newapi.SettingsScopeNode, "node-alpha")
	if err != nil {
		t.Fatalf("RenderCategoryGroups(node): %v", err)
	}
	if len(nodeGroups) != 1 || nodeGroups[0].Category != "beta" || nodeGroups[0].Scope != newapi.SettingsScopeNode {
		t.Fatalf("node groups = %+v", nodeGroups)
	}

	empty, err := settingsframework.RenderCategoryGroups(nil, nil, "", "")
	if err != nil {
		t.Fatalf("RenderCategoryGroups(empty): %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("empty groups = %+v, want none", empty)
	}

	if _, err := settingsframework.RenderCategoryGroups(pages[:1], &failingStore{loadErr: errStoreUnavailable}, "", ""); !errors.Is(err, errStoreUnavailable) {
		t.Fatalf("RenderCategoryGroups error = %v, want %v", err, errStoreUnavailable)
	}
}

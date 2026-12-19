package nosql

import (
	"testing"
)

func TestRequirementsAndSettingsPage(t *testing.T) {
	p := New()

	req := p.Requirements()
	for _, mgr := range []string{"dnf", "apt", "apk"} {
		if len(req.HostPackages[mgr]) == 0 {
			t.Errorf("expected host packages for %s, got %+v", mgr, req.HostPackages)
		}
	}
	if len(req.ControllerCollections) != 2 {
		t.Errorf("expected 2 controller collections, got %v", req.ControllerCollections)
	}

	page := p.SettingsPage()
	if page.ID != SettingsPageID {
		t.Errorf("expected settings page ID %q, got %q", SettingsPageID, page.ID)
	}
	if len(page.Fields) == 0 {
		t.Error("expected settings page fields")
	}
	cat := p.CategorizedSettingsPage()
	if page.Title != cat.Title || len(page.Fields) != len(cat.Fields) {
		t.Errorf("legacy SettingsPage diverges from CategorizedSettingsPage: %+v vs %+v", page, cat.SettingsPage)
	}
}

func TestDefaultsWithoutSettingsStore(t *testing.T) {
	if got := defaultNoSQLEngine(); got != "redis" {
		t.Errorf("expected default engine redis, got %q", got)
	}
	if got := defaultNoSQLQueryLimit(); got != 50 {
		t.Errorf("expected default query limit 50, got %d", got)
	}
}

func TestOptHelpers(t *testing.T) {
	if got := optString(nil, "engine"); got != "" {
		t.Errorf("optString(nil) = %q, want empty", got)
	}
	if got := optString(map[string]any{"engine": 42}, "engine"); got != "" {
		t.Errorf("optString(non-string) = %q, want empty", got)
	}
	if got := optString(map[string]any{"engine": "  mongodb  "}, "engine"); got != "mongodb" {
		t.Errorf("optString should trim, got %q", got)
	}

	cases := []struct {
		name string
		opts map[string]any
		want int
	}{
		{"nil opts", nil, 7},
		{"missing key", map[string]any{}, 7},
		{"int", map[string]any{"limit": 12}, 12},
		{"float64", map[string]any{"limit": 12.9}, 12},
		{"numeric string", map[string]any{"limit": "12"}, 12},
		{"invalid string", map[string]any{"limit": "abc"}, 7},
		{"unsupported type", map[string]any{"limit": true}, 7},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := optIntDefault(tc.opts, "limit", 7); got != tc.want {
				t.Errorf("optIntDefault(%v) = %d, want %d", tc.opts, got, tc.want)
			}
		})
	}
}

func TestSmallHelpers(t *testing.T) {
	if got := firstNonEmpty("", "  ", "value", "other"); got != "value" {
		t.Errorf("firstNonEmpty = %q, want value", got)
	}
	if got := firstNonEmpty("", " "); got != "" {
		t.Errorf("firstNonEmpty all empty = %q, want empty", got)
	}
	if !contains([]string{"a", "b"}, "b") {
		t.Error("contains should find b")
	}
	if contains([]string{"a"}, "c") {
		t.Error("contains should not find c")
	}
	if got := escapeArg("it's"); got != `'it'\''s'` {
		t.Errorf("escapeArg = %q", got)
	}
	if got := escapeArg("plain"); got != "'plain'" {
		t.Errorf("escapeArg = %q", got)
	}

	if hasListeningPort("", "6379") {
		t.Error("hasListeningPort with empty ss output should be false")
	}
	if hasListeningPort("tcp LISTEN 0 1 127.0.0.1:6379", "") {
		t.Error("hasListeningPort with empty port should be false")
	}
	ss := "LISTEN 0 4096 127.0.0.1:6379 0.0.0.0:*\nLISTEN 0 4096 [::]:27017 [::]:*"
	if !hasListeningPort(ss, "6379") || !hasListeningPort(ss, " 27017 ") {
		t.Errorf("expected ports to be found in %q", ss)
	}
	if hasListeningPort(ss, "8080") {
		t.Error("did not expect port 8080")
	}
	if hasListeningPort(ss, "79") {
		t.Error("port matching must be a full suffix match")
	}
}

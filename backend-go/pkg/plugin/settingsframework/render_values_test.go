package settingsframework_test

import (
	"encoding/json"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

func TestZeroValue_AllFieldTypes(t *testing.T) {
	cases := []struct {
		name string
		typ  plugin.SettingsFieldType
		want any
	}{
		{"int", plugin.SettingsFieldInt, 0},
		{"bool", plugin.SettingsFieldBool, false},
		{"string", plugin.SettingsFieldString, ""},
		{"text", plugin.SettingsFieldText, ""},
		{"select", plugin.SettingsFieldSelect, ""},
		{"secret", plugin.SettingsFieldSecret, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := settingsframework.ZeroValue(tc.typ); got != tc.want {
				t.Fatalf("ZeroValue(%q) = %#v, want %#v", tc.typ, got, tc.want)
			}
		})
	}
}

func TestMergeDefaults_SecretMaskingAndFallbacks(t *testing.T) {
	page := plugin.SettingsPage{
		ID: "demo/values",
		Fields: []plugin.SettingsField{
			{Name: "token", Type: plugin.SettingsFieldSecret, Secret: true},
			{Name: "plain", Type: plugin.SettingsFieldString, Default: "fallback"},
			{Name: "count", Type: plugin.SettingsFieldInt},
			{Name: "enabled", Type: plugin.SettingsFieldBool},
		},
	}

	t.Run("secret is masked on read paths", func(t *testing.T) {
		got := settingsframework.MergeDefaults(page, map[string]any{"token": "  raw-secret  "}, true)
		if want := plugin.MaskedSecretValue("token"); got["token"] != want {
			t.Fatalf("token = %#v, want mask %q", got["token"], want)
		}
	})

	t.Run("existing mask is preserved", func(t *testing.T) {
		mask := plugin.MaskedSecretValue("token")
		got := settingsframework.MergeDefaults(page, map[string]any{"token": mask}, true)
		if got["token"] != mask {
			t.Fatalf("token = %#v, want existing mask %q", got["token"], mask)
		}
	})

	t.Run("secret is unmasked for internal callers", func(t *testing.T) {
		got := settingsframework.MergeDefaults(page, map[string]any{"token": "raw-secret"}, false)
		if got["token"] != "raw-secret" {
			t.Fatalf("token = %#v, want raw-secret", got["token"])
		}
	})

	t.Run("blank secret falls back to empty", func(t *testing.T) {
		got := settingsframework.MergeDefaults(page, map[string]any{"token": "   "}, true)
		if got["token"] != "" {
			t.Fatalf("token = %#v, want empty", got["token"])
		}
	})

	t.Run("nil secret falls back to empty", func(t *testing.T) {
		got := settingsframework.MergeDefaults(page, map[string]any{"token": nil}, true)
		if got["token"] != "" {
			t.Fatalf("token = %#v, want empty", got["token"])
		}
	})

	t.Run("stored value wins over default", func(t *testing.T) {
		got := settingsframework.MergeDefaults(page, map[string]any{"plain": "stored"}, true)
		if got["plain"] != "stored" {
			t.Fatalf("plain = %#v, want stored", got["plain"])
		}
	})

	t.Run("typed zero values when unset", func(t *testing.T) {
		got := settingsframework.MergeDefaults(page, map[string]any{"plain": nil, "count": nil}, true)
		if got["plain"] != "fallback" {
			t.Errorf("plain = %#v, want fallback default", got["plain"])
		}
		if got["count"] != 0 {
			t.Errorf("count = %#v, want int zero", got["count"])
		}
		if got["enabled"] != false {
			t.Errorf("enabled = %#v, want bool zero", got["enabled"])
		}
		if got["token"] != "" {
			t.Errorf("token = %#v, want empty", got["token"])
		}
	})
}

func TestCoerceFieldValue_AllBranches(t *testing.T) {
	min, max := 5, 10
	intField := plugin.SettingsField{Name: "n", Type: plugin.SettingsFieldInt, Min: &min, Max: &max}
	boolField := plugin.SettingsField{Name: "b", Type: plugin.SettingsFieldBool}
	selectField := plugin.SettingsField{
		Name:    "s",
		Type:    plugin.SettingsFieldSelect,
		Options: []plugin.SettingsFieldOption{{Value: "a", Label: "A"}, {Value: "b", Label: "B"}},
	}
	stringField := plugin.SettingsField{Name: "str", Type: plugin.SettingsFieldString}

	cases := []struct {
		name    string
		field   plugin.SettingsField
		raw     any
		want    any
		wantErr bool
	}{
		{"int from float64", intField, float64(7), 7, false},
		{"int from int", intField, 7, 7, false},
		{"int from int64", intField, int64(7), 7, false},
		{"int from json number", intField, json.Number("7"), 7, false},
		{"int from invalid json number", intField, json.Number("7.5"), nil, true},
		{"int from string", intField, " 7 ", 7, false},
		{"int from invalid string", intField, "nope", nil, true},
		{"int from unsupported type", intField, true, nil, true},
		{"int below minimum", intField, 4, nil, true},
		{"int above maximum", intField, 11, nil, true},
		{"bool native", boolField, true, true, false},
		{"bool from string", boolField, " true ", true, false},
		{"bool from invalid string", boolField, "maybe", nil, true},
		{"bool from unsupported type", boolField, 1, nil, true},
		{"select allowed option", selectField, "a", "a", false},
		{"select rejected option", selectField, "z", nil, true},
		{"string value", stringField, "value", "value", false},
		{"string wrong type", stringField, 42, nil, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := settingsframework.CoerceFieldValue(tc.field, tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got value %#v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestValidateSchema_ErrorBranches(t *testing.T) {
	valid := plugin.SettingsPage{
		ID:    "demo/page",
		Title: "Demo",
		Fields: []plugin.SettingsField{
			{Name: "plain", Type: plugin.SettingsFieldString},
		},
	}
	if err := settingsframework.ValidateSchema(valid); err != nil {
		t.Fatalf("ValidateSchema(valid) = %v", err)
	}

	cases := []struct {
		name string
		page plugin.SettingsPage
	}{
		{"empty id", plugin.SettingsPage{Title: "T"}},
		{"blank id", plugin.SettingsPage{ID: "   ", Title: "T"}},
		{"empty title", plugin.SettingsPage{ID: "demo/page"}},
		{"empty field name", plugin.SettingsPage{
			ID:     "demo/page",
			Title:  "T",
			Fields: []plugin.SettingsField{{Name: "  ", Type: plugin.SettingsFieldString}},
		}},
		{"select without options", plugin.SettingsPage{
			ID:     "demo/page",
			Title:  "T",
			Fields: []plugin.SettingsField{{Name: "choice", Type: plugin.SettingsFieldSelect}},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := settingsframework.ValidateSchema(tc.page); err == nil {
				t.Fatal("expected ValidateSchema to fail")
			}
		})
	}
}

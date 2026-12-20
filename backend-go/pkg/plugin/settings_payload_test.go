package plugin_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestDecodeSettingsValuesPayload(t *testing.T) {
	tests := []struct {
		name string
		body string
		want map[string]any
	}{
		{
			name: "empty body",
			body: "",
			want: map[string]any{},
		},
		{
			name: "whitespace only",
			body: " \n\t ",
			want: map[string]any{},
		},
		{
			name: "wrapped values",
			body: `{"values":{"mode":"manual","retries":12}}`,
			want: map[string]any{"mode": "manual", "retries": float64(12)},
		},
		{
			name: "wrapped values take precedence over sibling keys",
			body: `{"values":{"mode":"manual"},"retries":99}`,
			want: map[string]any{"mode": "manual"},
		},
		{
			name: "flat object",
			body: `{"mode":"manual","retries":12}`,
			want: map[string]any{"mode": "manual", "retries": float64(12)},
		},
		{
			name: "null values falls back to flat and drops the literal key",
			body: `{"values":null,"mode":"manual"}`,
			want: map[string]any{"mode": "manual"},
		},
		{
			name: "empty wrapped values",
			body: `{"values":{}}`,
			want: map[string]any{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := plugin.DecodeSettingsValuesPayload(strings.NewReader(tt.body))
			if err != nil {
				t.Fatalf("DecodeSettingsValuesPayload(%q) error: %v", tt.body, err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("DecodeSettingsValuesPayload(%q) = %#v, want %#v", tt.body, got, tt.want)
			}
		})
	}
}

func TestDecodeSettingsValuesPayload_NilReader(t *testing.T) {
	got, err := plugin.DecodeSettingsValuesPayload(nil)
	if err != nil {
		t.Fatalf("DecodeSettingsValuesPayload(nil) error: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("DecodeSettingsValuesPayload(nil) = %#v, want an empty map", got)
	}
}

func TestDecodeSettingsValuesPayload_MalformedJSON(t *testing.T) {
	if _, err := plugin.DecodeSettingsValuesPayload(strings.NewReader(`{"mode":`)); err == nil {
		t.Fatal("expected malformed JSON to return an error")
	}
}

func TestDecodeSettingsValuesPayload_NonObjectValues(t *testing.T) {
	for _, body := range []string{`{"values":"x"}`, `{"values":5}`, `{"values":[1,2]}`} {
		if _, err := plugin.DecodeSettingsValuesPayload(strings.NewReader(body)); err == nil {
			t.Fatalf("expected %s to return an error", body)
		}
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

func TestDecodeSettingsValuesPayload_ReadError(t *testing.T) {
	if _, err := plugin.DecodeSettingsValuesPayload(failingReader{}); err == nil {
		t.Fatal("expected a read error to be propagated")
	}
}

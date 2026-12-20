package plugin

import (
	"reflect"
	"testing"
)

func TestPackageNames(t *testing.T) {
	cases := []struct {
		name string
		opts map[string]any
		want []string
	}{
		{"names list", map[string]any{"names": []string{" cowsay ", "sl", "cowsay", ""}}, []string{"cowsay", "sl"}},
		{"json list", map[string]any{"names": []any{"cowsay", 42, "sl"}}, []string{"cowsay", "sl"}},
		{"names string", map[string]any{"names": "cowsay"}, []string{"cowsay"}},
		{"single name", map[string]any{"name": " cowsay "}, []string{"cowsay"}},
		{"names win over name", map[string]any{"name": "ignored", "names": []string{"cowsay"}}, []string{"cowsay"}},
		{"empty", nil, []string{}},
		{"blank", map[string]any{"name": "  "}, []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := PackageNames(tc.opts)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("PackageNames(%v) = %v, want %v", tc.opts, got, tc.want)
			}
		})
	}
}

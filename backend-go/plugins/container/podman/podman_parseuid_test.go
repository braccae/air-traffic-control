package podman

import "testing"

func TestParseUID(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want int
	}{
		{"int", 2200, 2200},
		{"zero int", 0, 0},
		{"numeric string", "2200", 2200},
		{"non-numeric string", "apps", 0},
		{"empty string", "", 0},
		{"unsupported type", 3.5, 0},
		{"nil", nil, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseUID(tc.in); got != tc.want {
				t.Errorf("parseUID(%v) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}

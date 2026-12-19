package interfaces

import "testing"

func TestFormatBytes(t *testing.T) {
	cases := []struct {
		in   float64
		want string
	}{
		{in: 0, want: "0 B"},
		{in: 512, want: "512 B"},
		{in: 1023, want: "1023 B"},
		{in: 1024, want: "1 KiB"},
		{in: 2048, want: "2 KiB"},
		{in: 1048576, want: "1.0 MiB"},
		{in: 1572864, want: "1.5 MiB"},
		{in: 1073741824, want: "1.00 GiB"},
		{in: 3221225472, want: "3.00 GiB"},
	}
	for _, tc := range cases {
		if got := formatBytes(tc.in); got != tc.want {
			t.Errorf("formatBytes(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

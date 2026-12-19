package smart

import (
	"context"
	"encoding/json"
	"testing"
)

// stubRunner is a scripted plugin.Runner used by the internal tests to drive
// Probe and Read without touching a real host.
type stubRunner struct {
	run func(ctx context.Context, cmd string) (string, error)
}

func (s stubRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	if s.run == nil {
		return "", nil
	}
	return s.run(ctx, cmd)
}

func TestFormatBytes(t *testing.T) {
	cases := []struct {
		name  string
		input float64
		want  string
	}{
		{"terabytes", 2199023255552, "2.0 TB"},
		{"terabyte boundary", 1099511627776, "1.0 TB"},
		{"gigabytes", 1073741824, "1.0 GB"},
		{"gigabyte fraction", 1610612736, "1.5 GB"},
		{"megabytes", 1048576, "1.0 MB"},
		{"megabyte boundary", 2097152, "2.0 MB"},
		{"bytes", 512, "512 B"},
		{"zero", 0, "0 B"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatBytes(tc.input); got != tc.want {
				t.Errorf("formatBytes(%v) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestParseSizeBytes(t *testing.T) {
	cases := []struct {
		name  string
		input any
		want  float64
	}{
		{"float64", float64(123.5), 123.5},
		{"int", 42, 42},
		{"int64", int64(43), 43},
		{"json number", json.Number("44.5"), 44.5},
		{"invalid json number", json.Number("not-a-number"), 0},
		{"string", "1000", 0},
		{"nil", nil, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseSizeBytes(tc.input); got != tc.want {
				t.Errorf("parseSizeBytes(%#v) = %v, want %v", tc.input, got, tc.want)
			}
		})
	}
}

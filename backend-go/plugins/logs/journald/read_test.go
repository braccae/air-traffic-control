package journald_test

import (
	"context"
	"errors"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// journaldPlugin returns the registered journald plugin or fails the test.
func journaldPlugin(t *testing.T) plugin.Plugin {
	t.Helper()
	p, ok := plugin.Get("logs/journald")
	if !ok {
		t.Fatal("logs/journald plugin not registered")
	}
	return p
}

func TestJournaldRead_DefaultCommandAndPayload(t *testing.T) {
	reader := journaldPlugin(t).(plugin.Reader)
	runner := &mockRunner{responses: map[string]string{"journalctl": "first line\nsecond line\n"}}

	data, err := reader.Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if want := "journalctl -n 100 --no-pager"; runner.lastCmd != want {
		t.Errorf("command = %q, want %q", runner.lastCmd, want)
	}
	m := data.(map[string]any)
	if m["unit"] != "" {
		t.Errorf("unit = %v, want empty", m["unit"])
	}
	if m["count"] != 2 {
		t.Errorf("count = %v, want 2", m["count"])
	}
}

func TestJournaldRead_OutputParsing(t *testing.T) {
	cases := []struct {
		name   string
		output string
		want   []string
	}{
		{name: "empty output", output: "", want: nil},
		{name: "blank lines dropped", output: "\n   \n\n", want: nil},
		{name: "single line without newline", output: "only line", want: []string{"only line"}},
		{name: "crlf endings trimmed", output: "first\r\nsecond\r\n", want: []string{"first", "second"}},
		{name: "trailing spaces trimmed", output: "first   \nsecond\t\n", want: []string{"first", "second\t"}},
		{name: "leading spaces kept", output: " first\n  second\n", want: []string{" first", "  second"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reader := journaldPlugin(t).(plugin.Reader)
			runner := &mockRunner{responses: map[string]string{"journalctl": tc.output}}
			data, err := reader.Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
			if err != nil {
				t.Fatalf("Read: %v", err)
			}
			lines := data.(map[string]any)["lines"].([]string)
			if len(lines) != len(tc.want) {
				t.Fatalf("lines = %#v, want %#v", lines, tc.want)
			}
			for i := range tc.want {
				if lines[i] != tc.want[i] {
					t.Errorf("line %d = %q, want %q", i, lines[i], tc.want[i])
				}
			}
		})
	}
}

func TestJournaldRead_OverrideNormalization(t *testing.T) {
	reader := journaldPlugin(t).(plugin.Reader)
	runner := &mockRunner{responses: map[string]string{"journalctl": "line"}}

	_, err := reader.Read(context.Background(), runner, plugin.HostFacts{
		OSFamily: "linux",
		Overrides: map[string]string{
			"unit":     "  systemd-journald.service  ",
			"priority": "  WARNING  ",
			"lines":    "  250  ",
			"scope":    " SYSTEM ",
		},
	})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if want := "journalctl -n 250 --no-pager -u 'systemd-journald.service' -p warning"; runner.lastCmd != want {
		t.Errorf("command = %q, want %q", runner.lastCmd, want)
	}
}

func TestJournaldRead_InvalidScope(t *testing.T) {
	reader := journaldPlugin(t).(plugin.Reader)
	_, err := reader.Read(context.Background(), &mockRunner{}, plugin.HostFacts{
		OSFamily:  "linux",
		Overrides: map[string]string{"scope": "bogus"},
	})
	if err == nil {
		t.Fatal("expected an invalid scope override to fail Read")
	}
}

func TestJournaldRead_RunnerErrorIsPropagated(t *testing.T) {
	reader := journaldPlugin(t).(plugin.Reader)
	sentinel := errors.New("ssh: connect to host: connection refused")
	_, err := reader.Read(context.Background(), &mockRunner{err: sentinel}, plugin.HostFacts{OSFamily: "linux"})
	if !errors.Is(err, sentinel) {
		t.Fatalf("Read error = %v, want %v", err, sentinel)
	}
}

package journald_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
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

// journalRecordPayload mirrors one record of the structured Read payload.
type journalRecordPayload struct {
	Message   string `json:"message"`
	Unit      string `json:"unit"`
	Priority  int    `json:"priority"`
	Timestamp int64  `json:"timestamp"`
}

// journalPayload mirrors the whole structured Read payload.
type journalPayload struct {
	Records []journalRecordPayload `json:"records"`
	Unit    string                 `json:"unit"`
	Count   int                    `json:"count"`
	Skipped int                    `json:"skipped"`
}

// decodeJournalPayload round-trips Read's map through JSON so the test sees
// exactly the wire shape the daemon caches.
func decodeJournalPayload(t *testing.T, data any) journalPayload {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	var out journalPayload
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode payload %s: %v", raw, err)
	}
	return out
}

func TestJournaldRead_DefaultCommandAndPayload(t *testing.T) {
	reader := journaldPlugin(t).(plugin.Reader)
	runner := &mockRunner{responses: map[string]string{"journalctl": "{\"MESSAGE\":\"first line\"}\n{\"MESSAGE\":\"second line\"}\n"}}

	data, err := reader.Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if want := "journalctl -n 100 --no-pager -o json"; runner.lastCmd != want {
		t.Errorf("command = %q, want %q", runner.lastCmd, want)
	}
	m := decodeJournalPayload(t, data)
	if m.Unit != "" {
		t.Errorf("unit = %v, want empty", m.Unit)
	}
	if m.Count != 2 || len(m.Records) != 2 || m.Skipped != 0 {
		t.Errorf("payload = %+v, want two records and no skips", m)
	}
	if m.Records[0].Message != "first line" || m.Records[1].Message != "second line" {
		t.Errorf("messages = %+v", m.Records)
	}
	if m.Records[0].Priority != 6 {
		t.Errorf("default priority = %d, want 6", m.Records[0].Priority)
	}
}

func TestJournaldRead_OutputParsing(t *testing.T) {
	cases := []struct {
		name    string
		output  string
		want    []string
		skipped int
	}{
		{name: "empty output", output: ""},
		{name: "blank lines dropped", output: "\n   \n\n"},
		{name: "single entry without newline", output: `{"MESSAGE":"only entry"}`, want: []string{"only entry"}},
		{name: "crlf endings trimmed", output: "{\"MESSAGE\":\"first\"}\r\n{\"MESSAGE\":\"second\"}\r\n", want: []string{"first", "second"}},
		{name: "surrounding spaces trimmed", output: "  {\"MESSAGE\":\"spaced\"}  \n", want: []string{"spaced"}},
		{name: "non-json line skipped", output: "plain text\n{\"MESSAGE\":\"kept\"}", want: []string{"kept"}, skipped: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reader := journaldPlugin(t).(plugin.Reader)
			runner := &mockRunner{responses: map[string]string{"journalctl": tc.output}}
			data, err := reader.Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
			if err != nil {
				t.Fatalf("Read: %v", err)
			}
			m := decodeJournalPayload(t, data)
			if len(m.Records) != len(tc.want) {
				t.Fatalf("records = %#v, want %#v", m.Records, tc.want)
			}
			for i := range tc.want {
				if m.Records[i].Message != tc.want[i] {
					t.Errorf("record %d = %q, want %q", i, m.Records[i].Message, tc.want[i])
				}
			}
			if m.Skipped != tc.skipped || m.Count != len(tc.want) {
				t.Errorf("count/skipped = %d/%d, want %d/%d", m.Count, m.Skipped, len(tc.want), tc.skipped)
			}
		})
	}
}

func TestJournaldRead_Records(t *testing.T) {
	reader := journaldPlugin(t).(plugin.Reader)
	output := strings.Join([]string{
		`{"MESSAGE":"Started Caddy.","_SYSTEMD_UNIT":"caddy.service","PRIORITY":"6","__REALTIME_TIMESTAMP":"1766500000123456"}`,
		`{"MESSAGE":"disk full","_SYSTEMD_UNIT":"kernel","PRIORITY":"3","__REALTIME_TIMESTAMP":"1766500001000000"}`,
		`{"MESSAGE":"no priority or time"}`,
		`{"MESSAGE":"bad timestamp","__REALTIME_TIMESTAMP":"not-a-number"}`,
		`{"MESSAGE":[104,105],"PRIORITY":"5"}`, // journald byte-array message
		`{"PRIORITY":"2"}`,                     // no MESSAGE at all
		`not json`,
		``,
	}, "\n")
	runner := &mockRunner{responses: map[string]string{"journalctl": output}}

	data, err := reader.Read(context.Background(), runner, plugin.HostFacts{
		OSFamily:  "linux",
		Overrides: map[string]string{"unit": "sshd", "priority": "warning"},
	})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if !strings.Contains(runner.lastCmd, "-o json") {
		t.Errorf("command = %q, want -o json", runner.lastCmd)
	}
	if !strings.Contains(runner.lastCmd, "-u 'sshd'") || !strings.Contains(runner.lastCmd, "-p warning") {
		t.Errorf("command = %q, want the validated unit and priority flags", runner.lastCmd)
	}

	m := decodeJournalPayload(t, data)
	if m.Unit != "sshd" {
		t.Errorf("unit = %q, want the override echoed", m.Unit)
	}
	if m.Count != 4 || len(m.Records) != 4 || m.Skipped != 3 {
		t.Fatalf("payload = %+v, want 4 records and 3 skips", m)
	}

	want := []journalRecordPayload{
		{Message: "Started Caddy.", Unit: "caddy.service", Priority: 6, Timestamp: 1766500000123},
		{Message: "disk full", Unit: "kernel", Priority: 3, Timestamp: 1766500001000},
		{Message: "no priority or time", Unit: "", Priority: 6, Timestamp: 0},
		{Message: "bad timestamp", Unit: "", Priority: 6, Timestamp: 0},
	}
	for i := range want {
		if m.Records[i] != want[i] {
			t.Errorf("record %d = %+v, want %+v", i, m.Records[i], want[i])
		}
	}
}

func TestJournaldRead_OverrideNormalization(t *testing.T) {
	reader := journaldPlugin(t).(plugin.Reader)
	runner := &mockRunner{responses: map[string]string{"journalctl": `{"MESSAGE":"line"}`}}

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
	if want := "journalctl -n 250 --no-pager -o json -u 'systemd-journald.service' -p warning"; runner.lastCmd != want {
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

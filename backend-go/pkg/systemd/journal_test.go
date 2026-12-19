package systemd_test

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/systemd"
)

func TestJournalRequiresRunner(t *testing.T) {
	if _, err := systemd.Journal(context.Background(), nil, systemd.ScopeSystem, systemd.JournalOptions{}); err == nil {
		t.Fatal("expected error for nil runner")
	}
}

func TestJournalClampsLineCount(t *testing.T) {
	for _, tc := range []struct {
		lines int
		want  string
	}{
		{0, "-n 200"},
		{-5, "-n 200"},
		{50, "-n 50"},
		{9999, "-n 5000"},
	} {
		var got string
		r := funcRunner(func(cmd string) (string, error) { got = cmd; return "", nil })
		if _, err := systemd.Journal(context.Background(), r, systemd.ScopeSystem, systemd.JournalOptions{Lines: tc.lines}); err != nil {
			t.Fatalf("Journal(lines=%d): %v", tc.lines, err)
		}
		if !strings.Contains(got, tc.want) {
			t.Errorf("lines=%d: command %q missing %q", tc.lines, got, tc.want)
		}
	}
}

func TestJournalAcceptsNumericPriority(t *testing.T) {
	var got string
	r := funcRunner(func(cmd string) (string, error) { got = cmd; return "", nil })
	if _, err := systemd.Journal(context.Background(), r, systemd.ScopeSystem, systemd.JournalOptions{Priority: " 6 "}); err != nil {
		t.Fatalf("Journal: %v", err)
	}
	if !strings.Contains(got, "-p 6") {
		t.Errorf("command %q missing -p 6", got)
	}
}

func TestJournalRejectsInvalidPriority(t *testing.T) {
	ran := false
	r := funcRunner(func(string) (string, error) { ran = true; return "", nil })
	_, err := systemd.Journal(context.Background(), r, systemd.ScopeSystem, systemd.JournalOptions{Priority: "verbose"})
	if err == nil || !strings.Contains(err.Error(), "invalid journal priority") {
		t.Fatalf("expected priority validation error, got: %v", err)
	}
	if ran {
		t.Fatal("no journal command may run for an invalid priority")
	}
}

func TestJournalPropagatesCommandFailure(t *testing.T) {
	long := strings.Repeat("journal unavailable: ", 30)
	r := funcRunner(func(string) (string, error) { return long, errSSHRefused })
	_, err := systemd.Journal(context.Background(), r, systemd.ScopeSystem, systemd.JournalOptions{})
	if err == nil || !strings.Contains(err.Error(), "journalctl failed") {
		t.Fatalf("expected journalctl failure, got: %v", err)
	}
	if !strings.Contains(err.Error(), "…") {
		t.Errorf("long stderr must be truncated with an ellipsis: %v", err)
	}
}

// journalEdgeCases exercises every optional field shape journald emits:
// missing/null values, numeric PIDs, byte arrays with out-of-range members,
// arrays that are not byte arrays, objects and booleans.
const journalEdgeCases = `{"PRIORITY":6,"MESSAGE":"no unit, no timestamp"}
{"__REALTIME_TIMESTAMP":"0","PRIORITY":"3","MESSAGE":null,"_PID":1234}
{"__REALTIME_TIMESTAMP":"not-a-number","PRIORITY":"bogus","MESSAGE":[65,300,66]}
{"MESSAGE":[1,"x",2]}
{"MESSAGE":{"nested":true}}
{"MESSAGE":true}
{not json
`

func TestJournalSkipsAndDefaultsMalformedFields(t *testing.T) {
	r := funcRunner(func(string) (string, error) { return journalEdgeCases, nil })
	entries, err := systemd.Journal(context.Background(), r, systemd.ScopeSystem, systemd.JournalOptions{})
	if err != nil {
		t.Fatalf("Journal: %v", err)
	}
	if len(entries) != 6 {
		t.Fatalf("expected 6 parseable entries (invalid JSON line skipped), got %d: %+v", len(entries), entries)
	}

	if entries[0].Timestamp != "" || entries[0].Level != "info" {
		t.Errorf("unexpected first entry: %+v", entries[0])
	}
	if entries[1].PID != "1234" || entries[1].Timestamp != "" || entries[1].Message != "" {
		t.Errorf("numeric PID/null message mishandled: %+v", entries[1])
	}
	if entries[2].Message != "AB" {
		t.Errorf("out-of-range byte members must be dropped, got %q", entries[2].Message)
	}
	if entries[2].Level != "" {
		t.Errorf("invalid priority must leave Level empty, got %q", entries[2].Level)
	}
	for i, e := range entries[3:] {
		if e.Message != "" {
			t.Errorf("entry %d: non-scalar message must decode to empty, got %q", i+3, e.Message)
		}
	}
}

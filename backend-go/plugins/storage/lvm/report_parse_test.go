package lvm

import (
	"strings"
	"testing"
)

func TestParseLVMReport_EmptyAndSentinels(t *testing.T) {
	for _, raw := range []string{"", "   \n\t", "NO_VGS", "  NO_LVS  \n", "NO_PVS\n"} {
		rep, msgs := parseLVMReport(raw)
		if len(rep.Report) != 0 {
			t.Errorf("parseLVMReport(%q): expected empty report, got %+v", raw, rep)
		}
		if len(msgs) != 0 {
			t.Errorf("parseLVMReport(%q): expected no messages, got %v", raw, msgs)
		}
	}
}

func TestParseLVMReport_ValidJSON(t *testing.T) {
	rep, msgs := parseLVMReport(`{"report":[{"vg":[{"vg_name":"vg_data"}]}]}`)
	if len(msgs) != 0 {
		t.Fatalf("expected no messages, got %v", msgs)
	}
	if len(rep.Report) != 1 || len(rep.Report[0].VG) != 1 {
		t.Fatalf("unexpected report: %+v", rep)
	}
	if got := jsonField(rep.Report[0].VG[0], "vg_name"); got != "vg_data" {
		t.Errorf("expected vg_data, got %q", got)
	}
}

// LVM sometimes prints a warning line before the JSON envelope; parsing must
// retry from the first brace.
func TestParseLVMReport_LeadingWarningLine(t *testing.T) {
	rep, msgs := parseLVMReport("  WARNING: locking_type is deprecated\n" + `{"report":[{"vg":[{"vg_name":"vg_data"}]}]}`)
	if len(msgs) != 0 {
		t.Fatalf("expected no messages, got %v", msgs)
	}
	if len(rep.Report) != 1 || len(rep.Report[0].VG) != 1 {
		t.Fatalf("expected the JSON after the warning line to parse, got %+v", rep)
	}
}

func TestParseLVMReport_Unparseable(t *testing.T) {
	cases := map[string]string{
		"no brace at all":     "not json",
		"invalid after brace": "warning\n{broken",
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			rep, msgs := parseLVMReport(raw)
			if len(rep.Report) != 0 {
				t.Errorf("expected empty report, got %+v", rep)
			}
			if len(msgs) != 1 || !strings.Contains(msgs[0], "unparseable LVM report") {
				t.Errorf("expected one unparseable-report message, got %v", msgs)
			}
		})
	}
}

// Only error-severity log entries with a non-blank message become callers'
// error list; warnings and blank errors are ignored.
func TestParseLVMReport_FiltersLogMessages(t *testing.T) {
	raw := `{
	  "report": [{"vg": []}],
	  "log": [
	    {"log_type":"error","log_message":"  boom  "},
	    {"log_type":"Error","log_message":"second"},
	    {"log_type":"warning","log_message":"ignore me"},
	    {"log_type":"error","log_message":"   "}
	  ]
	}`
	_, msgs := parseLVMReport(raw)
	if len(msgs) != 2 || msgs[0] != "boom" || msgs[1] != "second" {
		t.Fatalf("expected trimmed error messages [boom second], got %v", msgs)
	}
}

func TestJSONField_CoercesNonStrings(t *testing.T) {
	m := map[string]any{
		"str":  "  hello  ",
		"num":  42.5,
		"int":  7,
		"bool": true,
		"nil":  nil,
	}
	cases := map[string]string{
		"str":     "hello",
		"num":     "42.5",
		"int":     "7",
		"bool":    "true",
		"nil":     "",
		"missing": "",
	}
	for key, want := range cases {
		if got := jsonField(m, key); got != want {
			t.Errorf("jsonField(%q) = %q, want %q", key, got, want)
		}
	}
}

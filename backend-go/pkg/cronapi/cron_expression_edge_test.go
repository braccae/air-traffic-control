package cronapi

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseFieldErrors(t *testing.T) {
	tests := []struct {
		name  string
		field string
		spec  fieldSpec
		want  string
	}{
		{"empty field", "  ", specs[0], "Empty minute field"},
		{"empty list entry", "1,,2", specs[0], "Empty minute list entry"},
		{"too many slash parts", "1/2/3", specs[0], "Invalid minute segment"},
		{"non-numeric step", "*/nope", specs[0], "Invalid step"},
		{"zero step", "*/0", specs[0], "Invalid step"},
		{"range with too many parts", "1-2-3", specs[0], "Invalid minute range"},
		{"range bad start", "x-5", specs[0], "Invalid minute value"},
		{"range bad end", "5-x", specs[0], "Invalid minute value"},
		{"reversed range", "5-3", specs[0], "start after end"},
		{"single bad value", "x", specs[0], "Invalid minute value"},
		{"out of range", "60", specs[0], "out of range 0-59"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := parseField(tt.field, tt.spec)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("parseField(%q) error = %v, want containing %q", tt.field, err, tt.want)
			}
		})
	}
}

func TestParseFieldNamesAndSteps(t *testing.T) {
	all := func(min, max int) []int {
		out := make([]int, 0, max-min+1)
		for v := min; v <= max; v++ {
			out = append(out, v)
		}
		return out
	}
	tests := []struct {
		name       string
		field      string
		spec       fieldSpec
		want       []int
		restricted bool
	}{
		{"month name", "jan", specs[3], []int{1}, true},
		{"month name range", "JAN-mar", specs[3], []int{1, 2, 3}, true},
		{"dow name", "mon", specs[4], []int{1}, true},
		{"dow name range with step", "mon-fri/2", specs[4], []int{1, 3, 5}, true},
		{"dow 7 normalizes to sunday", "7", specs[4], []int{0}, true},
		{"dow name and 7 dedupe", "sun,7", specs[4], []int{0}, true},
		{"wildcard step", "*/20", specs[0], []int{0, 20, 40}, true},
		{"start with step runs to max", "10/20", specs[0], []int{10, 30, 50}, true},
		{"star is unrestricted", "*", specs[0], all(0, 59), false},
		{"question mark is unrestricted", "?", specs[0], all(0, 59), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, restricted, err := parseField(tt.field, tt.spec)
			if err != nil {
				t.Fatalf("parseField(%q) unexpected error: %v", tt.field, err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("parseField(%q) = %v, want %v", tt.field, got, tt.want)
			}
			if restricted != tt.restricted {
				t.Fatalf("parseField(%q) restricted = %v, want %v", tt.field, restricted, tt.restricted)
			}
		})
	}
}

func TestParseCronExpressionErrors(t *testing.T) {
	tests := []struct {
		name string
		expr string
		want string
	}{
		{"empty", "   ", "Cron expression is required"},
		{"too few fields", "* * * *", "exactly 5 fields"},
		{"too many fields", "* * * * * *", "exactly 5 fields"},
		{"bad minute", "x * * * *", "Invalid minute"},
		{"bad hour", "* x * * *", "Invalid hour"},
		{"bad day of month", "* * x * *", "Invalid day-of-month"},
		{"bad month", "* * * x *", "Invalid month"},
		{"bad day of week", "* * * * x", "Invalid day-of-week"},
		{"minute out of range", "60 * * * *", "out of range"},
		{"hour out of range", "* 24 * * *", "out of range"},
		{"day of month out of range", "* * 0 * *", "out of range"},
		{"month out of range", "* * * 13 *", "out of range"},
		{"day of week out of range", "* * * * 8", "out of range"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := ParseCronExpression(tt.expr); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ParseCronExpression(%q) error = %v, want containing %q", tt.expr, err, tt.want)
			}
		})
	}
}

func TestParseCronExpressionCanonicalizes(t *testing.T) {
	tests := []struct{ in, want string }{
		{"  @DAILY ", "0 0 * * *"},
		{" 0   0  *  *  * ", "0 0 * * *"},
		{"@annually", "0 0 1 1 *"},
	}
	for _, tt := range tests {
		parsed, err := ParseCronExpression(tt.in)
		if err != nil {
			t.Fatalf("ParseCronExpression(%q) unexpected error: %v", tt.in, err)
		}
		if parsed.Expression != tt.want {
			t.Fatalf("ParseCronExpression(%q).Expression = %q, want %q", tt.in, parsed.Expression, tt.want)
		}
	}
}

func TestValidateCronExpression(t *testing.T) {
	ok, msg, canonical := ValidateCronExpression("*/15 * * * *")
	if !ok || msg != "" || canonical != "*/15 * * * *" {
		t.Fatalf("ValidateCronExpression(valid) = %v, %q, %q", ok, msg, canonical)
	}

	ok, msg, canonical = ValidateCronExpression("not a cron")
	if ok || !strings.Contains(msg, "exactly 5 fields") || canonical != "" {
		t.Fatalf("ValidateCronExpression(invalid) = %v, %q, %q", ok, msg, canonical)
	}
}

func TestNextCronRunEdgeCases(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 30, 0, time.Local) // Thursday
	tests := []struct {
		name string
		expr string
		want time.Time
	}{
		{"day of month and day of week use OR when both restricted", "0 0 13 * 5", time.Date(2026, 1, 2, 0, 0, 0, 0, time.Local)},
		{"day of month only", "0 0 13 * *", time.Date(2026, 1, 13, 0, 0, 0, 0, time.Local)},
		{"day of week only", "0 0 * * 1", time.Date(2026, 1, 5, 0, 0, 0, 0, time.Local)},
		{"month skip", "0 0 1 3 *", time.Date(2026, 3, 1, 0, 0, 0, 0, time.Local)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parsed, err := ParseCronExpression(tt.expr)
			if err != nil {
				t.Fatalf("parse %q: %v", tt.expr, err)
			}
			got := NextCronRun(parsed, base.UnixMilli())
			if got == nil || *got != tt.want.UnixMilli() {
				t.Fatalf("NextCronRun(%q) = %v, want %v", tt.expr, got, tt.want)
			}
		})
	}
}

func TestNextCronRunNeverFires(t *testing.T) {
	parsed, err := ParseCronExpression("0 0 31 2 *") // February never has 31 days
	if err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}
	if got := NextCronRun(parsed, time.Now().UnixMilli()); got != nil {
		t.Fatalf("expected no next run, got %v", *got)
	}
}

package ups

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// readStateWithOverrides runs Read with per-host plugin overrides applied.
func readStateWithOverrides(t *testing.T, r *fakeRunner, overrides map[string]string) State {
	t.Helper()
	data, err := New().Read(context.Background(), r, plugin.HostFacts{OSFamily: "linux", Overrides: overrides})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	state, ok := data.(State)
	if !ok {
		t.Fatalf("unexpected payload type %T", data)
	}
	return state
}

func TestNutServerTarget(t *testing.T) {
	tests := []struct {
		name      string
		overrides map[string]string
		want      string
		wantWarn  []string
	}{
		{name: "nil overrides", want: ""},
		{name: "blank values", overrides: map[string]string{"nut_host": "  ", "nut_port": ""}, want: ""},
		{name: "host and port", overrides: map[string]string{"nut_host": "nut.local", "nut_port": "3493"}, want: "nut.local:3493"},
		{name: "host only", overrides: map[string]string{"nut_host": "192.168.1.10"}, want: "192.168.1.10"},
		{name: "port only targets localhost", overrides: map[string]string{"nut_port": " 3493 "}, want: "localhost:3493"},
		{name: "ipv6 loopback without port", overrides: map[string]string{"nut_host": "::1"}, want: "::1"},
		{name: "ipv6 loopback with port drops port", overrides: map[string]string{"nut_host": "::1", "nut_port": "3493"}, want: "::1", wantWarn: []string{`port "3493" for IPv6 host "::1"`}},
		{name: "hostname with dots and hyphens", overrides: map[string]string{"nut_host": "nut-server.example-home.lan"}, want: "nut-server.example-home.lan"},
		{name: "host with shell metacharacters", overrides: map[string]string{"nut_host": "foo;rm -rf /"}, want: "", wantWarn: []string{"foo;rm -rf /"}},
		{name: "host with space", overrides: map[string]string{"nut_host": "a b"}, want: "", wantWarn: []string{"a b"}},
		{name: "port zero", overrides: map[string]string{"nut_port": "0"}, want: "", wantWarn: []string{"0"}},
		{name: "port too high", overrides: map[string]string{"nut_port": "65536"}, want: "", wantWarn: []string{"65536"}},
		{name: "port not a number", overrides: map[string]string{"nut_port": "not-a-port"}, want: "", wantWarn: []string{"not-a-port"}},
		{name: "valid host invalid port keeps host", overrides: map[string]string{"nut_host": "nut.local", "nut_port": "70000"}, want: "nut.local", wantWarn: []string{"70000"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var warnings []string
			got := nutServerTarget(plugin.HostFacts{Overrides: tt.overrides}, &warnings)
			if got != tt.want {
				t.Errorf("nutServerTarget(%v) = %q, want %q", tt.overrides, got, tt.want)
			}
			if len(warnings) != len(tt.wantWarn) {
				t.Fatalf("warnings = %v, want %d", warnings, len(tt.wantWarn))
			}
			for i, substr := range tt.wantWarn {
				if !strings.Contains(warnings[i], substr) {
					t.Errorf("warning[%d] = %q, want it to mention %q", i, warnings[i], substr)
				}
			}
		})
	}
}

func TestReadNutServerTargetOnEveryCommand(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"upsc -l nut.local:3493 2>/dev/null":       {err: errors.New("list failed")},
		"upsc ups@nut.local:3493 2>/dev/null":      {out: "battery.charge: 80\n"},
		"upscmd -l ups@nut.local:3493 2>/dev/null": {},
	})

	state := readStateWithOverrides(t, r, map[string]string{"nut_host": "nut.local", "nut_port": "3493"})
	if len(state.Devices) != 1 || state.Devices[0].BatteryCharge != 80 {
		t.Fatalf("devices = %+v, want the default device from the remote server", state.Devices)
	}
	calls := r.callList()
	if len(calls) != 4 {
		t.Fatalf("calls = %v, want list, plain fallback, device query and command inventory", calls)
	}
	for _, call := range calls {
		if strings.Contains(call, " -h ") || strings.Contains(call, " -p ") {
			t.Errorf("call %q uses an upsc option flag; the server is positional", call)
		}
		if !strings.Contains(call, "nut.local:3493") {
			t.Errorf("call %q does not carry the NUT server target", call)
		}
	}
}

func TestReadNutServerPartialOverrides(t *testing.T) {
	t.Run("host only", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{
			"upsc -l nut.local 2>/dev/null":       {out: "ups\n"},
			"upsc ups@nut.local 2>/dev/null":      {out: "ups.status: OL\n"},
			"upscmd -l ups@nut.local 2>/dev/null": {},
		})
		state := readStateWithOverrides(t, r, map[string]string{"nut_host": "nut.local"})
		if len(state.Devices) != 1 {
			t.Fatalf("devices = %+v, want one", state.Devices)
		}
		want := []string{"upsc -l nut.local 2>/dev/null", "upsc ups@nut.local 2>/dev/null", "upscmd -l ups@nut.local 2>/dev/null"}
		if got := r.callList(); strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("calls = %v, want %v", got, want)
		}
	})

	t.Run("port only", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{
			"upsc -l localhost:3493 2>/dev/null":       {out: "ups\n"},
			"upsc ups@localhost:3493 2>/dev/null":      {out: "ups.status: OL\n"},
			"upscmd -l ups@localhost:3493 2>/dev/null": {},
		})
		state := readStateWithOverrides(t, r, map[string]string{"nut_port": "3493"})
		if len(state.Devices) != 1 {
			t.Fatalf("devices = %+v, want one", state.Devices)
		}
		want := []string{"upsc -l localhost:3493 2>/dev/null", "upsc ups@localhost:3493 2>/dev/null", "upscmd -l ups@localhost:3493 2>/dev/null"}
		if got := r.callList(); strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("calls = %v, want %v", got, want)
		}
	})
}

func TestReadNutServerInvalidOverridesFallBackToLocal(t *testing.T) {
	tests := []struct {
		name      string
		overrides map[string]string
		bad       string
	}{
		{name: "host metacharacters", overrides: map[string]string{"nut_host": "foo;rm -rf /"}, bad: "foo;rm -rf /"},
		{name: "host with space", overrides: map[string]string{"nut_host": "a b"}, bad: "a b"},
		{name: "port zero", overrides: map[string]string{"nut_port": "0"}, bad: "0"},
		{name: "port too high", overrides: map[string]string{"nut_port": "65536"}, bad: "65536"},
		{name: "port not a number", overrides: map[string]string{"nut_port": "not-a-port"}, bad: "not-a-port"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newFakeRunner(map[string]fakeResult{
				"upsc -l 2>/dev/null":       {out: "ups\n"},
				"upsc ups 2>/dev/null":      {out: "ups.status: OL\n"},
				"upscmd -l ups 2>/dev/null": {},
			})
			state := readStateWithOverrides(t, r, tt.overrides)
			if len(state.Devices) != 1 {
				t.Fatalf("devices = %+v, want collection to continue against the local default", state.Devices)
			}
			if !hasWarningContaining(state.Warnings, tt.bad) {
				t.Errorf("warnings = %v, want the rejected value %q recorded", state.Warnings, tt.bad)
			}
			for _, call := range r.callList() {
				if strings.Contains(call, tt.bad) || strings.Contains(call, " -h ") || strings.Contains(call, " -p ") {
					t.Errorf("call = %q, want the rejected override left out", call)
				}
			}
		})
	}
}

func TestReadNoNutServerOverridesKeepsCommands(t *testing.T) {
	tests := []struct {
		name      string
		overrides map[string]string
	}{
		{name: "nil", overrides: nil},
		{name: "blank", overrides: map[string]string{"nut_host": "", "nut_port": " "}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newFakeRunner(map[string]fakeResult{
				"upsc -l 2>/dev/null":       {out: "ups\n"},
				"upsc ups 2>/dev/null":      {out: "ups.status: OL\n"},
				"upscmd -l ups 2>/dev/null": {},
			})
			state := readStateWithOverrides(t, r, tt.overrides)
			if len(state.Devices) != 1 {
				t.Fatalf("devices = %+v, want one", state.Devices)
			}
			want := []string{"upsc -l 2>/dev/null", "upsc ups 2>/dev/null", "upscmd -l ups 2>/dev/null"}
			if got := r.callList(); strings.Join(got, "|") != strings.Join(want, "|") {
				t.Errorf("calls = %v, want the unchanged local commands %v", got, want)
			}
		})
	}
}

// TestUpscCommandsNeverUseOptionFlags is the regression guard for the -h/-p
// bug: real upsc treats -h as help, so no recorded command may pass either as
// an option flag.
func TestUpscCommandsNeverUseOptionFlags(t *testing.T) {
	tests := []struct {
		name      string
		overrides map[string]string
		results   map[string]fakeResult
	}{
		{
			name:      "host and port",
			overrides: map[string]string{"nut_host": "nut.local", "nut_port": "3493"},
			results: map[string]fakeResult{
				"upsc -l nut.local:3493 2>/dev/null":       {out: "ups\n"},
				"upsc ups@nut.local:3493 2>/dev/null":      {out: "ups.status: OL\n"},
				"upscmd -l ups@nut.local:3493 2>/dev/null": {},
			},
		},
		{
			name:      "host only",
			overrides: map[string]string{"nut_host": "nut.local"},
			results: map[string]fakeResult{
				"upsc -l nut.local 2>/dev/null":       {out: "ups\n"},
				"upsc ups@nut.local 2>/dev/null":      {out: "ups.status: OL\n"},
				"upscmd -l ups@nut.local 2>/dev/null": {},
			},
		},
		{
			name:      "port only",
			overrides: map[string]string{"nut_port": "3493"},
			results: map[string]fakeResult{
				"upsc -l localhost:3493 2>/dev/null":       {out: "ups\n"},
				"upsc ups@localhost:3493 2>/dev/null":      {out: "ups.status: OL\n"},
				"upscmd -l ups@localhost:3493 2>/dev/null": {},
			},
		},
		{
			name:      "ipv6 host with port",
			overrides: map[string]string{"nut_host": "::1", "nut_port": "3493"},
			results: map[string]fakeResult{
				"upsc -l ::1 2>/dev/null":       {out: "ups\n"},
				"upsc ups@::1 2>/dev/null":      {out: "ups.status: OL\n"},
				"upscmd -l ups@::1 2>/dev/null": {},
			},
		},
		{
			name:      "invalid overrides",
			overrides: map[string]string{"nut_host": "a b", "nut_port": "0"},
			results: map[string]fakeResult{
				"upsc -l 2>/dev/null":       {out: "ups\n"},
				"upsc ups 2>/dev/null":      {out: "ups.status: OL\n"},
				"upscmd -l ups 2>/dev/null": {},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newFakeRunner(tt.results)
			readStateWithOverrides(t, r, tt.overrides)
			calls := r.callList()
			if len(calls) == 0 {
				t.Fatal("no commands recorded")
			}
			for _, call := range calls {
				if strings.Contains(call, " -h ") || strings.Contains(call, " -p ") {
					t.Errorf("recorded command %q passes -h or -p to upsc, where -h means help", call)
				}
			}
		})
	}
}

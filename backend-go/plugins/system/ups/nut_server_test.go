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

func TestNutServerArgs(t *testing.T) {
	tests := []struct {
		name      string
		overrides map[string]string
		want      string
		wantWarn  []string
	}{
		{name: "nil overrides", want: ""},
		{name: "blank values", overrides: map[string]string{"nut_host": "  ", "nut_port": ""}, want: ""},
		{name: "host and port", overrides: map[string]string{"nut_host": "nut.local", "nut_port": "3493"}, want: "-h nut.local -p 3493 "},
		{name: "host only", overrides: map[string]string{"nut_host": "192.168.1.10"}, want: "-h 192.168.1.10 "},
		{name: "port only", overrides: map[string]string{"nut_port": " 3493 "}, want: "-p 3493 "},
		{name: "ipv6 loopback", overrides: map[string]string{"nut_host": "::1"}, want: "-h ::1 "},
		{name: "hostname with dots and hyphens", overrides: map[string]string{"nut_host": "nut-server.example-home.lan"}, want: "-h nut-server.example-home.lan "},
		{name: "host with shell metacharacters", overrides: map[string]string{"nut_host": "foo;rm -rf /"}, want: "", wantWarn: []string{"foo;rm -rf /"}},
		{name: "host with space", overrides: map[string]string{"nut_host": "a b"}, want: "", wantWarn: []string{"a b"}},
		{name: "port zero", overrides: map[string]string{"nut_port": "0"}, want: "", wantWarn: []string{"0"}},
		{name: "port too high", overrides: map[string]string{"nut_port": "65536"}, want: "", wantWarn: []string{"65536"}},
		{name: "port not a number", overrides: map[string]string{"nut_port": "not-a-port"}, want: "", wantWarn: []string{"not-a-port"}},
		{name: "valid host invalid port", overrides: map[string]string{"nut_host": "nut.local", "nut_port": "70000"}, want: "-h nut.local ", wantWarn: []string{"70000"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var warnings []string
			got := nutServerArgs(plugin.HostFacts{Overrides: tt.overrides}, &warnings)
			if got != tt.want {
				t.Errorf("nutServerArgs(%v) = %q, want %q", tt.overrides, got, tt.want)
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

func TestReadNutServerPrefixOnEveryCommand(t *testing.T) {
	r := newFakeRunner(map[string]fakeResult{
		"upsc -h nut.local -p 3493 -l 2>/dev/null":  {err: errors.New("list failed")},
		"upsc -h nut.local -p 3493 2>/dev/null":     {out: "battery.charge: 80\n"},
		"upsc -h nut.local -p 3493 ups 2>/dev/null": {out: "battery.charge: 80\n"},
	})

	state := readStateWithOverrides(t, r, map[string]string{"nut_host": "nut.local", "nut_port": "3493"})
	if len(state.Devices) != 1 || state.Devices[0].BatteryCharge != 80 {
		t.Fatalf("devices = %+v, want the default device from the remote server", state.Devices)
	}
	calls := r.callList()
	if len(calls) != 3 {
		t.Fatalf("calls = %v, want list, plain fallback and device query", calls)
	}
	for _, call := range calls {
		if !strings.HasPrefix(call, "upsc -h nut.local -p 3493 ") {
			t.Errorf("call %q does not carry the NUT server prefix", call)
		}
	}
}

func TestReadNutServerPartialOverrides(t *testing.T) {
	t.Run("host only", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{
			"upsc -h nut.local -l 2>/dev/null":  {out: "ups\n"},
			"upsc -h nut.local ups 2>/dev/null": {out: "ups.status: OL\n"},
		})
		state := readStateWithOverrides(t, r, map[string]string{"nut_host": "nut.local"})
		if len(state.Devices) != 1 {
			t.Fatalf("devices = %+v, want one", state.Devices)
		}
		for _, call := range r.callList() {
			if !strings.HasPrefix(call, "upsc -h nut.local ") || strings.Contains(call, "-p") {
				t.Errorf("call = %q, want only the -h prefix", call)
			}
		}
	})

	t.Run("port only", func(t *testing.T) {
		r := newFakeRunner(map[string]fakeResult{
			"upsc -p 3493 -l 2>/dev/null":  {out: "ups\n"},
			"upsc -p 3493 ups 2>/dev/null": {out: "ups.status: OL\n"},
		})
		state := readStateWithOverrides(t, r, map[string]string{"nut_port": "3493"})
		if len(state.Devices) != 1 {
			t.Fatalf("devices = %+v, want one", state.Devices)
		}
		for _, call := range r.callList() {
			if !strings.HasPrefix(call, "upsc -p 3493 ") || strings.Contains(call, "-h") {
				t.Errorf("call = %q, want only the -p prefix", call)
			}
		}
	})
}

func TestReadNutServerInvalidOverridesFallBackToLocal(t *testing.T) {
	tests := []struct {
		name      string
		overrides map[string]string
		bad       string
		flag      string
	}{
		{name: "host metacharacters", overrides: map[string]string{"nut_host": "foo;rm -rf /"}, bad: "foo;rm -rf /", flag: "-h"},
		{name: "host with space", overrides: map[string]string{"nut_host": "a b"}, bad: "a b", flag: "-h"},
		{name: "port zero", overrides: map[string]string{"nut_port": "0"}, bad: "0", flag: "-p"},
		{name: "port too high", overrides: map[string]string{"nut_port": "65536"}, bad: "65536", flag: "-p"},
		{name: "port not a number", overrides: map[string]string{"nut_port": "not-a-port"}, bad: "not-a-port", flag: "-p"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newFakeRunner(map[string]fakeResult{
				"upsc -l 2>/dev/null":  {out: "ups\n"},
				"upsc ups 2>/dev/null": {out: "ups.status: OL\n"},
			})
			state := readStateWithOverrides(t, r, tt.overrides)
			if len(state.Devices) != 1 {
				t.Fatalf("devices = %+v, want collection to continue against the local default", state.Devices)
			}
			if !hasWarningContaining(state.Warnings, tt.bad) {
				t.Errorf("warnings = %v, want the rejected value %q recorded", state.Warnings, tt.bad)
			}
			for _, call := range r.callList() {
				if strings.Contains(call, tt.flag) || strings.Contains(call, tt.bad) {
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
				"upsc -l 2>/dev/null":  {out: "ups\n"},
				"upsc ups 2>/dev/null": {out: "ups.status: OL\n"},
			})
			state := readStateWithOverrides(t, r, tt.overrides)
			if len(state.Devices) != 1 {
				t.Fatalf("devices = %+v, want one", state.Devices)
			}
			want := []string{"upsc -l 2>/dev/null", "upsc ups 2>/dev/null"}
			if got := r.callList(); strings.Join(got, "|") != strings.Join(want, "|") {
				t.Errorf("calls = %v, want the unchanged local commands %v", got, want)
			}
		})
	}
}

package firewalld

import (
	"reflect"
	"strings"
	"testing"
)

func TestValidPortOrRange(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"empty", "", false},
		{"blank", "   ", false},
		{"single low", "1", true},
		{"single zero", "0", false},
		{"single out of range", "65536", false},
		{"single non numeric", "http", false},
		{"range", "8000-8080", true},
		{"range reversed", "8080-8000", false},
		{"range too many parts", "80-90-100", false},
		{"range bad start", "x-90", false},
		{"range bad end", "80-x", false},
		{"range start out of range", "0-90", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := validPortOrRange(tc.in); got != tc.want {
				t.Errorf("validPortOrRange(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestValidIPOrCIDR(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"empty", "", false},
		{"ipv4", "192.168.1.10", true},
		{"cidr", "100.64.0.0/10", true},
		{"invalid", "not-an-ip", false},
		{"invalid prefix", "192.168.1.10/33", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := validIPOrCIDR(tc.in); got != tc.want {
				t.Errorf("validIPOrCIDR(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestParseForwardPortSpec(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want ForwardPort
		ok   bool
	}{
		{"empty", "", ForwardPort{}, false},
		{"no key value pairs", "garbage", ForwardPort{}, false},
		{"defaults protocol", "port=8080:toport=80", ForwardPort{Port: "8080", Proto: "tcp", ToPort: "80"}, true},
		{"all fields", " port=8080:proto=udp:toport=90:toaddr=10.0.0.5 ", ForwardPort{Port: "8080", Proto: "udp", ToPort: "90", ToAddr: "10.0.0.5"}, true},
		{"missing destination port", "port=8080:proto=udp", ForwardPort{}, false},
		{"missing source port", "proto=tcp:toport=80", ForwardPort{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseForwardPortSpec(tc.in)
			if ok != tc.ok {
				t.Fatalf("parseForwardPortSpec(%q) ok = %v, want %v", tc.in, ok, tc.ok)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("parseForwardPortSpec(%q) = %+v, want %+v", tc.in, got, tc.want)
			}
		})
	}
}

func TestExtractForwardPortsAndMasquerade(t *testing.T) {
	raw := strings.Join([]string{
		"public (active)",
		"  forward-ports: port=8080:proto=tcp:toport=80",
		"",
		"    port=9090:proto=udp:toport=90:toaddr=10.0.0.5",
		"    interfaces: eth0",
		"  masquerade: yes",
		"  forward-ports: port=7070:proto=tcp:toport=70",
		"  masquerade: no",
		"  forward-ports:",
	}, "\n")

	ports, masquerade := extractForwardPortsAndMasquerade(raw)
	want := []ForwardPort{
		{Port: "8080", Proto: "tcp", ToPort: "80"},
		{Port: "9090", Proto: "udp", ToPort: "90", ToAddr: "10.0.0.5"},
		{Port: "7070", Proto: "tcp", ToPort: "70"},
	}
	if !reflect.DeepEqual(ports, want) {
		t.Errorf("forward ports = %+v, want %+v", ports, want)
	}
	if masquerade {
		t.Errorf("masquerade = true, want false from the last masquerade line")
	}

	if _, m := extractForwardPortsAndMasquerade("  masquerade: true\n"); !m {
		t.Errorf("expected masquerade=true for 'masquerade: true'")
	}
}

func TestNormalizeActionName(t *testing.T) {
	cases := map[string]string{
		"allow_port":        "allow_port",
		"port":              "allow_port",
		" Port ":            "allow_port",
		"allow_service":     "allow_service",
		"service":           "allow_service",
		"forward_port":      "forward_port",
		"forward-port":      "forward_port",
		"port_forward":      "forward_port",
		"masquerade":        "masquerade",
		"toggle_masquerade": "masquerade",
		"  UNKNOWN  ":       "unknown",
	}
	for in, want := range cases {
		if got := normalizeActionName(in); got != want {
			t.Errorf("normalizeActionName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResolveMasqueradeEnabled(t *testing.T) {
	cases := []struct {
		name    string
		opts    map[string]any
		want    bool
		wantErr bool
	}{
		{"empty options", map[string]any{}, true, false},
		{"bool true", map[string]any{"enabled": true}, true, false},
		{"bool false", map[string]any{"enabled": false}, false, false},
		{"string enabled", map[string]any{"enabled": "ENABLED"}, true, false},
		{"string disabled", map[string]any{"enabled": " disabled "}, false, false},
		{"invalid string", map[string]any{"enabled": "maybe"}, false, true},
		{"invalid type", map[string]any{"enabled": 42}, false, true},
		{"nil enabled falls through to state", map[string]any{"enabled": nil, "state": "enabled"}, true, false},
		{"state present", map[string]any{"state": "present"}, true, false},
		{"state absent", map[string]any{"state": "absent"}, false, false},
		{"invalid state", map[string]any{"state": "half"}, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveMasqueradeEnabled(tc.opts)
			if (err != nil) != tc.wantErr {
				t.Fatalf("resolveMasqueradeEnabled(%+v) error = %v, wantErr %v", tc.opts, err, tc.wantErr)
			}
			if err == nil && got != tc.want {
				t.Errorf("resolveMasqueradeEnabled(%+v) = %v, want %v", tc.opts, got, tc.want)
			}
		})
	}
}

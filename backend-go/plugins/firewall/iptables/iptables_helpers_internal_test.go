package iptables

import (
	"strings"
	"testing"
)

func TestNormalizePortSpec(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "single port", raw: "443", want: "443"},
		{name: "strips protocol suffix", raw: "443/tcp", want: "443"},
		{name: "colon range", raw: "8000:8080", want: "8000:8080"},
		{name: "dash range", raw: "8000-8080", want: "8000:8080"},
		{name: "empty", raw: "  ", wantErr: true},
		{name: "too many range parts", raw: "1-2-3", wantErr: true},
		{name: "reversed range", raw: "90:80", wantErr: true},
		{name: "range out of bounds", raw: "0:80", wantErr: true},
		{name: "non numeric range", raw: "a:b", wantErr: true},
		{name: "non numeric port", raw: "abc", wantErr: true},
		{name: "port out of bounds", raw: "70000", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := normalizePortSpec(tt.raw)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("normalizePortSpec(%q) = %q, want error", tt.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("normalizePortSpec(%q): %v", tt.raw, err)
			}
			if got != tt.want {
				t.Errorf("normalizePortSpec(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

func TestResolveMasqueradeEnabled(t *testing.T) {
	tests := []struct {
		name    string
		opts    map[string]any
		want    bool
		wantErr bool
	}{
		{name: "bool true", opts: map[string]any{"enabled": true}, want: true},
		{name: "bool false", opts: map[string]any{"enabled": false}, want: false},
		{name: "string enabled", opts: map[string]any{"enabled": "enabled"}, want: true},
		{name: "string disabled", opts: map[string]any{"enabled": "disabled"}, want: false},
		{name: "invalid string", opts: map[string]any{"enabled": "maybe"}, wantErr: true},
		{name: "nil enabled uses default", opts: map[string]any{"enabled": nil}, want: true},
		{name: "state enabled", opts: map[string]any{"state": "enabled"}, want: true},
		{name: "state present", opts: map[string]any{"state": "present"}, want: true},
		{name: "state disabled", opts: map[string]any{"state": "disabled"}, want: false},
		{name: "state absent", opts: map[string]any{"state": "absent"}, want: false},
		{name: "invalid state", opts: map[string]any{"state": "sideways"}, wantErr: true},
		{name: "blank state uses default", opts: map[string]any{"state": "  "}, want: true},
		{name: "no options", opts: nil, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveMasqueradeEnabled(tt.opts)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("resolveMasqueradeEnabled(%v) = %v, want error", tt.opts, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveMasqueradeEnabled(%v): %v", tt.opts, err)
			}
			if got != tt.want {
				t.Errorf("resolveMasqueradeEnabled(%v) = %v, want %v", tt.opts, got, tt.want)
			}
		})
	}
}

func TestParseNATForwardOptions(t *testing.T) {
	tests := []struct {
		name    string
		opts    map[string]any
		want    natForwardSpec
		wantErr string
	}{
		{
			name: "valid with address",
			opts: map[string]any{"port": "8080", "proto": "UDP", "toport": "53", "toaddr": " 10.0.0.5 "},
			want: natForwardSpec{Port: "8080", Proto: "udp", ToPort: "53", ToAddr: "10.0.0.5"},
		},
		{
			name: "valid without address",
			opts: map[string]any{"port": "8080", "toport": "80"},
			want: natForwardSpec{Port: "8080", Proto: "tcp", ToPort: "80"},
		},
		{
			name:    "invalid external port",
			opts:    map[string]any{"port": "not-a-port", "toport": "80"},
			wantErr: "invalid port",
		},
		{
			name:    "external port range",
			opts:    map[string]any{"port": "8000:8080", "toport": "80"},
			wantErr: "port ranges are not supported",
		},
		{
			name:    "invalid protocol",
			opts:    map[string]any{"port": "8080", "proto": "icmp", "toport": "80"},
			wantErr: "invalid protocol",
		},
		{
			name:    "invalid internal port",
			opts:    map[string]any{"port": "8080", "toport": "nope"},
			wantErr: "internal destination port",
		},
		{
			name:    "internal port range",
			opts:    map[string]any{"port": "8080", "toport": "80:90"},
			wantErr: "port ranges are not supported",
		},
		{
			name:    "invalid destination address",
			opts:    map[string]any{"port": "8080", "toport": "80", "toaddr": "not-an-ip"},
			wantErr: "invalid destination address",
		},
		{
			name: "disabled state",
			opts: map[string]any{"port": "8080", "toport": "80", "state": "disabled"},
			want: natForwardSpec{Port: "8080", Proto: "tcp", ToPort: "80", Absent: true},
		},
		{
			name: "enabled false",
			opts: map[string]any{"port": "8080", "toport": "80", "enabled": false},
			want: natForwardSpec{Port: "8080", Proto: "tcp", ToPort: "80", Absent: true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseNATForwardOptions(tt.opts)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("parseNATForwardOptions(%v) error = %v, want substring %q", tt.opts, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseNATForwardOptions(%v): %v", tt.opts, err)
			}
			if got != tt.want {
				t.Errorf("parseNATForwardOptions(%v) = %+v, want %+v", tt.opts, got, tt.want)
			}
		})
	}
}

func TestDefaultsAndRequirements(t *testing.T) {
	if got := defaultIptablesChain(); got != "INPUT" {
		t.Errorf("defaultIptablesChain() = %q, want INPUT", got)
	}
	if got := defaultIptablesProtocol(); got != "tcp" {
		t.Errorf("defaultIptablesProtocol() = %q, want tcp", got)
	}

	req := New().Requirements()
	for _, manager := range []string{"dnf", "apt", "apk"} {
		pkgs := req.HostPackages[manager]
		if len(pkgs) != 1 || pkgs[0] != "iptables" {
			t.Errorf("HostPackages[%q] = %v, want [iptables]", manager, pkgs)
		}
	}
	if len(req.ControllerCollections) != 0 {
		t.Errorf("ControllerCollections = %v, want none", req.ControllerCollections)
	}
}

package nftables

import (
	"path/filepath"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestResolveMasqueradeEnabled(t *testing.T) {
	tests := []struct {
		name    string
		opts    map[string]any
		want    bool
		wantErr bool
	}{
		{"defaults to enabled", nil, true, false},
		{"bool true", map[string]any{"enabled": true}, true, false},
		{"bool false", map[string]any{"enabled": false}, false, false},
		{"string enabled", map[string]any{"enabled": "enabled"}, true, false},
		{"string yes case-insensitive", map[string]any{"enabled": " YES "}, true, false},
		{"string on", map[string]any{"enabled": "on"}, true, false},
		{"string 1", map[string]any{"enabled": "1"}, true, false},
		{"string true", map[string]any{"enabled": "true"}, true, false},
		{"string disabled", map[string]any{"enabled": "disabled"}, false, false},
		{"string off", map[string]any{"enabled": "off"}, false, false},
		{"string no", map[string]any{"enabled": "no"}, false, false},
		{"string 0", map[string]any{"enabled": "0"}, false, false},
		{"string false", map[string]any{"enabled": "false"}, false, false},
		{"invalid string", map[string]any{"enabled": "maybe"}, false, true},
		{"invalid type", map[string]any{"enabled": 1}, false, true},
		{"nil enabled falls through to state", map[string]any{"enabled": nil, "state": "disabled"}, false, false},
		{"state enabled", map[string]any{"state": "enabled"}, true, false},
		{"state present", map[string]any{"state": "present"}, true, false},
		{"state absent", map[string]any{"state": "absent"}, false, false},
		{"state invalid", map[string]any{"state": "bogus"}, false, true},
		{"blank state ignored", map[string]any{"state": "   "}, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveMasqueradeEnabled(tt.opts)
			if (err != nil) != tt.wantErr {
				t.Fatalf("resolveMasqueradeEnabled(%v) error = %v, wantErr %v", tt.opts, err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("resolveMasqueradeEnabled(%v) = %v, want %v", tt.opts, got, tt.want)
			}
		})
	}
}

func TestParseNATForwardOptions(t *testing.T) {
	tests := []struct {
		name    string
		opts    map[string]any
		want    natForwardSpec
		wantErr bool
	}{
		{
			name: "full spec",
			opts: map[string]any{"port": "8080", "proto": "UDP", "toport": "80", "toaddr": " 10.0.0.5 "},
			want: natForwardSpec{Port: "8080", Proto: "udp", ToPort: "80", ToAddr: "10.0.0.5"},
		},
		{
			name: "defaults to tcp and same host",
			opts: map[string]any{"port": "8080", "toport": "80"},
			want: natForwardSpec{Port: "8080", Proto: "tcp", ToPort: "80"},
		},
		{
			name: "disabled state marks absent",
			opts: map[string]any{"port": "8080", "toport": "80", "state": "disabled"},
			want: natForwardSpec{Port: "8080", Proto: "tcp", ToPort: "80", Absent: true},
		},
		{
			name: "enabled false marks absent",
			opts: map[string]any{"port": "8080", "toport": "80", "enabled": false},
			want: natForwardSpec{Port: "8080", Proto: "tcp", ToPort: "80", Absent: true},
		},
		{name: "invalid external port", opts: map[string]any{"port": "not-a-port", "toport": "80"}, wantErr: true},
		{name: "external port range", opts: map[string]any{"port": "8000-8080", "toport": "80"}, wantErr: true},
		{name: "invalid protocol", opts: map[string]any{"port": "8080", "proto": "sctp", "toport": "80"}, wantErr: true},
		{name: "missing internal port", opts: map[string]any{"port": "8080"}, wantErr: true},
		{name: "internal port range", opts: map[string]any{"port": "8080", "toport": "80-90"}, wantErr: true},
		{name: "invalid destination address", opts: map[string]any{"port": "8080", "toport": "80", "toaddr": "not-an-ip"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseNATForwardOptions(tt.opts)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseNATForwardOptions(%v) error = %v, wantErr %v", tt.opts, err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if got != tt.want {
				t.Fatalf("parseNATForwardOptions(%v) = %+v, want %+v", tt.opts, got, tt.want)
			}
		})
	}
}

func TestResolveNftTable(t *testing.T) {
	tests := []struct {
		name    string
		opts    map[string]any
		want    string
		wantErr bool
	}{
		{name: "default", opts: nil, want: "inet filter"},
		{name: "explicit trimmed", opts: map[string]any{"table": "  inet nat  "}, want: "inet nat"},
		{name: "single field rejected", opts: map[string]any{"table": "filter"}, wantErr: true},
		{name: "unsafe characters rejected", opts: map[string]any{"table": "inet filter; reboot"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveNftTable(tt.opts)
			if (err != nil) != tt.wantErr {
				t.Fatalf("resolveNftTable(%v) error = %v, wantErr %v", tt.opts, err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("resolveNftTable(%v) = %q, want %q", tt.opts, got, tt.want)
			}
		})
	}
}

func TestValidateNftPort(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{name: "single", in: "80", want: "80"},
		{name: "trimmed", in: " 443 ", want: "443"},
		{name: "strips protocol suffix", in: "8080/tcp", want: "8080"},
		{name: "range", in: "8000-8080", want: "8000-8080"},
		{name: "range with spaces", in: " 80 - 90 ", want: "80-90"},
		{name: "empty", in: "", wantErr: true},
		{name: "zero", in: "0", wantErr: true},
		{name: "too large", in: "65536", wantErr: true},
		{name: "not numeric", in: "http", wantErr: true},
		{name: "reversed range", in: "90-80", wantErr: true},
		{name: "equal range bounds", in: "80-80", wantErr: true},
		{name: "range start zero", in: "0-80", wantErr: true},
		{name: "range end too large", in: "80-70000", wantErr: true},
		{name: "range with too many parts", in: "80-90-100", wantErr: true},
		{name: "range with non numeric bound", in: "80-abc", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := validateNftPort(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateNftPort(%q) error = %v, wantErr %v", tt.in, err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("validateNftPort(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestNormalizeNFTAction(t *testing.T) {
	tests := map[string]string{
		"port":              "allow_port",
		"ALLOW_PORT":        "allow_port",
		"deny_port":         "deny_port",
		"forward-port":      "forward_port",
		"port_forward":      "forward_port",
		"toggle_masquerade": "masquerade",
		" Masquerade ":      "masquerade",
		"custom_action":     "custom_action",
	}
	for in, want := range tests {
		if got := normalizeNFTAction(in); got != want {
			t.Errorf("normalizeNFTAction(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDefaultNftDenyVerdict(t *testing.T) {
	if got := defaultNftDenyVerdict(); got != "drop" {
		t.Fatalf("defaultNftDenyVerdict() without store = %q, want drop", got)
	}

	store, err := plugin.NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore failed: %v", err)
	}
	defer store.Close()

	prev := plugin.GlobalSettingsStore()
	plugin.SetGlobalSettingsStore(store)
	t.Cleanup(func() { plugin.SetGlobalSettingsStore(prev) })

	if err := store.Save(SettingsPageID, map[string]any{"defaultDenyVerdict": "reject"}); err != nil {
		t.Fatalf("save reject verdict failed: %v", err)
	}
	if got := defaultNftDenyVerdict(); got != "reject" {
		t.Fatalf("defaultNftDenyVerdict() with reject setting = %q, want reject", got)
	}

	if err := store.Save(SettingsPageID, map[string]any{"defaultDenyVerdict": "bogus"}); err != nil {
		t.Fatalf("save bogus verdict failed: %v", err)
	}
	if got := defaultNftDenyVerdict(); got != "drop" {
		t.Fatalf("defaultNftDenyVerdict() with unknown setting = %q, want drop", got)
	}
}

package plugin

import "testing"

func TestConnectionPluginIDForRoute(t *testing.T) {
	tests := []struct {
		route string
		want  string
	}{
		{route: "", want: "connection/local"},
		{route: "127.0.0.1", want: "connection/local"},
		{route: "localhost", want: "connection/local"},
		{route: "::1", want: "connection/local"},
		{route: "node.ts.net", want: "connection/tailscale"},
		{route: "100.101.102.103", want: "connection/tailscale"},
		{route: "10.0.0.5", want: "connection/ssh"},
		{route: "  node.ts.net  ", want: "connection/tailscale"},
	}
	for _, tt := range tests {
		t.Run(tt.route, func(t *testing.T) {
			if got := connectionPluginIDForRoute(tt.route); got != tt.want {
				t.Errorf("connectionPluginIDForRoute(%q) = %q, want %q", tt.route, got, tt.want)
			}
		})
	}
}

func TestConnectionPluginID(t *testing.T) {
	tests := []struct {
		name  string
		facts HostFacts
		want  string
	}{
		{
			name:  "route decides when no override",
			facts: HostFacts{HostRoute: "node.ts.net"},
			want:  "connection/tailscale",
		},
		{
			name:  "active connection overrides tailscale route",
			facts: HostFacts{HostRoute: "node.ts.net", ActiveConnection: "connection/ssh"},
			want:  "connection/ssh",
		},
		{
			name:  "active connection overrides ssh route",
			facts: HostFacts{HostRoute: "10.0.0.5", ActiveConnection: "connection/local"},
			want:  "connection/local",
		},
		{
			name:  "empty route is local",
			facts: HostFacts{},
			want:  "connection/local",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := connectionPluginID(tt.facts); got != tt.want {
				t.Errorf("connectionPluginID(%+v) = %q, want %q", tt.facts, got, tt.want)
			}
		})
	}
}

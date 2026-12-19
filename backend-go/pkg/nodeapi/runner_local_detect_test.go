package nodeapi

import "testing"

// TestIsLocalNodeRouteFallbacks covers the address fallback ladder and the
// shortName/name localhost checks in IsLocalNode.
func TestIsLocalNodeRouteFallbacks(t *testing.T) {
	auth := NewObject()
	auth.SetString("authMethod", "local-socket")
	if !IsLocalNode(auth) {
		t.Error("a local authMethod must mark the node local")
	}

	// With no ip, the tailscaleIp is used as the route: a CGNAT address is
	// remote, not local.
	tsIP := NewObject()
	tsIP.SetString("tailscaleIp", "100.64.0.9")
	if IsLocalNode(tsIP) {
		t.Error("a tailnet tailscaleIp must not be treated as local")
	}

	// With neither ip nor tailscaleIp, the tailscaleHost is the route.
	tsHost := NewObject()
	tsHost.SetString("tailscaleHost", "peer.leo-banjo.ts.net")
	if IsLocalNode(tsHost) {
		t.Error("a MagicDNS tailscaleHost must not be treated as local")
	}

	// shortName/name are only consulted after the address route says remote.
	short := NewObject()
	short.SetString("ip", "10.0.0.5")
	short.SetString("shortName", "localhost")
	if !IsLocalNode(short) {
		t.Error("shortName localhost must be local")
	}

	name := NewObject()
	name.SetString("ip", "10.0.0.5")
	name.SetString("name", "localhost")
	if !IsLocalNode(name) {
		t.Error("name localhost must be local")
	}
}

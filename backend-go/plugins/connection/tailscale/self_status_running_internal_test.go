package tailscale

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/types/key"
)

// runningLocalAPI is the LocalAPI of a node that is fully up: the notify
// stream reaches Running and the status carries a Tailscale IP, so the real
// tsnet.Up returns successfully without starting a backend.
func runningLocalAPI() *fakeLocalAPI {
	expiry := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	state := ipn.Running
	return &fakeLocalAPI{
		status: &ipnstate.Status{
			BackendState: "Running",
			TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.1")},
			Health:       []string{"Some peers are advertising routes but --accept-routes is false"},
			Self: &ipnstate.PeerStatus{
				ID:           "self-node",
				HostName:     "atc",
				DNSName:      "atc-1.tailnet.ts.net.",
				Online:       true,
				TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.1"), netip.MustParseAddr("fd7a:115c::1")},
				KeyExpiry:    &expiry,
			},
			Peer: map[key.NodePublic]*ipnstate.PeerStatus{{}: fakePeerStatus("peer-one")},
		},
		watch: []*ipn.Notify{{State: &state}},
	}
}

// TestSelfStatusReportsRunningNode covers the successful branch of SelfStatus:
// tsnet.Up returns a Running status, the identity is copied from the status and
// then enriched from the LocalAPI.
func TestSelfStatusReportsRunningNode(t *testing.T) {
	p := fakeTsnetPlugin(t, runningLocalAPI())

	// SelfStatus would otherwise spawn the real 30s watchdog against this
	// plugin for the rest of the test binary's life. Consuming the once keeps
	// the test hermetic while still executing the guarded call itself.
	watchdogOnce.Do(func() {})

	st := p.SelfStatus(context.Background())
	if st.Error != "" {
		t.Fatalf("SelfStatus error = %q", st.Error)
	}
	if st.Mode != "tsnet" {
		t.Fatalf("Mode = %q, want tsnet", st.Mode)
	}
	if !st.Configured || !st.Connected || !st.Online {
		t.Fatalf("status = %+v, want a configured, connected, online node", st)
	}
	if st.BackendState != "Running" {
		t.Fatalf("BackendState = %q", st.BackendState)
	}
	if st.Hostname != "atc-1" || st.RequestedHostname != "atc" {
		t.Fatalf("hostname = %q requested = %q", st.Hostname, st.RequestedHostname)
	}
	if st.NodeID != "self-node" || st.DNSName != "atc-1.tailnet.ts.net." {
		t.Fatalf("identity = node %q dns %q", st.NodeID, st.DNSName)
	}
	if len(st.TailscaleIPs) != 2 || st.TailscaleIPs[0] != "100.64.0.1" || st.TailscaleIPs[1] != "fd7a:115c::1" {
		t.Fatalf("TailscaleIPs = %v", st.TailscaleIPs)
	}
	if st.PeerCount != 1 {
		t.Fatalf("PeerCount = %d", st.PeerCount)
	}
	if len(st.Health) != 1 {
		t.Fatalf("Health = %v", st.Health)
	}
	if st.KeyExpiry != "2027-01-02T03:04:05Z" {
		t.Fatalf("KeyExpiry = %q", st.KeyExpiry)
	}
	if st.LastUpAt == "" {
		t.Fatal("LastUpAt empty while connected")
	}
}

package tailscale

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"tailscale.com/ipn/ipnstate"
	"tailscale.com/types/key"
)

func TestTsnetPeersMapsNetmapPeers(t *testing.T) {
	p := fakeTsnetPlugin(t, &fakeLocalAPI{status: fakeStatus()})

	peers, err := p.TsnetPeers(context.Background())
	if err != nil {
		t.Fatalf("TsnetPeers: %v", err)
	}
	if len(peers) != 1 {
		t.Fatalf("peers = %d, want 1", len(peers))
	}
	peer := peers[0]
	if peer.HostName != "peer-one" || peer.DNSName != "peer-one.tailnet.ts.net" {
		t.Fatalf("peer identity = %+v", peer)
	}
	if peer.ID != "node-peer-one" || peer.OS != "linux" || !peer.Online || !peer.Active {
		t.Fatalf("peer state = %+v", peer)
	}
	if len(peer.TailscaleIPs) != 2 || peer.TailscaleIPs[0] != "100.64.0.9" {
		t.Fatalf("peer IPs = %v", peer.TailscaleIPs)
	}
	if len(peer.Addrs) != 1 || len(peer.Tags) != 1 || peer.Tags[0] != "tag:server" {
		t.Fatalf("peer addrs/tags = %v/%v", peer.Addrs, peer.Tags)
	}
}

func TestTsnetPeersHandlesSparsePeer(t *testing.T) {
	// A peer without ID, IPs or tags must not be copied as empty values.
	p := fakeTsnetPlugin(t, &fakeLocalAPI{status: &ipnstate.Status{
		Peer: map[key.NodePublic]*ipnstate.PeerStatus{{}: {HostName: "bare", DNSName: "bare.tailnet.ts.net."}},
	}})

	peers, err := p.TsnetPeers(context.Background())
	if err != nil {
		t.Fatalf("TsnetPeers: %v", err)
	}
	if len(peers) != 1 {
		t.Fatalf("peers = %d", len(peers))
	}
	if peers[0].ID != "" || peers[0].TailscaleIPs != nil || peers[0].Tags != nil {
		t.Fatalf("sparse peer = %+v", peers[0])
	}
}

func TestTsnetPeersReportsLocalAPIStatusFailure(t *testing.T) {
	p := fakeTsnetPlugin(t, &fakeLocalAPI{statusErr: http.StatusInternalServerError})

	if _, err := p.TsnetPeers(context.Background()); err == nil {
		t.Fatal("TsnetPeers succeeded although the LocalAPI status call failed")
	}
}

func TestTsnetPingResolvesIPPeer(t *testing.T) {
	api := &fakeLocalAPI{ping: &ipnstate.PingResult{
		Endpoint:       "192.0.2.10:41641",
		LatencySeconds: 0.012,
	}}
	p := fakeTsnetPlugin(t, api)

	out, direct, rtt, err := p.TsnetPing(context.Background(), "100.64.0.9")
	if err != nil {
		t.Fatalf("TsnetPing: %v", err)
	}
	if !direct {
		t.Fatal("a non-DERP endpoint must report a direct path")
	}
	if rtt == nil || *rtt != "12.0ms" {
		t.Fatalf("rtt = %v", rtt)
	}
	if !strings.Contains(out, "via 192.0.2.10:41641") {
		t.Fatalf("output = %q", out)
	}
}

func TestTsnetPingReportsDERPAndNoLatency(t *testing.T) {
	p := fakeTsnetPlugin(t, &fakeLocalAPI{ping: &ipnstate.PingResult{Endpoint: "DERP(nyc)"}})

	_, direct, rtt, err := p.TsnetPing(context.Background(), "100.64.0.9")
	if err != nil {
		t.Fatalf("TsnetPing: %v", err)
	}
	if direct {
		t.Fatal("a DERP endpoint must not report a direct path")
	}
	if rtt != nil {
		t.Fatalf("rtt = %v, want nil for a zero latency", rtt)
	}
}

func TestTsnetPingSurfacesPingError(t *testing.T) {
	p := fakeTsnetPlugin(t, &fakeLocalAPI{ping: &ipnstate.PingResult{Endpoint: "192.0.2.10:41641", Err: "no response"}})

	out, _, _, err := p.TsnetPing(context.Background(), "100.64.0.9")
	if err == nil || !strings.Contains(err.Error(), "no response") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(out, "via") {
		t.Fatalf("output = %q", out)
	}

	p = fakeTsnetPlugin(t, &fakeLocalAPI{pingErr: http.StatusBadGateway})
	if _, _, _, err := p.TsnetPing(context.Background(), "100.64.0.9"); err == nil {
		t.Fatal("TsnetPing succeeded although the ping endpoint failed")
	}
}

func TestTsnetPingMatchesPeerByName(t *testing.T) {
	p := fakeTsnetPlugin(t, &fakeLocalAPI{status: fakeStatus()})

	out, direct, rtt, err := p.TsnetPing(context.Background(), "peer-one")
	if err != nil {
		t.Fatalf("TsnetPing: %v", err)
	}
	if direct || rtt != nil {
		t.Fatalf("peer summary must not claim a path: direct=%v rtt=%v", direct, rtt)
	}
	if !strings.Contains(out, "peer-one online") || !strings.Contains(out, "100.64.0.9") {
		t.Fatalf("output = %q", out)
	}

	// A peer that is offline is reported by name.
	offline := fakeStatus()
	for _, peer := range offline.Peer {
		peer.Online = false
	}
	p = fakeTsnetPlugin(t, &fakeLocalAPI{status: offline})
	if _, _, _, err := p.TsnetPing(context.Background(), "peer-one.tailnet.ts.net"); err == nil {
		t.Fatal("TsnetPing succeeded for an offline peer")
	}
}

func TestTsnetPingUnknownPeer(t *testing.T) {
	p := fakeTsnetPlugin(t, &fakeLocalAPI{status: fakeStatus()})
	if _, _, _, err := p.TsnetPing(context.Background(), "ghost"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("err = %v", err)
	}
}

func TestTsnetPingStatusFailure(t *testing.T) {
	p := fakeTsnetPlugin(t, &fakeLocalAPI{statusErr: http.StatusInternalServerError})
	if _, _, _, err := p.TsnetPing(context.Background(), "peer-one"); err == nil {
		t.Fatal("TsnetPing succeeded although the status endpoint failed")
	}
}

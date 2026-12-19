package wireguard

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

// fakeRunner returns canned output for commands matching a substring key and
// records every command it was asked to run.
type fakeRunner struct {
	responses map[string]string
	errs      map[string]error
	calls     []string
}

func (f *fakeRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	f.calls = append(f.calls, cmd)
	bestKey := ""
	for k := range f.responses {
		if strings.Contains(cmd, k) && len(k) > len(bestKey) {
			bestKey = k
		}
	}
	for k, err := range f.errs {
		if strings.Contains(cmd, k) {
			return "", err
		}
	}
	if bestKey == "" {
		return "", nil
	}
	return f.responses[bestKey], nil
}

const (
	fixturePrivateKey = "yAnz5TF+lXXJte14tji3zlMNq+hd2rYUIgJBgB3fBmk="
	fixturePreshared  = "gN65BkIKy1eCE9pP1wdc8ROUtkHLF2PfAqYdyYBz6EA="
	fixturePublicKey  = "xTIBA5rboUvnH4htodjb6e697QjLERt1NAB4mZqp8Dg="
	fixturePeerKey    = "TrMvSoP4jYQlY6RIzBgbssQqY3vxI2Pi+y71lOWWXX0="
	fixtureSecondKey  = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	fixtureDump       = "wg0\t" + fixturePrivateKey + "\t" + fixturePublicKey + "\t51820\toff\n" +
		"wg0\t" + fixturePeerKey + "\t" + fixturePreshared + "\t192.95.5.67:1234\t10.192.122.3/32,10.192.124.1/24\t1700000000\t1024\t2048\t25\n" +
		"wg0\t" + fixtureSecondKey + "\t(none)\t(none)\tfd00::2/128\t0\t0\t0\toff\n" +
		"wg1\t(none)\t(none)\t0\toff\n"
)

func TestPluginMetaAndCompatibility(t *testing.T) {
	p := New()
	meta := p.Meta()
	if meta.ID != "network/wireguard" || meta.Kind != plugin.KindNetwork || meta.Name != "wireguard" {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if !p.Compatible(plugin.HostFacts{OSFamily: "linux"}) {
		t.Error("expected Linux to be compatible")
	}
	if p.Compatible(plugin.HostFacts{OSFamily: "windows"}) || p.Compatible(plugin.HostFacts{OSFamily: "router_switch"}) {
		t.Error("expected windows and router_switch to be incompatible")
	}
	req := p.Requirements()
	if len(req.HostPackages["dnf"]) == 0 || req.HostPackages["dnf"][0] != "wireguard-tools" {
		t.Errorf("unexpected requirements: %+v", req)
	}
}

func TestProbe(t *testing.T) {
	p := New()
	ctx := context.Background()

	if det, err := p.Probe(ctx, nil, plugin.HostFacts{}); err != nil || det.Detected || det.Status != "OFFLINE" {
		t.Fatalf("nil runner: %+v (err=%v)", det, err)
	}

	missing := &fakeRunner{responses: map[string]string{"command -v wg": ""}}
	if det, err := p.Probe(ctx, missing, plugin.HostFacts{}); err != nil || det.Detected || det.Status != "UNAVAILABLE" {
		t.Fatalf("wg missing: %+v (err=%v)", det, err)
	}

	present := &fakeRunner{responses: map[string]string{
		"command -v wg":      "/usr/bin/wg\n",
		"wg show interfaces": "wg0 wg1\n",
	}}
	det, err := p.Probe(ctx, present, plugin.HostFacts{})
	if err != nil || !det.Detected || det.Status != "2 interface(s)" {
		t.Fatalf("wg present: %+v (err=%v)", det, err)
	}

	broken := &fakeRunner{
		responses: map[string]string{"command -v wg": "/usr/bin/wg\n"},
		errs:      map[string]error{"wg show interfaces": errors.New("permission denied")},
	}
	if det, err := p.Probe(ctx, broken, plugin.HostFacts{}); err != nil || det.Detected || det.Status != "UNAVAILABLE" {
		t.Fatalf("broken wg: %+v (err=%v)", det, err)
	}
}

func TestParseWgDump(t *testing.T) {
	ifaces, err := ParseWgDump(fixtureDump)
	if err != nil {
		t.Fatalf("ParseWgDump: %v", err)
	}
	if len(ifaces) != 2 {
		t.Fatalf("interfaces = %d, want 2", len(ifaces))
	}

	wg0 := ifaces[0]
	if wg0.Name != "wg0" || wg0.PublicKey != fixturePublicKey || wg0.ListenPort != 51820 || wg0.Fwmark != "" {
		t.Errorf("wg0 = %+v", wg0)
	}
	if wg0.PeerCount != 2 || len(wg0.Peers) != 2 {
		t.Fatalf("wg0 peers = %d, want 2", len(wg0.Peers))
	}

	peer := wg0.Peers[0]
	if peer.PublicKey != fixturePeerKey || peer.Endpoint != "192.95.5.67:1234" {
		t.Errorf("peer = %+v", peer)
	}
	if peer.LatestHandshake != 1700000000 || !strings.HasPrefix(peer.LatestHandshakeAt, "2023-11-") {
		t.Errorf("handshake = %d %q", peer.LatestHandshake, peer.LatestHandshakeAt)
	}
	if peer.RxBytes != 1024 || peer.TxBytes != 2048 || peer.PersistentKeepalive != 25 {
		t.Errorf("counters = %+v", peer)
	}
	if !peer.HasPresharedKey {
		t.Error("expected HasPresharedKey for a peer with a preshared key")
	}
	if len(peer.AllowedIPs) != 2 || peer.AllowedIPs[1] != "10.192.124.1/24" {
		t.Errorf("allowed ips = %v", peer.AllowedIPs)
	}

	second := wg0.Peers[1]
	if second.Endpoint != "" || second.HasPresharedKey || second.LatestHandshake != 0 || second.LatestHandshakeAt != "" {
		t.Errorf("second peer = %+v", second)
	}
	if len(second.AllowedIPs) != 1 || second.AllowedIPs[0] != "fd00::2/128" {
		t.Errorf("second peer allowed ips = %v", second.AllowedIPs)
	}

	if wg1 := ifaces[1]; wg1.Name != "wg1" || wg1.ListenPort != 0 || len(wg1.Peers) != 0 || wg1.PeerCount != 0 {
		t.Errorf("wg1 = %+v", wg1)
	}
}

func TestParseWgDumpNeverSurfacesSecretKeys(t *testing.T) {
	ifaces, err := ParseWgDump(fixtureDump)
	if err != nil {
		t.Fatalf("ParseWgDump: %v", err)
	}
	blob, err := json.Marshal(ifaces)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, secret := range []string{fixturePrivateKey, fixturePreshared} {
		if strings.Contains(string(blob), secret) {
			t.Fatalf("parsed payload leaked secret key material %q", secret)
		}
	}
}

func TestParseWgDumpErrors(t *testing.T) {
	cases := map[string]string{
		"wrong field count":     "wg0\ttoo\tfew\n",
		"peer before interface": "wg0\t" + fixturePeerKey + "\t(none)\t(none)\t10.0.0.1/32\t0\t0\t0\toff\n",
		"duplicate interface":   "wg0\t(none)\t(none)\t0\toff\nwg0\t(none)\t(none)\t0\toff\n",
		"bad listen port":       "wg0\t(none)\t(none)\tnope\toff\n",
		"bad handshake":         "wg0\t(none)\t(none)\t0\toff\nwg0\t" + fixturePeerKey + "\t(none)\t(none)\t10.0.0.1/32\tNaN\t0\t0\toff\n",
		"bad transfer":          "wg0\t(none)\t(none)\t0\toff\nwg0\t" + fixturePeerKey + "\t(none)\t(none)\t10.0.0.1/32\t0\t-1\t0\toff\n",
		"bad keepalive":         "wg0\t(none)\t(none)\t0\toff\nwg0\t" + fixturePeerKey + "\t(none)\t(none)\t10.0.0.1/32\t0\t0\t0\tnope\n",
	}
	for name, raw := range cases {
		if _, err := ParseWgDump(raw); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestAnnotateHandshakes(t *testing.T) {
	now := time.Unix(1_700_010_000, 0)
	ifaces := []InterfaceInfo{
		{Name: "wg0", Peers: []PeerInfo{
			{PublicKey: "stale", LatestHandshake: 1_700_000_000}, // 10000s old
			{PublicKey: "fresh", LatestHandshake: 1_700_009_990}, // 10s old
			{PublicKey: "never"},
		}},
	}
	AnnotateHandshakes(ifaces, now, 2*time.Hour)

	peers := ifaces[0].Peers
	if !peers[0].HandshakeStale || peers[0].HandshakeAgeSeconds != 10000 {
		t.Errorf("stale peer = %+v", peers[0])
	}
	if peers[1].HandshakeStale || peers[1].HandshakeAgeSeconds != 10 {
		t.Errorf("fresh peer = %+v", peers[1])
	}
	if peers[2].HandshakeStale || peers[2].HandshakeAgeSeconds != 0 {
		t.Errorf("never peer = %+v", peers[2])
	}

	// Clock skew (handshake in the future) clamps to zero instead of going negative.
	skewed := []InterfaceInfo{{Peers: []PeerInfo{{LatestHandshake: now.Unix() + 500}}}}
	AnnotateHandshakes(skewed, now, time.Hour)
	if skewed[0].Peers[0].HandshakeAgeSeconds != 0 || skewed[0].Peers[0].HandshakeStale {
		t.Errorf("skewed peer = %+v", skewed[0].Peers[0])
	}
}

func TestRead(t *testing.T) {
	p := New()
	ctx := context.Background()

	runner := &fakeRunner{responses: map[string]string{"wg show all dump": fixtureDump}}
	got, err := p.Read(ctx, runner, plugin.HostFacts{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	result, ok := got.(ReadResult)
	if !ok {
		t.Fatalf("Read returned %T, want ReadResult", got)
	}
	if result.InterfaceCount != 2 || result.PeerCount != 2 {
		t.Errorf("counts = %+v", result)
	}
	// The very old handshake must be flagged stale; the never-handshaked peer must not.
	if !result.Interfaces[0].Peers[0].HandshakeStale {
		t.Errorf("expected old handshake to be stale: %+v", result.Interfaces[0].Peers[0])
	}
	if result.Interfaces[0].Peers[1].HandshakeStale {
		t.Errorf("never-handshaked peer must not be stale: %+v", result.Interfaces[0].Peers[1])
	}
}

func TestReadEmptyAndFailurePaths(t *testing.T) {
	p := New()
	ctx := context.Background()

	empty := &fakeRunner{responses: map[string]string{"wg show all dump": "", "wg show interfaces": ""}}
	got, err := p.Read(ctx, empty, plugin.HostFacts{})
	if err != nil {
		t.Fatalf("Read empty: %v", err)
	}
	if res := got.(ReadResult); len(res.Interfaces) != 0 || res.InterfaceCount != 0 {
		t.Errorf("empty read = %+v", res)
	}

	unreadable := &fakeRunner{responses: map[string]string{"wg show all dump": "", "wg show interfaces": "wg0\n"}}
	if _, err := p.Read(ctx, unreadable, plugin.HostFacts{}); err == nil || !strings.Contains(err.Error(), "insufficient privileges") {
		t.Errorf("expected privilege error, got %v", err)
	}

	broken := &fakeRunner{errs: map[string]error{"wg show all dump": errors.New("wg: command not found")}}
	if _, err := p.Read(ctx, broken, plugin.HostFacts{}); err == nil || !strings.Contains(err.Error(), "wg show all dump failed") {
		t.Errorf("expected command failure, got %v", err)
	}

	if _, err := p.Read(ctx, nil, plugin.HostFacts{}); err == nil {
		t.Error("expected error for nil runner")
	}
}

func TestSettingsPage(t *testing.T) {
	p := New()
	cat := p.CategorizedSettingsPage()
	if err := newapi.ValidateCategorizedSettingsPage(cat); err != nil {
		t.Fatalf("ValidateCategorizedSettingsPage: %v", err)
	}
	if cat.ID != "network/wireguard" || cat.Category != "network" || cat.Scope != newapi.SettingsScopeDatacenter {
		t.Errorf("unexpected page: %+v", cat)
	}
	if err := settingsframework.ValidateSchema(p.SettingsPage()); err != nil {
		t.Fatalf("ValidateSchema: %v", err)
	}
	names := map[string]bool{}
	for _, f := range p.SettingsPage().Fields {
		names[f.Name] = true
	}
	for _, want := range []string{"defaultInterface", "defaultPersistentKeepalive", "handshakeStaleMinutes", "persistPeerChanges", "atcPublicKey", "atcEndpoint", "atcAllowedIps"} {
		if !names[want] {
			t.Errorf("settings page is missing field %q", want)
		}
	}
}

func TestContextMenuEntries(t *testing.T) {
	p := New()
	entries := p.ContextMenuEntries(context.Background(), plugin.HostFacts{OSFamily: "linux"})
	if len(entries) != 6 {
		t.Fatalf("entries = %d, want 6", len(entries))
	}
	for _, e := range entries {
		if e.PluginID != "network/wireguard" || e.Target != newapi.TargetNetwork || e.Action == "" {
			t.Errorf("unexpected entry: %+v", e)
		}
	}
	if got := p.ContextMenuEntries(context.Background(), plugin.HostFacts{OSFamily: "windows"}); len(got) != 0 {
		t.Errorf("windows entries = %+v, want none", got)
	}
}

func TestCollectionScheduleAndSchema(t *testing.T) {
	p := New()
	sched := p.CollectionSchedule()
	if sched.Interval <= 0 || sched.TTL <= 0 {
		t.Errorf("schedule = %+v", sched)
	}
	schema := p.CollectionSchema()
	if schema.Version != "v2" || schema.RootKey != "interfaces" {
		t.Errorf("schema = %+v", schema)
	}
}

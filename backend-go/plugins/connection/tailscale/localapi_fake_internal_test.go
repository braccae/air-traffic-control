package tailscale

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"testing"
	"unsafe"

	"tailscale.com/client/local"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
	"tailscale.com/types/key"
	"tailscale.com/types/views"
)

// fakeLocalAPI serves the slice of the tailscaled LocalAPI the plugin reads.
// It answers through an in-memory Transport, so nothing leaves the process.
type fakeLocalAPI struct {
	status *ipnstate.Status
	// statusFn, when set, supersedes status for every status request so a test
	// can change what the node reports while one operation is in flight.
	statusFn  func() *ipnstate.Status
	statusErr int
	ping      *ipnstate.PingResult
	pingErr   int
	// watch is the notify stream served by watch-ipn-bus. When empty the
	// endpoint fails, which is what most tests want: tsnet.Up then errors
	// without ever starting a real backend.
	watch    []*ipn.Notify
	watchErr int
	debugErr int
	// debugHook, when set, observes each debug action before it is answered
	// (successful or not), so a test can react to a specific ladder step.
	debugHook func(action string)
}

func (f *fakeLocalAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/localapi/v0/status":
		if f.statusErr != 0 {
			http.Error(w, "status unavailable", f.statusErr)
			return
		}
		status := f.status
		if f.statusFn != nil {
			status = f.statusFn()
		}
		_ = json.NewEncoder(w).Encode(status)
	case "/localapi/v0/ping":
		if f.pingErr != 0 {
			http.Error(w, "ping unavailable", f.pingErr)
			return
		}
		_ = json.NewEncoder(w).Encode(f.ping)
	case "/localapi/v0/watch-ipn-bus":
		if f.watchErr != 0 {
			http.Error(w, "watch unavailable", f.watchErr)
			return
		}
		if len(f.watch) == 0 {
			http.Error(w, "watch not scripted", http.StatusInternalServerError)
			return
		}
		enc := json.NewEncoder(w)
		for _, n := range f.watch {
			if err := enc.Encode(n); err != nil {
				return
			}
		}
	case "/localapi/v0/debug":
		if f.debugHook != nil {
			f.debugHook(r.URL.Query().Get("action"))
		}
		if f.debugErr != 0 {
			http.Error(w, "debug unavailable", f.debugErr)
			return
		}
		w.WriteHeader(http.StatusOK)
	default:
		http.NotFound(w, r)
	}
}

// fakeTsnetServer builds a tsnet.Server whose LocalClient talks to api while
// the real tsnet stack is never started. The LocalAPI client is a private
// field, so it is installed with reflection; initOnce is completed so
// LocalClient returns it without calling Start.
func fakeTsnetServer(t *testing.T, api *fakeLocalAPI) *tsnet.Server {
	t.Helper()
	srv := &tsnet.Server{}
	lc := &local.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, r)
		return rec.Result(), nil
	})}

	v := reflect.ValueOf(srv).Elem()
	field := v.FieldByName("localClient")
	if !field.IsValid() {
		t.Fatal("tsnet.Server has no localClient field; update the test seam for this tailscale version")
	}
	reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Set(reflect.ValueOf(lc))

	once := v.FieldByName("initOnce")
	if !once.IsValid() {
		t.Fatal("tsnet.Server has no initOnce field; update the test seam for this tailscale version")
	}
	once = reflect.NewAt(once.Type(), unsafe.Pointer(once.UnsafeAddr())).Elem()
	once.Addr().MethodByName("Do").Call([]reflect.Value{reflect.ValueOf(func() {})})

	// The first successful Up clears serve config through resetServeStateOnce.
	// Consume it here so the fake never reaches into a real (nil) backend.
	serveOnce := v.FieldByName("resetServeStateOnce")
	if !serveOnce.IsValid() {
		t.Fatal("tsnet.Server has no resetServeStateOnce field; update the test seam for this tailscale version")
	}
	serveOnce = reflect.NewAt(serveOnce.Type(), unsafe.Pointer(serveOnce.UnsafeAddr())).Elem()
	serveOnce.Addr().MethodByName("Do").Call([]reflect.Value{reflect.ValueOf(func() {})})
	return srv
}

// fakeTsnetPlugin wires a Plugin to a fake tsnet server without any network.
func fakeTsnetPlugin(t *testing.T, api *fakeLocalAPI) *Plugin {
	t.Helper()
	store := withSettingsStore(t)
	if err := store.Save(SettingsPageID, map[string]any{FieldProxyMode: "off"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	p := New(WithAuthKey("tskey-auth-test"), WithStateDir(nonTmpDir(t)))
	p.tsServer = fakeTsnetServer(t, api)
	p.tsDialer = &tsnetDialer{srv: p.tsServer}
	cfg := p.effectiveSettings()
	p.tsnetFP = cfg.fingerprint()
	p.tsnetAuth = cfg.AuthKey
	t.Cleanup(func() { _ = p.Close() })
	return p
}

// fakePeerStatus is one online peer with every field the plugin copies.
func fakePeerStatus(host string) *ipnstate.PeerStatus {
	tags := views.SliceOf([]string{"tag:server"})
	return &ipnstate.PeerStatus{
		ID:           tailcfg.StableNodeID("node-" + host),
		HostName:     host,
		DNSName:      host + ".tailnet.ts.net.",
		OS:           "linux",
		Online:       true,
		TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.9"), netip.MustParseAddr("fd7a:115c::9")},
		Addrs:        []string{"192.0.2.9:41641"},
		Tags:         &tags,
	}
}

// fakeStatus is a Running self node with one peer.
func fakeStatus() *ipnstate.Status {
	return &ipnstate.Status{
		BackendState: "Running",
		Self: &ipnstate.PeerStatus{
			ID:           "self-node",
			HostName:     "atc",
			DNSName:      "atc-1.tailnet.ts.net.",
			Online:       true,
			TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.1")},
		},
		Health: []string{"Some peers are advertising routes but --accept-routes is false"},
		Peer:   map[key.NodePublic]*ipnstate.PeerStatus{{}: fakePeerStatus("peer-one")},
	}
}

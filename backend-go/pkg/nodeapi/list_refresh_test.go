package nodeapi

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/tailscale"
)

// failingHostStore embeds a real store and injects read failures so the
// defensive error branches of the list/refresh code can be exercised offline.
type failingHostStore struct {
	*hostcache.Store
	getAllErr     error
	getChunksErr  error
	upsertErr     error
	upsertHostErr error
	getHostErr    error
	deleteErr     error
	deleteResult  *bool
}

func (s *failingHostStore) GetAllHosts() ([]hostcache.NodeRecord, error) {
	if s.getAllErr != nil {
		return nil, s.getAllErr
	}
	return s.Store.GetAllHosts()
}

func (s *failingHostStore) GetAllTagChunks() ([]hostcache.TagChunk, error) {
	if s.getChunksErr != nil {
		return nil, s.getChunksErr
	}
	return s.Store.GetAllTagChunks()
}

func (s *failingHostStore) UpsertHosts(nodes []hostcache.NodeRecord) error {
	if s.upsertErr != nil {
		return s.upsertErr
	}
	return s.Store.UpsertHosts(nodes)
}

func (s *failingHostStore) UpsertHost(rec hostcache.NodeRecord) error {
	if s.upsertHostErr != nil {
		return s.upsertHostErr
	}
	return s.Store.UpsertHost(rec)
}

func (s *failingHostStore) GetHostByID(id string) (hostcache.NodeRecord, bool, error) {
	if s.getHostErr != nil {
		return hostcache.NodeRecord{}, false, s.getHostErr
	}
	return s.Store.GetHostByID(id)
}

func (s *failingHostStore) DeleteHost(id string) (bool, error) {
	if s.deleteErr != nil {
		return false, s.deleteErr
	}
	if s.deleteResult != nil {
		return *s.deleteResult, nil
	}
	return s.Store.DeleteHost(id)
}

func openRefreshStore(t *testing.T) *hostcache.Store {
	t.Helper()
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func seedNodeObject(t *testing.T, store *hostcache.Store, obj *Object) {
	t.Helper()
	rec, err := nodeRecordFromObject(obj)
	if err != nil {
		t.Fatalf("nodeRecordFromObject: %v", err)
	}
	if err := store.UpsertHost(rec); err != nil {
		t.Fatalf("UpsertHost(%s): %v", rec.ID, err)
	}
}

func refreshTestObject(id string, fields map[string]any) *Object {
	obj := NewObject()
	obj.SetString("id", id)
	obj.SetString("name", id)
	obj.SetString("shortName", id)
	for k, v := range fields {
		switch s := v.(type) {
		case string:
			obj.SetString(k, s)
		case bool:
			_ = obj.SetJSON(k, s)
		case int:
			_ = obj.SetJSON(k, s)
		case []string:
			_ = obj.SetJSON(k, s)
		}
	}
	return obj
}

func TestRefreshFromTailscaleSyncsPeersChunksAndDynamicNodes(t *testing.T) {
	store := openRefreshStore(t)

	seedNodeObject(t, store, refreshTestObject("node-freezer", map[string]any{
		"name": "Freezer", "shortName": "freezer",
		"tailscaleHost": "freezer.leo-banjo.ts.net", "ip": "192.168.8.11", "status": "stopped",
	}))
	seedNodeObject(t, store, refreshTestObject("node-controller", map[string]any{
		"name": "Controller", "shortName": "controller",
		"tailscaleHost": "controller.leo-banjo.ts.net", "ip": "192.168.1.10",
	}))
	seedNodeObject(t, store, refreshTestObject("node-dynamic-existing", map[string]any{
		"shortName": "offline-host", "isDynamicTagMember": true, "group": "tag:worker",
	}))
	seedNodeObject(t, store, refreshTestObject("node-dynamic-stale", map[string]any{
		"shortName": "gone", "isDynamicTagMember": true,
	}))
	// A record whose NodeJSON is JSON null still round-trips through the
	// record-derived fallback object.
	if err := store.UpsertHost(hostcache.NodeRecord{ID: "node-null-json", Name: "null-json", NodeJSON: json.RawMessage("null")}); err != nil {
		t.Fatalf("UpsertHost null json: %v", err)
	}

	for _, chunk := range []hostcache.TagChunk{
		{ID: "chunk-1", Tag: "tag:worker", VaultSecretID: "vault-worker", CreatedAt: 1},
		{ID: "chunk-2", Tag: "tag:worker", CreatedAt: 2}, // duplicate tag: second pass is skipped
		{ID: "chunk-3", Tag: "tag:db", SSHUser: "dbadmin", AuthMethod: "ssh-key", CreatedAt: 3},
		{ID: "chunk-4", Tag: "tag:absent", CreatedAt: 4},
	} {
		if err := store.UpsertTagChunk(chunk); err != nil {
			t.Fatalf("UpsertTagChunk: %v", err)
		}
	}

	status := &tailscale.Status{}
	status.Self.ID = "self-1"
	status.Self.HostName = "controller"
	status.Self.DNSName = "controller.leo-banjo.ts.net."
	status.Self.TailscaleIPs = []string{"100.64.0.10"}
	status.Self.Addrs = []string{"192.168.1.10:41641"}
	status.Self.Tags = []string{"tag:host"}
	status.Self.Online = true
	status.Peer = map[string]tailscale.PeerStatus{
		"peer-1": {
			ID: "peer-1", HostName: "freezer", DNSName: "freezer.leo-banjo.ts.net.",
			TailscaleIPs: []string{"100.64.0.11"}, Addrs: []string{"192.168.8.11:41641"},
			Tags: []string{"tag:worker"}, Online: true,
		},
		"peer-2": {
			ID: "peer-2", HostName: "controller", DNSName: "controller.leo-banjo.ts.net.",
			TailscaleIPs: []string{"100.64.0.12"}, Online: true,
		},
		"peer-3": {Tags: []string{"tag:worker"}},
		"peer-4": {
			ID: "peer-4", HostName: "offline-host", DNSName: "offline-host.leo-banjo.ts.net.",
			TailscaleIPs: []string{"100.64.0.14"}, Online: false, Tags: []string{"tag:worker"},
		},
		"peer-6": {ID: "peer-6", HostName: "db-host", Tags: []string{"tag:db"}, Online: true},
	}

	api := &API{store: store, tailscaleStatus: func() (*tailscale.Status, error) { return status, nil }}
	api.refreshFromTailscale()

	// Peer data is merged into the matching static node.
	rec, found, err := store.GetHostByID("node-freezer")
	if err != nil || !found {
		t.Fatalf("node-freezer missing: found=%v err=%v", found, err)
	}
	freezer, err := ParseObject(rec.NodeJSON)
	if err != nil {
		t.Fatalf("ParseObject(node-freezer): %v", err)
	}
	if ip, _ := freezer.GetString("ip"); ip != "192.168.8.11" {
		t.Errorf("ip = %q, want the Tailscale-reported LAN address", ip)
	}
	if st, _ := freezer.GetString("status"); st != "online" {
		t.Errorf("status = %q, want online", st)
	}
	if tsIP, _ := freezer.GetString("tailscaleIp"); tsIP != "100.64.0.11" {
		t.Errorf("tailscaleIp = %q", tsIP)
	}

	// The self peer keeps its own address and is marked online.
	rec, _, _ = store.GetHostByID("node-controller")
	controller, _ := ParseObject(rec.NodeJSON)
	if ip, _ := controller.GetString("ip"); ip != "192.168.1.10" {
		t.Errorf("self ip = %q, want the controller address untouched", ip)
	}
	if st, _ := controller.GetString("status"); st != "online" {
		t.Errorf("self status = %q", st)
	}

	// The existing dynamic node is re-tagged with its chunk credentials and
	// follows the peer's offline state.
	rec, _, _ = store.GetHostByID("node-dynamic-existing")
	dyn, _ := ParseObject(rec.NodeJSON)
	if user, _ := dyn.GetString("sshUser"); user != "core" {
		t.Errorf("dynamic sshUser = %q, want the chunk default core", user)
	}
	if dc, _ := dyn.GetString("datacenter"); dc != "leo-banjo.ts.net" {
		t.Errorf("dynamic datacenter = %q, want the tailnet suffix", dc)
	}
	if vit, _ := dyn.GetString("vaultSecretId"); vit != "vault-worker" {
		t.Errorf("dynamic vaultSecretId = %q", vit)
	}
	if st, _ := dyn.GetString("status"); st != "stopped" {
		t.Errorf("dynamic status = %q, want stopped for an offline peer", st)
	}

	// Chunk 3 carried explicit credentials for the db peer, which has no
	// inventory entry yet and is materialised as a dynamic node.
	if _, found, _ := store.GetHostByID("peer-6"); !found {
		t.Error("peer-6 was not added for tag:db")
	}

	// A dynamic node that no longer matches any chunk is removed.
	if _, found, _ := store.GetHostByID("node-dynamic-stale"); found {
		t.Error("stale dynamic node was not deleted")
	}
}

func TestRefreshFromTailscaleWithDynamicNodesButNoChunks(t *testing.T) {
	store := openRefreshStore(t)
	seedNodeObject(t, store, refreshTestObject("node-dynamic", map[string]any{
		"shortName": "worker", "isDynamicTagMember": true,
	}))

	status := &tailscale.Status{}
	// No Self.HostName: the self peer is not indexed and tailnetSuffix is empty.
	status.Peer = map[string]tailscale.PeerStatus{
		"peer-1": {ID: "peer-1", HostName: "worker", DNSName: "worker.example.ts.net.", Online: true},
	}
	api := &API{store: store, tailscaleStatus: func() (*tailscale.Status, error) { return status, nil }}
	api.refreshFromTailscale()

	// With no followed tag chunk left, a dynamic node is no longer retained.
	if _, found, _ := store.GetHostByID("node-dynamic"); found {
		t.Fatal("expected the orphaned dynamic node to be removed")
	}
}

func TestRefreshFromTailscaleEarlyReturns(t *testing.T) {
	store := openRefreshStore(t)
	api := &API{store: store, tailscaleStatus: func() (*tailscale.Status, error) {
		return nil, errors.New("tailscale daemon is down")
	}}
	api.refreshFromTailscale()

	api.tailscaleStatus = func() (*tailscale.Status, error) { return nil, nil }
	api.refreshFromTailscale()

	api.tailscaleStatus = func() (*tailscale.Status, error) { return &tailscale.Status{}, nil }
	api.store = &failingHostStore{Store: store, getAllErr: errors.New("database is locked")}
	api.refreshFromTailscale()
}

func TestRefreshFromTailscaleToleratesStoreWriteErrors(t *testing.T) {
	store := openRefreshStore(t)
	status := &tailscale.Status{}
	status.Self.HostName = "controller"
	api := &API{
		store:           &failingHostStore{Store: store, upsertErr: errors.New("disk full")},
		tailscaleStatus: func() (*tailscale.Status, error) { return status, nil },
	}
	api.refreshFromTailscale()
}

func TestTailscaleTagMatching(t *testing.T) {
	if !matchesTailscaleTag([]string{"tag:Worker", "tag:db"}, "worker") {
		t.Error("expected a case-insensitive tag match")
	}
	if matchesTailscaleTag([]string{"tag:worker"}, "") {
		t.Error("an empty target tag must never match")
	}
	if matchesTailscaleTag(nil, "worker") {
		t.Error("no peer tags must not match")
	}
	if got := normalizeTag(" TAG:Worker "); got != "worker" {
		t.Errorf("normalizeTag = %q", got)
	}
}

func TestTailnetSuffix(t *testing.T) {
	cases := map[string]string{
		"controller.leo-banjo.ts.net.": "leo-banjo.ts.net",
		"controller.leo-banjo.ts.net":  "leo-banjo.ts.net",
		"controller":                   "",
		"":                             "",
		"trailing.dot.":                "dot",
	}
	for in, want := range cases {
		if got := tailnetSuffix(in); got != want {
			t.Errorf("tailnetSuffix(%q) = %q, want %q", in, got, want)
		}
	}
}

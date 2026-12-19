package nodeapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/ansqueue"
	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/tailscale"
)

var fixedNow = func() time.Time { return time.UnixMilli(1700000000000) }

func TestEnsureNodeNormalizedFillsFromBaseline(t *testing.T) {
	ensureNodeNormalized(nil, nil) // must not panic

	obj := NewObject()
	ensureNodeNormalized(obj, &BaselineNode{
		ShortName:  "base-short",
		Badge:      "BASE",
		BadgeColor: "text-base",
		SSHUser:    "base-user",
		Tags:       []string{"tag:base"},
		Specs: BaselineNodeSpecs{
			CPU: "Base CPU", VCPUs: 2, RAMGiB: 4, Motherboard: "Base Board",
			BIOS: "Base BIOS", IPMI: "Base IPMI", ECC: "Base ECC",
			SecureBoot: "Base SB", IOMMU: "Base IOMMU",
		},
	})
	for field, want := range map[string]string{
		"shortName": "base-short", "badge": "BASE", "badgeColor": "text-base", "sshUser": "base-user",
	} {
		if got, _ := obj.GetString(field); got != want {
			t.Errorf("%s = %q, want %q", field, got, want)
		}
	}
	if raw, _ := obj.Get("tags"); string(raw) != `["tag:base"]` {
		t.Errorf("tags = %s", raw)
	}
	specsRaw, _ := obj.Get("specs")
	specs, _ := ParseObject(specsRaw)
	if cpu, _ := specs.GetString("cpu"); cpu != "Base CPU" {
		t.Errorf("specs.cpu = %q", cpu)
	}
}

// seedErrorStore injects failures into the baseline seeding path.
type seedErrorStore struct {
	*hostcache.Store
	seedErr   error
	upsertErr error
}

// fixedHostsStore returns a canned host list, letting tests exercise the
// defensive parsing branches for records that never came from SQLite.
type fixedHostsStore struct {
	*hostcache.Store
	hosts []hostcache.NodeRecord
}

func (s *fixedHostsStore) GetAllHosts() ([]hostcache.NodeRecord, error) { return s.hosts, nil }

func (s *seedErrorStore) SeedHostsIfEmpty(initial []hostcache.NodeRecord) ([]hostcache.NodeRecord, error) {
	if s.seedErr != nil {
		return nil, s.seedErr
	}
	return s.Store.SeedHostsIfEmpty(initial)
}

func (s *seedErrorStore) UpsertHosts(nodes []hostcache.NodeRecord) error {
	if s.upsertErr != nil {
		return s.upsertErr
	}
	return s.Store.UpsertHosts(nodes)
}

func TestSeedAndSyncBaselineErrorPaths(t *testing.T) {
	if err := (&API{}).SeedAndSyncBaseline(); err != nil {
		t.Errorf("nil store = %v, want nil", err)
	}

	store := openRefreshStore(t)
	if err := (&API{store: &seedErrorStore{Store: store, seedErr: errors.New("seed failed")}}).SeedAndSyncBaseline(); err == nil {
		t.Error("seed error must be reported")
	}
	if err := (&API{store: &failingHostStore{Store: store, getAllErr: errors.New("read failed")}}).SeedAndSyncBaseline(); err == nil {
		t.Error("read error must be reported")
	}
	if err := (&API{store: &seedErrorStore{Store: store, upsertErr: errors.New("write failed")}}).SeedAndSyncBaseline(); err == nil {
		t.Error("upsert error must be reported")
	}
}

func TestHandleListFallsBackToBaseline(t *testing.T) {
	store := openRefreshStore(t)
	api := &API{store: &failingHostStore{Store: store, getAllErr: errors.New("read failed")}}
	rec := httptest.NewRecorder()
	api.HandleList(rec, httptest.NewRequest(http.MethodGet, "/api/nodes", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var nodes []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &nodes); err != nil || len(nodes) != len(LiveTailnetNodes) {
		t.Fatalf("baseline fallback = %d nodes, %v", len(nodes), err)
	}

	// A record whose NodeJSON cannot be parsed or re-marshalled is skipped.
	api = &API{store: &fixedHostsStore{Store: store, hosts: []hostcache.NodeRecord{{ID: "node-invalid", NodeJSON: []byte("{")}}}}
	rec = httptest.NewRecorder()
	api.HandleList(rec, httptest.NewRequest(http.MethodGet, "/api/nodes", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestRefreshFromTailscaleFallsBackAndSkipsBadRecords(t *testing.T) {
	// With no tailscaleStatus hook the package default is used; an empty PATH
	// makes the lookup fail immediately without touching the host's tailnet.
	t.Setenv("PATH", "")
	store := openRefreshStore(t)
	(&API{store: store}).refreshFromTailscale()

	// A failing store read stops the refresh before any write.
	fakeStatus := func() (*tailscale.Status, error) { return &tailscale.Status{}, nil }
	(&API{store: &failingHostStore{Store: store, getAllErr: errors.New("read failed")}, tailscaleStatus: fakeStatus}).refreshFromTailscale()

	// Records with unparseable NodeJSON are skipped.
	fixed := &fixedHostsStore{Store: store, hosts: []hostcache.NodeRecord{{ID: "node-invalid", NodeJSON: []byte("{")}}}
	(&API{store: fixed, tailscaleStatus: fakeStatus}).refreshFromTailscale()
}

func TestResolveTargetHostEdgeCases(t *testing.T) {
	if got := ResolveTargetHost(nil); got != "" {
		t.Errorf("ResolveTargetHost(nil) = %q", got)
	}
	node := NewObject()
	node.SetString("ip", "127.0.0.1")
	node.SetString("tailscaleIp", "100.64.0.9")
	node.SetString("connectionProtocol", "ssh")
	if got := ResolveTargetHost(node); got != "100.64.0.9" {
		t.Errorf("ssh override = %q, want the tailnet address", got)
	}
	node = NewObject()
	node.SetString("connectionProtocol", "ssh")
	if got := ResolveTargetHost(node); got != "" {
		t.Errorf("addressless = %q, want empty", got)
	}
	if !IsLocalNode(nil) {
		t.Error("nil node must be treated as local")
	}
}

func TestFirewallRenderingSortsAndDefaults(t *testing.T) {
	rules := []hostcache.FirewallRule{
		{Kind: "forward_port", Params: map[string]string{"port": "9000", "toport": "90"}},
		{Kind: "forward_port", Params: map[string]string{"port": "8000", "toport": "80", "toaddr": "10.0.0.5"}},
		{Kind: "allow_port", Params: map[string]string{"port": "443"}},
		{Kind: "allow_port", Params: map[string]string{"port": "22", "proto": "udp"}},
	}

	fragment := nftFragment(rules)
	if strings.Index(fragment, "dport 8000") > strings.Index(fragment, "dport 9000") {
		t.Errorf("nft forwards are not sorted by port:\n%s", fragment)
	}
	if strings.Index(fragment, "dport 22") > strings.Index(fragment, "dport 443") {
		t.Errorf("nft accepts are not sorted by port:\n%s", fragment)
	}

	restore := iptablesRestore(rules)
	if !strings.Contains(restore, "--to-destination 127.0.0.1:90") {
		t.Errorf("iptables restore must default the missing target address:\n%s", restore)
	}
	if !strings.Contains(restore, "-A ATC_FWD -p tcp --dport 90 -j ACCEPT") {
		t.Errorf("iptables forward accept missing:\n%s", restore)
	}

	if got := firstNonEmptyString("", " "); got != "" {
		t.Errorf("firstNonEmptyString(blank) = %q", got)
	}
}

func TestStagePluginTaskIDDefaultsAndEnqueueFailure(t *testing.T) {
	store := openRefreshStore(t)
	queue := ansqueue.New(store.SQLDB())
	api := &API{store: store, queueStore: queue, now: fixedNow}
	node := NewObject() // no id, name, shortName, sshUser, port or privilege method
	if _, err := api.stagePluginTaskID(node, "network", "", "", nil, "title", "ansible.builtin.command", nil, true, nil); err != nil {
		t.Fatalf("stagePluginTaskID: %v", err)
	}
	snapshot := queue.Snapshot()
	if len(snapshot.Tasks) != 1 {
		t.Fatalf("queued tasks = %d", len(snapshot.Tasks))
	}
	task := snapshot.Tasks[0]
	if task.TargetSSHUser != "core" || task.TargetSSHPort != 22 || task.BecomeMethod != "run0" {
		t.Errorf("defaults = user %q port %d become %q", task.TargetSSHUser, task.TargetSSHPort, task.BecomeMethod)
	}
	if task.TargetNodeName != "localhost" {
		t.Errorf("node name fallback = %q", task.TargetNodeName)
	}

	// A node with only a name falls back to the name for the display name.
	named := NewObject()
	named.SetString("name", "named-host")
	named.SetString("privilegeMethod", "sudo")
	if _, err := api.stagePluginTaskID(named, "network", "", "", nil, "title", "m", nil, true, nil); err != nil {
		t.Fatalf("stagePluginTaskID(named): %v", err)
	}
	snapshot = queue.Snapshot()
	last := snapshot.Tasks[len(snapshot.Tasks)-1]
	if last.TargetNodeName != "named-host" || last.BecomeMethod != "sudo" {
		t.Errorf("named task = %+v", last)
	}

	// Enqueue on a closed database must be reported, not swallowed.
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := api.stagePluginTaskID(node, "network", "", "", nil, "title", "m", nil, true, nil); err == nil {
		t.Error("enqueue on a closed queue must fail")
	}
}

func TestRunCommandWithoutRunner(t *testing.T) {
	if _, err := (&API{}).runCommand(context.Background(), NewObject(), "true", 0); err == nil {
		t.Error("runCommand without a runner must fail")
	}
}

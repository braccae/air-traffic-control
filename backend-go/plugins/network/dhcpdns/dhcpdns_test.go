package dhcpdns

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

type fakeRunner struct {
	output   string
	err      error
	commands []string
}

func (f *fakeRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	f.commands = append(f.commands, cmd)
	return f.output, f.err
}

func TestPluginRegistrationAndMeta(t *testing.T) {
	p, ok := plugin.Get(PluginID)
	if !ok {
		t.Fatalf("%s is not registered", PluginID)
	}
	meta := p.Meta()
	if meta.ID != PluginID || meta.Kind != plugin.KindNetwork || meta.Name != "dhcpdns" {
		t.Errorf("Meta() = %+v, want a network/dhcpdns plugin", meta)
	}
	if !p.Compatible(plugin.HostFacts{OSFamily: "linux"}) {
		t.Error("linux should be compatible")
	}
	if p.Compatible(plugin.HostFacts{OSFamily: "windows"}) {
		t.Error("windows should not be compatible")
	}
	if len(p.Requirements().HostPackages) != 0 {
		t.Errorf("increment 1 must not require host packages, got %+v", p.Requirements())
	}
}

func TestSettingsPage(t *testing.T) {
	p := New()
	page := p.SettingsPage()
	if page.ID != SettingsPageID {
		t.Errorf("ID = %q, want %q", page.ID, SettingsPageID)
	}
	if len(page.Fields) != 3 {
		t.Fatalf("len(Fields) = %d, want 3", len(page.Fields))
	}

	byName := map[string]plugin.SettingsField{}
	for _, f := range page.Fields {
		byName[f.Name] = f
	}
	if got := byName[FieldDnsmasqLeaseFile].Default; got != DefaultDnsmasqLeaseFile {
		t.Errorf("dnsmasq default = %v, want %s", got, DefaultDnsmasqLeaseFile)
	}
	token, ok := byName[FieldPiHoleAPIToken]
	if !ok || !token.Secret || token.Type != plugin.SettingsFieldSecret {
		t.Errorf("token field = %+v, want a secret field", token)
	}

	categorized := p.CategorizedSettingsPage()
	if categorized.Scope != newapi.SettingsScopeDatacenter {
		t.Errorf("Scope = %q, want datacenter", categorized.Scope)
	}
	if categorized.Category != string(plugin.KindNetwork) {
		t.Errorf("Category = %q, want %q", categorized.Category, plugin.KindNetwork)
	}
}

func TestResolveSettings(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		cfg := resolveSettings(settingsframework.NewStoreAdapter(settingsframework.NewMemoryStore()))
		if cfg.dnsmasqLeaseFile != DefaultDnsmasqLeaseFile {
			t.Errorf("lease file = %q, want %q", cfg.dnsmasqLeaseFile, DefaultDnsmasqLeaseFile)
		}
		if cfg.piholeBaseURL != "" || cfg.piholeToken != "" {
			t.Errorf("pihole settings = %+v, want empty", cfg)
		}
	})

	t.Run("stored values and secret mask", func(t *testing.T) {
		mem := settingsframework.NewMemoryStore()
		adapter := settingsframework.NewStoreAdapter(mem)
		if err := mem.Save(SettingsPageID, map[string]any{
			FieldDnsmasqLeaseFile: "/srv/dnsmasq.leases",
			FieldPiHoleBaseURL:    "http://pi.hole",
			FieldPiHoleAPIToken:   "real-token",
		}); err != nil {
			t.Fatalf("Save: %v", err)
		}
		cfg := resolveSettings(adapter)
		if cfg.dnsmasqLeaseFile != "/srv/dnsmasq.leases" || cfg.piholeBaseURL != "http://pi.hole" || cfg.piholeToken != "real-token" {
			t.Errorf("cfg = %+v", cfg)
		}

		if err := mem.Save(SettingsPageID, map[string]any{
			FieldPiHoleAPIToken: plugin.MaskedSecretValue(FieldPiHoleAPIToken),
		}); err != nil {
			t.Fatalf("Save mask: %v", err)
		}
		if cfg := resolveSettings(adapter); cfg.piholeToken != "" {
			t.Errorf("a stored mask must not be used as a token, got %q", cfg.piholeToken)
		}
	})
}

func TestProbe(t *testing.T) {
	p := New()
	ctx := context.Background()

	runner := &fakeRunner{output: "present\n"}
	det, err := p.Probe(ctx, runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !det.Detected {
		t.Errorf("Probe = %+v, want detected when the leases file exists", det)
	}
	if len(runner.commands) != 1 || !strings.Contains(runner.commands[0], DefaultDnsmasqLeaseFile) {
		t.Errorf("commands = %v, want one test -f for the default lease file", runner.commands)
	}

	det, err = p.Probe(ctx, &fakeRunner{}, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" {
		t.Errorf("Probe = %+v, want UNAVAILABLE when nothing exists", det)
	}

	det, err = p.Probe(ctx, &fakeRunner{err: errors.New("ssh: connection refused")}, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "OFFLINE" || !strings.Contains(det.Error, "connection refused") {
		t.Errorf("Probe = %+v, want OFFLINE with the real error", det)
	}
}

func TestReadSnapshot_DnsmasqOnly(t *testing.T) {
	runner := &fakeRunner{output: "0 aa:bb:cc:dd:ee:01 192.168.1.10 laptop *\n"}
	snapshot, err := readSnapshot(context.Background(), runner, settings{dnsmasqLeaseFile: "/var/lib/misc/dnsmasq.leases"}, &http.Client{})
	if err != nil {
		t.Fatalf("readSnapshot: %v", err)
	}
	snap := snapshot.(Snapshot)
	if len(snap.Leases) != 1 || snap.Leases[0].Hostname != "laptop" {
		t.Errorf("leases = %+v", snap.Leases)
	}
	if len(snap.Sources) != 1 || !snap.Sources[0].OK {
		t.Errorf("sources = %+v, want one healthy dnsmasq source", snap.Sources)
	}
	if snap.Blocklist != nil {
		t.Errorf("blocklist = %+v, want nil without a Pi-hole source", snap.Blocklist)
	}
}

func TestReadSnapshot_MissingLeasesFileDoesNotFailWhenPiHoleWorks(t *testing.T) {
	srv, _ := newPiHoleServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth":
			authOK(w, r)
		case "/api/dhcp/leases":
			writeJSON(w, http.StatusOK, `{"leases":[]}`)
		case "/api/config/dns/hosts":
			writeJSON(w, http.StatusOK, `{"config":{"dns":{"hosts":["192.168.1.20 nas.lan"]}}}`)
		case "/api/dns/blocking":
			writeJSON(w, http.StatusOK, `{"blocking":"disabled"}`)
		case "/api/stats/summary":
			writeJSON(w, http.StatusOK, `{"gravity":{"domains_being_blocked":10,"last_update":0}}`)
		default:
			http.NotFound(w, r)
		}
	})

	runner := &fakeRunner{err: errors.New("cat: /missing/dnsmasq.leases: No such file or directory")}
	snapshot, err := readSnapshot(context.Background(), runner, settings{
		dnsmasqLeaseFile: "/missing/dnsmasq.leases",
		piholeBaseURL:    srv.URL,
		piholeToken:      "test-token",
	}, &http.Client{Timeout: time.Second})
	if err != nil {
		t.Fatalf("readSnapshot must tolerate one missing source: %v", err)
	}
	snap := snapshot.(Snapshot)
	if len(snap.Sources) != 2 {
		t.Fatalf("sources = %+v, want 2", snap.Sources)
	}
	if snap.Sources[0].OK || !strings.Contains(snap.Sources[0].Error, "No such file") {
		t.Errorf("dnsmasq source = %+v, want the real missing-file error", snap.Sources[0])
	}
	if !snap.Sources[1].OK {
		t.Errorf("pihole source = %+v, want OK", snap.Sources[1])
	}
	if len(snap.Records) != 1 {
		t.Errorf("records = %+v, want the Pi-hole record", snap.Records)
	}
	if snap.Blocklist == nil || snap.Blocklist.Enabled {
		t.Errorf("blocklist = %+v, want disabled", snap.Blocklist)
	}
}

func TestReadSnapshot_AllSourcesFail(t *testing.T) {
	srv, _ := newPiHoleServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusUnauthorized, `{"error":{"key":"unauthorized","message":"Unauthorized","hint":null}}`)
	})

	runner := &fakeRunner{err: errors.New("permission denied")}
	_, err := readSnapshot(context.Background(), runner, settings{
		dnsmasqLeaseFile: "/var/lib/misc/dnsmasq.leases",
		piholeBaseURL:    srv.URL,
		piholeToken:      "test-token",
	}, &http.Client{Timeout: time.Second})
	if err == nil {
		t.Fatal("readSnapshot should fail when every source fails")
	}
	if !strings.Contains(err.Error(), SourceDnsmasq) || !strings.Contains(err.Error(), SourcePiHole) {
		t.Errorf("error = %v, want both source failures", err)
	}
}

func TestReadSnapshot_NoSourcesConfigured(t *testing.T) {
	_, err := readSnapshot(context.Background(), &fakeRunner{}, settings{}, &http.Client{})
	if err == nil || !strings.Contains(err.Error(), "no DHCP/DNS source configured") {
		t.Fatalf("error = %v, want a configuration error", err)
	}
}

// withGlobalSettings installs a real SQLite settings store for the duration of
// a test, mirroring what the daemon does at startup.
func withGlobalSettings(t *testing.T, values map[string]any) {
	t.Helper()
	store, err := plugin.NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore: %v", err)
	}
	if err := store.Save(SettingsPageID, values); err != nil {
		_ = store.Close()
		t.Fatalf("Save settings: %v", err)
	}
	previous := plugin.GlobalSettingsStore()
	plugin.SetGlobalSettingsStore(store)
	t.Cleanup(func() {
		plugin.SetGlobalSettingsStore(previous)
		_ = store.Close()
	})
}

func TestReadResolvesGlobalSettings(t *testing.T) {
	srv, _ := newPiHoleServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth":
			authOK(w, r)
		case "/api/dhcp/leases":
			writeJSON(w, http.StatusOK, `{"leases":[]}`)
		case "/api/config/dns/hosts":
			writeJSON(w, http.StatusOK, `{"config":{"dns":{"hosts":[]}}}`)
		case "/api/dns/blocking":
			writeJSON(w, http.StatusOK, `{"blocking":"enabled"}`)
		case "/api/stats/summary":
			writeJSON(w, http.StatusOK, `{"gravity":{"domains_being_blocked":42,"last_update":0}}`)
		default:
			http.NotFound(w, r)
		}
	})
	withGlobalSettings(t, map[string]any{
		FieldDnsmasqLeaseFile: "/srv/dnsmasq.leases",
		FieldPiHoleBaseURL:    srv.URL,
		FieldPiHoleAPIToken:   "test-token",
	})

	runner := &fakeRunner{output: "0 aa:bb:cc:dd:ee:01 192.168.1.10 nas *\n"}
	data, err := New().Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	snap := data.(Snapshot)
	if len(snap.Leases) != 1 {
		t.Errorf("leases = %+v, want the dnsmasq lease", snap.Leases)
	}
	if snap.Blocklist == nil || !snap.Blocklist.Enabled || snap.Blocklist.Domains != 42 {
		t.Errorf("blocklist = %+v, want enabled with 42 domains", snap.Blocklist)
	}
	if !strings.Contains(runner.commands[0], "/srv/dnsmasq.leases") {
		t.Errorf("command = %q, want the configured lease path", runner.commands[0])
	}
}

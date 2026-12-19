package proxmox

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestRequirementsAndSettingsPage(t *testing.T) {
	p := New()
	req := p.Requirements()
	if len(req.ControllerCollections) != 1 || req.ControllerCollections[0] != "community.proxmox" {
		t.Errorf("unexpected requirements: %+v", req)
	}
	page := p.SettingsPage()
	if page.ID != SettingsPageID {
		t.Errorf("SettingsPage ID = %q, want %q", page.ID, SettingsPageID)
	}
	if len(page.Fields) == 0 {
		t.Error("expected settings fields")
	}
}

func TestClientFromFacts(t *testing.T) {
	c := clientFromFacts(plugin.HostFacts{HostRoute: "10.0.0.5"})
	if c == nil {
		t.Fatal("expected a client")
	}
	if c.cfg.Host != "10.0.0.5" || c.cfg.Port != DefaultAPIPort {
		t.Errorf("unexpected client config: %+v", c.cfg)
	}
}

func TestConfigFromFacts(t *testing.T) {
	cases := []struct {
		name  string
		facts plugin.HostFacts
		check func(t *testing.T, cfg Config)
	}{
		{
			name:  "defaults from host route",
			facts: plugin.HostFacts{HostRoute: "10.0.0.1"},
			check: func(t *testing.T, cfg Config) {
				if cfg.Host != "10.0.0.1" || cfg.Port != DefaultAPIPort || cfg.User != DefaultAPIUser {
					t.Errorf("unexpected defaults: %+v", cfg)
				}
				if !cfg.Insecure {
					t.Error("TLS verification should be skipped by default")
				}
			},
		},
		{
			name: "all overrides",
			facts: plugin.HostFacts{
				HostRoute: "10.0.0.1",
				Overrides: map[string]string{
					ovHost:        "pve.example",
					ovPort:        "9000",
					ovUser:        "svc@pve",
					ovTokenID:     "ci",
					ovTokenSecret: "secret",
					ovPassword:    "pw",
					ovInsecure:    "false",
					ovNodeName:    "pong",
				},
			},
			check: func(t *testing.T, cfg Config) {
				if cfg.Host != "pve.example" || cfg.Port != 9000 || cfg.User != "svc@pve" {
					t.Errorf("overrides not applied: %+v", cfg)
				}
				if cfg.TokenID != "ci" || cfg.TokenSecret != "secret" || cfg.Password != "pw" {
					t.Errorf("credentials not applied: %+v", cfg)
				}
				if cfg.Insecure {
					t.Error("proxmox_tls_insecure=false must enable verification")
				}
				if cfg.NodeName != "pong" {
					t.Errorf("node override not applied: %+v", cfg)
				}
			},
		},
		{
			name: "alias keys and insecure true",
			facts: plugin.HostFacts{Overrides: map[string]string{
				"api_port": "9001", "api_user": "alias@pve", "node_name": "noodle", ovInsecure: "TRUE",
			}},
			check: func(t *testing.T, cfg Config) {
				if cfg.Port != 9001 || cfg.User != "alias@pve" || cfg.NodeName != "noodle" {
					t.Errorf("alias keys not honoured: %+v", cfg)
				}
				if !cfg.Insecure {
					t.Error("proxmox_tls_insecure=true must keep verification off")
				}
			},
		},
		{
			name:  "invalid port falls back to default",
			facts: plugin.HostFacts{Overrides: map[string]string{ovPort: "not-a-number"}},
			check: func(t *testing.T, cfg Config) {
				if cfg.Port != DefaultAPIPort {
					t.Errorf("expected default port, got %d", cfg.Port)
				}
			},
		},
		{
			name:  "zero port falls back to default",
			facts: plugin.HostFacts{Overrides: map[string]string{ovPort: "0"}},
			check: func(t *testing.T, cfg Config) {
				if cfg.Port != DefaultAPIPort {
					t.Errorf("expected default port, got %d", cfg.Port)
				}
			},
		},
		{
			name:  "unrecognised insecure value keeps the default",
			facts: plugin.HostFacts{Overrides: map[string]string{ovInsecure: "maybe"}},
			check: func(t *testing.T, cfg Config) {
				if !cfg.Insecure {
					t.Error("expected the default (skip verification) to survive an unknown value")
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.check(t, configFromFacts(tc.facts))
		})
	}
}

func TestParsePveshVersion(t *testing.T) {
	cases := map[string]string{
		"":                            "",
		`{"version":"8.2.4"}`:         "8.2.4",
		`{"version":8.2}`:             "8.2",
		`{"release":"8.2"}`:           "",
		"pve-manager/8.2.4\ndetails":  "",
		"version 8.2.4\nrelease 8.2":  "8.2.4",
		"Version: 8.2":                "8.2",
		"version":                     "",
		"not json and no version key": "",
	}
	for in, want := range cases {
		if got := parsePveshVersion(in); got != want {
			t.Errorf("parsePveshVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOptionCoercion(t *testing.T) {
	if got := optString(nil, "node"); got != "" {
		t.Errorf("nil opts should yield empty string, got %q", got)
	}
	opts := map[string]any{
		"spaced": "  pve  ",
		"nil":    nil,
		"int":    42,
		"float":  1.5,
		"bool":   true,
	}
	for key, want := range map[string]string{"spaced": "pve", "nil": "", "missing": "", "int": "42", "float": "1.5", "bool": "true"} {
		if got := optString(opts, key); got != want {
			t.Errorf("optString(%q) = %q, want %q", key, got, want)
		}
	}

	intOpts := map[string]any{"int": "3", "float": "2.9", "bad": "abc", "empty": ""}
	if got := optIntDefault(intOpts, "int", 7); got != 3 {
		t.Errorf("int = %d, want 3", got)
	}
	if got := optIntDefault(intOpts, "float", 7); got != 2 {
		t.Errorf("float = %d, want 2", got)
	}
	if got := optIntDefault(intOpts, "bad", 7); got != 7 {
		t.Errorf("bad = %d, want default 7", got)
	}
	if got := optIntDefault(intOpts, "empty", 7); got != 7 {
		t.Errorf("empty = %d, want default 7", got)
	}
}

func TestStaticConsoleFallbacks(t *testing.T) {
	cfg := Config{Host: "https://pve.example:8006"}
	nodes := []NodeInfo{{Node: "pong"}}

	qemu := staticConsole(cfg, nodes, guestSummary{VMID: 100, Name: "web 1"}, "qemu")
	if qemu["node"] != "pong" {
		t.Errorf("single-node cluster should supply the node, got %+v", qemu)
	}
	if !strings.Contains(qemu["noVNCUrl"].(string), "vmname=web+1") {
		t.Errorf("guest name should be query escaped, got %+v", qemu)
	}

	lxc := staticConsole(cfg, nodes, guestSummary{VMID: 200, Node: "noodle"}, "lxc")
	if lxc["type"] != "xtermjs" || !strings.Contains(lxc["termUrl"].(string), "node=noodle") {
		t.Errorf("unexpected lxc console: %+v", lxc)
	}

	multi := staticConsole(cfg, []NodeInfo{{Node: "pong"}, {Node: "noodle"}}, guestSummary{VMID: 101}, "qemu")
	if multi["node"] != "" {
		t.Errorf("ambiguous node must stay empty, got %+v", multi)
	}
}

func TestBuildSpiceURLEdges(t *testing.T) {
	if got := buildSpiceURL(map[string]any{"port": 5900}); got != "" {
		t.Errorf("expected empty URL without a host, got %q", got)
	}
	got := buildSpiceURL(map[string]any{"host": "pve", "port": 5900, "tls-port": 61000, "ticket": "T"})
	if !strings.HasPrefix(got, "spice://pve:5900?") {
		t.Errorf("unexpected spice URL %q", got)
	}
	if !strings.Contains(got, "tls-port=61000") || !strings.Contains(got, "password=T") {
		t.Errorf("spice URL misses query values: %q", got)
	}
}

func TestMergeLiveConsoleRecordsFailures(t *testing.T) {
	failing := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "console unavailable", http.StatusConflict)
	}), Config{})
	g := guestSummary{VMID: 100, Node: "pve"}
	var errs []string
	mergeLiveConsole(context.Background(), failing, Config{Host: "pve"}, &g, &errs)
	if len(errs) != 2 {
		t.Fatalf("expected spice and vnc failures recorded, got %v", errs)
	}
	if g.Console == nil {
		t.Error("console map should be initialised")
	}

	empty := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeEnvelope(w, map[string]any{})
	}), Config{})
	g2 := guestSummary{VMID: 101, Node: "pve"}
	errs = nil
	mergeLiveConsole(context.Background(), empty, Config{Host: "pve"}, &g2, &errs)
	if len(errs) != 0 {
		t.Errorf("empty proxy payloads should not be errors, got %v", errs)
	}
	if _, ok := g2.Console["spice"]; ok {
		t.Error("empty spice payload must not be merged")
	}
}

func TestCompileErrorBranches(t *testing.T) {
	p := New()
	facts := plugin.HostFacts{HostRoute: "10.0.0.1"}
	cases := []struct {
		action string
		opts   map[string]any
	}{
		{"vm_start", map[string]any{"node": "pve"}},
		{"update_config", map[string]any{"node": "pve", "vmid": 100, "guestType": "qemu", "value": "1"}},
		{"update_config", map[string]any{"node": "pve", "vmid": 100, "guestType": "bogus", "key": "memory", "value": "1"}},
		{"resize_disk", map[string]any{"node": "pve", "vmid": 100, "guestType": "qemu", "disk": "scsi0"}},
		{"resize_disk", map[string]any{"node": "pve", "vmid": 100, "guestType": "bogus", "disk": "scsi0", "size": "+1G"}},
		{"delete_guest", map[string]any{"node": "pve", "vmid": 100}},
		{"delete_guest", map[string]any{"node": "pve", "vmid": 100, "guestType": "bogus"}},
		{"vm_create", map[string]any{"node": "pve", "vmid": 100}},
		{"ct_create", map[string]any{"node": "pve", "vmid": 100, "hostname": "ct"}},
	}
	for _, tc := range cases {
		if _, err := p.Compile(facts, tc.action, tc.opts); err == nil {
			t.Errorf("Compile(%s, %+v) should fail", tc.action, tc.opts)
		}
	}
}

func TestCompileCreateDefaultsAndISO(t *testing.T) {
	p := New()
	facts := plugin.HostFacts{HostRoute: "10.0.0.1"}

	vm, err := p.Compile(facts, "vm_create", map[string]any{"node": "pve", "vmid": 300, "name": "new-vm"})
	if err != nil {
		t.Fatalf("vm_create: %v", err)
	}
	params := vm.Steps[0].Params
	if params["scsi"].(map[string]any)["scsi0"] != DefaultStorage+":32" {
		t.Errorf("unexpected default disk: %+v", params["scsi"])
	}
	if params["net"].(map[string]any)["net0"] != "virtio,bridge="+DefaultBridge {
		t.Errorf("unexpected default net: %+v", params["net"])
	}
	if _, ok := params["ide"]; ok {
		t.Error("no ISO was requested, ide must be absent")
	}

	withISO, err := p.Compile(facts, "vm_create", map[string]any{
		"node": "pve", "vmid": 301, "name": "iso-vm", "iso": "local:iso/debian.iso",
	})
	if err != nil {
		t.Fatalf("vm_create with iso: %v", err)
	}
	if withISO.Steps[0].Params["ide"].(map[string]any)["ide2"] != "local:iso/debian.iso,media=cdrom" {
		t.Errorf("ISO not attached: %+v", withISO.Steps[0].Params["ide"])
	}

	ct, err := p.Compile(facts, "ct_create", map[string]any{
		"node": "pve", "vmid": 302, "hostname": "ct", "ostemplate": "local:vztmpl/debian.tar.zst",
	})
	if err != nil {
		t.Fatalf("ct_create: %v", err)
	}
	ctParams := ct.Steps[0].Params
	if ctParams["disk_volume"].(map[string]any)["size"] != 8 {
		t.Errorf("unexpected default rootfs: %+v", ctParams["disk_volume"])
	}
	if ctParams["netif"].(map[string]any)["net0"] != "name=eth0,bridge="+DefaultBridge+",ip=dhcp" {
		t.Errorf("unexpected default netif: %+v", ctParams["netif"])
	}
}

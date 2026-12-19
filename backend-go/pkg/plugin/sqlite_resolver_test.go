package plugin_test

import (
	"database/sql"
	"path/filepath"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/plugin"
)

// createHostsDB builds a temporary hosts-cache database with the schema the
// SQLite node resolver queries.
func createHostsDB(t *testing.T) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if _, err := db.Exec(`PRAGMA journal_mode=WAL;
		CREATE TABLE hosts (
			id TEXT PRIMARY KEY,
			name TEXT,
			short_name TEXT,
			ip TEXT,
			port INTEGER,
			ssh_user TEXT,
			tailscale_ip TEXT,
			tailscale_host TEXT,
			vault_secret_id TEXT,
			node_json TEXT
		);`); err != nil {
		t.Fatalf("create hosts schema: %v", err)
	}

	insert := `INSERT INTO hosts (id, name, short_name, ip, port, ssh_user, tailscale_ip, tailscale_host, vault_secret_id, node_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	rows := [][]any{
		{"node-a", "alpha", "a-short", "10.0.0.5", 2222, "core", "", "", nil, `{"nodeType":"windows"}`},
		{"node-b", "beta", "b-short", "", 0, "", "100.64.0.9", "node-b.ts.net", "vault-1", ""},
		{"orphan", "orphan", "orphan-short", "", 0, "", "", "", nil, ""},
	}
	for _, row := range rows {
		if _, err := db.Exec(insert, row...); err != nil {
			t.Fatalf("insert %v: %v", row[0], err)
		}
	}
	return dbPath
}

func TestSQLiteNodeResolverWithTempDB(t *testing.T) {
	resolver, err := plugin.NewSQLiteNodeResolver(createHostsDB(t))
	if err != nil {
		t.Fatalf("NewSQLiteNodeResolver: %v", err)
	}

	// id, name and short_name all resolve to the same host.
	for _, lookup := range []string{"node-a", "alpha", "a-short"} {
		facts, ok, err := resolver.ResolveNode(lookup)
		if err != nil {
			t.Fatalf("ResolveNode(%q): %v", lookup, err)
		}
		if !ok {
			t.Fatalf("ResolveNode(%q) not found", lookup)
		}
		// Windows nodes default to the WinRM connection unless an explicit
		// plugin override pins another transport.
		if facts.NodeID != "node-a" || facts.HostRoute != "10.0.0.5" || facts.ActiveConnection != "connection/winrm" {
			t.Errorf("ResolveNode(%q) = %+v", lookup, facts)
		}
		if facts.OSFamily != "windows" || facts.Overrides["port"] != "2222" || facts.Overrides["user"] != "core" {
			t.Errorf("ResolveNode(%q) lost node json/column fields: %+v", lookup, facts)
		}
	}

	facts, ok, err := resolver.ResolveNode("node-b")
	if err != nil || !ok {
		t.Fatalf("ResolveNode(node-b) = %v, %v", ok, err)
	}
	if facts.HostRoute != "100.64.0.9" || facts.ActiveConnection != "connection/tailscale" || facts.Overrides["vaultSecretId"] != "vault-1" {
		t.Errorf("ResolveNode(node-b) = %+v", facts)
	}

	if _, ok, err := resolver.ResolveNode("missing"); err != nil || ok {
		t.Fatalf("ResolveNode(missing) = %v, %v; want false, nil", ok, err)
	}
	if _, _, err := resolver.ResolveNode("orphan"); err == nil {
		t.Fatal("expected an error for a node without a routable address")
	}

	if err := resolver.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, _, err := resolver.ResolveNode("node-a"); err == nil {
		t.Fatal("expected a query error after Close")
	}

	var zero plugin.SQLiteNodeResolver
	if err := zero.Close(); err != nil {
		t.Fatalf("zero-value Close = %v, want nil", err)
	}
}

func TestNewSQLiteNodeResolverMissingFile(t *testing.T) {
	if _, err := plugin.NewSQLiteNodeResolver(filepath.Join(t.TempDir(), "nope.sqlite")); err == nil {
		t.Fatal("expected an error for a missing database file")
	}
}

func TestNewAPIWithStore(t *testing.T) {
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts.sqlite"))
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	defer store.Close()

	if err := store.UpsertHost(hostcache.NodeRecord{
		ID:          "store-node",
		Name:        "store-node",
		ShortName:   "sn",
		IP:          "10.1.2.3",
		TailscaleIP: "100.64.1.1",
	}); err != nil {
		t.Fatalf("UpsertHost: %v", err)
	}

	settings, err := plugin.NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore: %v", err)
	}
	defer settings.Close()

	api := plugin.NewAPI(plugin.APIOptions{Store: store, SettingsStore: settings})
	if api.NodeResolver() == nil {
		t.Fatal("expected the store-backed node resolver to be wired")
	}
	facts, ok, err := api.NodeResolver().ResolveNode("sn")
	if err != nil || !ok {
		t.Fatalf("ResolveNode(sn) = %v, %v", ok, err)
	}
	if facts.NodeID != "store-node" || facts.HostRoute != "100.64.1.1" {
		t.Errorf("facts = %+v", facts)
	}

	if _, ok, err := api.NodeResolver().ResolveNode("absent"); err != nil || ok {
		t.Fatalf("ResolveNode(absent) = %v, %v; want false, nil", ok, err)
	}
}

func TestNewAPIAutoWiresSQLite(t *testing.T) {
	old := plugin.GlobalSettingsStore()
	t.Cleanup(func() { plugin.SetGlobalSettingsStore(old) })

	dbPath := createHostsDB(t)
	api := plugin.NewAPI(plugin.APIOptions{DBPath: dbPath})
	if api.NodeResolver() == nil || api.SettingsStore() == nil {
		t.Fatal("expected the SQLite node resolver and settings store to be auto-wired")
	}
	facts, ok, err := api.NodeResolver().ResolveNode("node-a")
	if err != nil || !ok || facts.NodeID != "node-a" {
		t.Fatalf("ResolveNode(node-a) = %+v, %v, %v", facts, ok, err)
	}
	if err := api.SettingsStore().Close(); err != nil {
		t.Fatalf("close settings store: %v", err)
	}
}

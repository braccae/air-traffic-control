package ansibleapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

// writeFakeGalaxy installs a stub ansible-galaxy in a fresh temp dir and returns
// that dir so tests can point PATH at it. Nothing here ever runs the real tool.
func writeFakeGalaxy(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "ansible-galaxy")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatalf("write fake ansible-galaxy: %v", err)
	}
	return dir
}

// isolateGalaxy points PATH at pathDir and ANSIBLE_VENV_PATH at an empty dir so
// resolveGalaxyBin has exactly the candidates the test intends.
func isolateGalaxy(t *testing.T, pathDir string) {
	t.Helper()
	t.Setenv("PATH", pathDir)
	t.Setenv("ANSIBLE_VENV_PATH", t.TempDir())
}

func openInventoryStore(t *testing.T) *hostcache.Store {
	t.Helper()
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("hostcache.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestBuildDynamicInventoryHostFallbacksAndGroups(t *testing.T) {
	store := openInventoryStore(t)

	// ShortName empty: the host ID falls back to Name, then to ID for the next
	// host. No TailscaleIP: the target falls back to IP. No SSHUser: core.
	if err := store.UpsertHost(hostcache.NodeRecord{
		NodeJSON: []byte(`{"id":"id-a","name":"named-a","ip":"10.0.0.5","status":"offline","tags":["tag:web","tag:web-1"]}`),
	}); err != nil {
		t.Fatalf("UpsertHost A: %v", err)
	}
	if err := store.UpsertHost(hostcache.NodeRecord{
		ID: "id-b", IP: "10.0.0.6", Status: "online",
	}); err != nil {
		t.Fatalf("UpsertHost B: %v", err)
	}
	// A chunk tag that no host tag created yet exercises the new-group branch.
	if err := store.UpsertTagChunk(hostcache.TagChunk{
		ID: "chunk-db", Tag: "tag:db", SSHUser: "apps", CreatedAt: 1,
	}); err != nil {
		t.Fatalf("UpsertTagChunk: %v", err)
	}
	if err := store.UpsertGroupVar("group_vars/all.json", `{"global_var":"test"}`); err != nil {
		t.Fatalf("UpsertGroupVar all: %v", err)
	}
	// A non-"all" group vars file for a group not present yet is materialised.
	if err := store.UpsertGroupVar("group_vars/web.yml", `{}`); err != nil {
		t.Fatalf("UpsertGroupVar web: %v", err)
	}

	inv, err := BuildDynamicInventory(store)
	if err != nil {
		t.Fatalf("BuildDynamicInventory: %v", err)
	}

	all := inv["all"].(map[string]any)
	hosts := all["hosts"].([]string)
	if len(hosts) != 2 || hosts[0] != "named-a" || hosts[1] != "id-b" {
		t.Fatalf("all.hosts = %v, want [named-a id-b]", hosts)
	}
	if got := all["vars"].(map[string]any)["global_var"]; got != "test" {
		t.Fatalf("all.vars.global_var = %v, want test", got)
	}

	hostvars := inv["_meta"].(map[string]any)["hostvars"].(map[string]any)
	hv := hostvars["named-a"].(map[string]any)
	if hv["ansible_host"] != "10.0.0.5" {
		t.Fatalf("ansible_host = %v, want the IP fallback 10.0.0.5", hv["ansible_host"])
	}
	if hv["ansible_user"] != "core" {
		t.Fatalf("ansible_user = %v, want core", hv["ansible_user"])
	}
	if hv["tailscale_online"] != false {
		t.Fatalf("tailscale_online = %v, want false for an offline host", hv["tailscale_online"])
	}

	// Tag "tag:web-1" is normalised to "tag_web_1"; the chunk group exists with
	// the SSH user in vars, and the status groups are populated.
	for _, group := range []string{"tag_web", "tag_web_1", "tag_db", "offline", "online", "web"} {
		if _, ok := inv[group]; !ok {
			t.Errorf("missing group %q in %v", group, inv)
		}
	}
	tagDB := inv["tag_db"].(map[string]any)
	if got := tagDB["vars"].(map[string]any)["ansible_user"]; got != "apps" {
		t.Fatalf("tag_db vars.ansible_user = %v, want apps", got)
	}
}

func TestBuildDynamicInventoryStoreError(t *testing.T) {
	store := openInventoryStore(t)
	// A row whose node_json cannot be decoded makes GetAllHosts fail.
	if _, err := store.SQLDB().Exec(`INSERT INTO hosts
		(id, name, short_name, group_name, ip, port, ssh_user, tailscale_ip, tailscale_host, status, node_json, updated_at)
		VALUES ('bad', 'bad', '', '', '', 22, '', '', '', 'offline', '{not-json', 0)`); err != nil {
		t.Fatalf("insert malformed host: %v", err)
	}

	if _, err := BuildDynamicInventory(store); err == nil || !strings.Contains(err.Error(), "failed to fetch hosts") {
		t.Fatalf("BuildDynamicInventory with a malformed host = %v, want a fetch-hosts error", err)
	}
}

func TestResolveGalaxyBinMissing(t *testing.T) {
	isolateGalaxy(t, t.TempDir())

	if bin, err := resolveGalaxyBin(t.TempDir()); err == nil || bin != "" {
		t.Fatalf("resolveGalaxyBin = %q, %v; want an empty path and an error", bin, err)
	}
}

func TestListGalaxyCollectionsParsesJSON(t *testing.T) {
	galaxyDir := writeFakeGalaxy(t, `if [ "$2" = "list" ] && [ "$3" = "--format" ]; then
  printf '%s' '{"/opt/collections":{"ansible.builtin":{"version":"2.15.0"},"ansible._core":{"version":"2.15.0"},"community.general":{"version":""}},"/home/dev/.ansible/collections":{"ansible.posix":{"version":"*"},"community.crypto":{"version":"2.0.0"}}}'
  exit 0
fi
exit 1`)
	isolateGalaxy(t, galaxyDir)

	items, err := ListGalaxyCollections(t.TempDir())
	if err != nil {
		t.Fatalf("ListGalaxyCollections: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("items = %v, want 3 collections (ansible.* filtered)", items)
	}
	want := []GalaxyCollectionItem{
		{Name: "ansible.posix", Version: "installed", Path: "/home/dev/.ansible/collections"},
		{Name: "community.crypto", Version: "2.0.0", Path: "/home/dev/.ansible/collections"},
		{Name: "community.general", Version: "installed", Path: "/opt/collections"},
	}
	for i := range want {
		if items[i] != want[i] {
			t.Errorf("items[%d] = %+v, want %+v", i, items[i], want[i])
		}
	}
}

func TestListGalaxyCollectionsTextFallback(t *testing.T) {
	galaxyDir := writeFakeGalaxy(t, `printf '%s\n' '# /home/dev/.ansible/collections/ansible_collections' 'Collection        Version' '----------------- -------' 'community.general 13.5.0' 'ansible.posix     1.5.4' 'ansible.builtin   2.15.0' 'ansible._core     2.15.0' 'single.name' 'bad..name         2.0' 'no-dot-here'
exit 0`)
	isolateGalaxy(t, galaxyDir)

	items, err := ListGalaxyCollections(t.TempDir())
	if err != nil {
		t.Fatalf("ListGalaxyCollections: %v", err)
	}
	got := map[string]GalaxyCollectionItem{}
	for _, item := range items {
		got[item.Name] = item
	}
	if len(got) != 3 {
		t.Fatalf("items = %v, want community.general, ansible.posix, single.name", items)
	}
	if item := got["community.general"]; item.Version != "13.5.0" || item.Path != "/home/dev/.ansible/collections/ansible_collections" {
		t.Errorf("community.general = %+v", item)
	}
	if item := got["ansible.posix"]; item.Version != "1.5.4" {
		t.Errorf("ansible.posix = %+v", item)
	}
	if item := got["single.name"]; item.Version != "installed" {
		t.Errorf("single.name = %+v, want the installed default", item)
	}
	if _, ok := got["ansible.builtin"]; ok {
		t.Error("ansible.builtin must be filtered out")
	}
	if _, ok := got["bad..name"]; ok {
		t.Error("an invalid collection name must be skipped")
	}
}

func TestListGalaxyCollectionsCommandFailure(t *testing.T) {
	galaxyDir := writeFakeGalaxy(t, `exit 1`)
	isolateGalaxy(t, galaxyDir)

	if items, err := ListGalaxyCollections(t.TempDir()); err == nil || len(items) != 0 {
		t.Fatalf("ListGalaxyCollections = %v, %v; want an empty slice and an error", items, err)
	}
}

func TestInstallGalaxyCollection(t *testing.T) {
	galaxyDir := writeFakeGalaxy(t, `if [ "$2" = "install" ]; then
  echo "installed $3"
  exit 0
fi
echo "unexpected args: $*" >&2
exit 9`)
	isolateGalaxy(t, galaxyDir)

	out, err := InstallGalaxyCollection(t.TempDir(), "community.general")
	if err != nil {
		t.Fatalf("InstallGalaxyCollection: %v", err)
	}
	if !strings.Contains(out, "installed community.general") {
		t.Fatalf("output = %q, want the stub install message", out)
	}
}

func TestInstallGalaxyCollectionFailureKeepsOutput(t *testing.T) {
	galaxyDir := writeFakeGalaxy(t, `echo "ERROR: boom" >&2
exit 2`)
	isolateGalaxy(t, galaxyDir)

	out, err := InstallGalaxyCollection(t.TempDir(), "community.general")
	if err == nil {
		t.Fatal("expected the failing stub to surface an error")
	}
	if !strings.Contains(out, "boom") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("out = %q, err = %v; both should carry the command output", out, err)
	}
}

func TestInstallGalaxyCollectionValidationAndMissingBinary(t *testing.T) {
	if _, err := InstallGalaxyCollection(t.TempDir(), "no-dot"); err == nil || !strings.Contains(err.Error(), "invalid collection name") {
		t.Fatalf("invalid name error = %v", err)
	}

	isolateGalaxy(t, t.TempDir())
	if _, err := InstallGalaxyCollection(t.TempDir(), "community.general"); err == nil || !strings.Contains(err.Error(), "ansible-galaxy executable not found") {
		t.Fatalf("missing binary error = %v", err)
	}
}

func TestRemoveGalaxyCollectionRejectsInvalidNames(t *testing.T) {
	for _, name := range []string{"no-dot", "ansible.builtin"} {
		if _, err := RemoveGalaxyCollection(t.TempDir(), name); err == nil {
			t.Errorf("RemoveGalaxyCollection(%q) succeeded, want an error", name)
		}
	}
}

func TestRemoveGalaxyCollectionNotInstalled(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ANSIBLE_VENV_PATH", t.TempDir())
	t.Setenv("PATH", t.TempDir())

	if _, err := RemoveGalaxyCollection(t.TempDir(), "community.general"); err == nil || !strings.Contains(err.Error(), "is not installed") {
		t.Fatalf("RemoveGalaxyCollection = %v, want a not-installed error", err)
	}
}

func TestRemoveGalaxyCollectionRemovesEveryBaseDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	venv := t.TempDir()
	t.Setenv("ANSIBLE_VENV_PATH", venv)
	galaxyPath := t.TempDir()
	galaxyDir := writeFakeGalaxy(t, `if [ "$2" = "list" ]; then
  printf '%s' '{"`+galaxyPath+`":{"community.general":{"version":"1.0.0"}}}'
  exit 0
fi
exit 1`)
	t.Setenv("PATH", galaxyDir)

	targets := []string{
		filepath.Join(galaxyPath, "community", "general"),
		filepath.Join(home, ".ansible", "collections", "ansible_collections", "community", "general"),
		filepath.Join(venv, "collections", "ansible_collections", "community", "general"),
	}
	for _, dir := range targets {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll %s: %v", dir, err)
		}
	}

	msg, err := RemoveGalaxyCollection(t.TempDir(), "  community.general  ")
	if err != nil {
		t.Fatalf("RemoveGalaxyCollection: %v", err)
	}
	for _, dir := range targets {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%s still exists (stat err %v)", dir, err)
		}
	}
	if !strings.Contains(msg, "Removed community.general") {
		t.Fatalf("message = %q", msg)
	}
}

func TestRemoveGalaxyCollectionSkipsNonDirectoryTarget(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	venv := t.TempDir()
	t.Setenv("ANSIBLE_VENV_PATH", venv)
	t.Setenv("PATH", t.TempDir())

	// A regular file at the collection path is not a collection directory.
	target := filepath.Join(venv, "collections", "ansible_collections", "community", "general")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(target, []byte("not a dir"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	if _, err := RemoveGalaxyCollection(t.TempDir(), "community.general"); err == nil || !strings.Contains(err.Error(), "is not installed") {
		t.Fatalf("RemoveGalaxyCollection = %v, want a not-installed error", err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("a non-directory target must be left alone: %v", err)
	}
}

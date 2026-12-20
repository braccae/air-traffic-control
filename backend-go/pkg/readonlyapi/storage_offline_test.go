package readonlyapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

// findmntCapacityColumns is the explicit -o list the storage probe must request.
// Without SIZE/USED/AVAIL/USE% the cached findmnt JSON carries no capacity, so
// alertsapi.evaluateStorage's mountUsagePercent skips every mount and disk_usage
// alerts can never fire. The UI mounts parser reads the same fields.
const findmntCapacityColumns = "-o TARGET,SOURCE,FSTYPE,OPTIONS,SIZE,USED,AVAIL,USE%"

// storageFixtureFindmnt is real findmnt -J -l output shape with the capacity
// columns present (G suffix and percent form included, as the alerts parser
// expects them).
const storageFixtureFindmnt = `{"filesystems":[` +
	`{"target":"/","source":"/dev/vda3","fstype":"xfs","options":"rw,relatime,seclabel","size":"127.7G","used":"118.9G","avail":"8.8G","use%":"93%"},` +
	`{"target":"/boot","source":"/dev/vda2","fstype":"ext4","options":"rw,relatime","size":"1G","used":"512M","avail":"488M","use%":"52%"}]}`

// storageFixture is a realistic multi-marker probe output: findmnt JSON first,
// then every section the handler splits on.
const storageFixture = storageFixtureFindmnt + `
===ZFS===
NAME        USED  AVAIL     REFER  MOUNTPOINT
tank/data  1.2T   800G      900G  /tank/data
===ZPOOL===
  pool: tank
 state: ONLINE
===ZPOOL_LIST===
tank	7.27T	3.14T	4.13T	43%	ONLINE
===BTRFS===
Label: none  uuid: abc123
	Total devices 1 FS bytes used 100.00GiB`

// TestStorageProbeRequestsCapacityColumns pins the one production change: the
// findmnt invocation asks for the capacity columns while keeping the fstype
// filter, stderr suppression and every marker the parser splits on.
func TestStorageProbeRequestsCapacityColumns(t *testing.T) {
	runner := &fakeRunner{fn: func(string) (string, error) { return "", nil }}
	api, _ := newHandlerAPI(t, runner)

	wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/storage"))

	cmds := runner.commands()
	if len(cmds) != 1 {
		t.Fatalf("storage probe ran %d commands, want 1", len(cmds))
	}
	for _, want := range []string{
		"findmnt -J -l -t ext4,xfs,btrfs,zfs,nfs,cifs,smb3",
		findmntCapacityColumns,
		"2>/dev/null || true",
		"===ZFS===", "===ZPOOL===", "===ZPOOL_LIST===", "===BTRFS===",
	} {
		if !strings.Contains(cmds[0], want) {
			t.Errorf("storage probe command is missing %q:\n%s", want, cmds[0])
		}
	}
}

// TestStorageSectionCachesFindmntCapacityFields serves a realistic fixture
// through the mux and reads the cached section back from the hostcache store
// (not only the HTTP envelope), pinning that size/used/avail/use% survive
// verbatim for the alert rule.
func TestStorageSectionCachesFindmntCapacityFields(t *testing.T) {
	runner := &fakeRunner{fn: func(string) (string, error) { return storageFixture, nil }}
	api, store := newHandlerAPI(t, runner)

	body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/storage"))
	if body["success"] != true || body["fromCache"] != false {
		t.Fatalf("live envelope = %v", body)
	}

	cached := cachedStorageSection(t, store)
	if got := cached["findmnt"]; got != storageFixtureFindmnt {
		t.Fatalf("cached findmnt = %q, want %q", got, storageFixtureFindmnt)
	}
	for _, want := range []string{
		`"size":"127.7G"`, `"used":"118.9G"`, `"avail":"8.8G"`, `"use%":"93%"`,
	} {
		if got, _ := cached["findmnt"].(string); !strings.Contains(got, want) {
			t.Errorf("cached findmnt lost %q: %s", want, got)
		}
	}
	if cached["zfsList"] != "NAME        USED  AVAIL     REFER  MOUNTPOINT\ntank/data  1.2T   800G      900G  /tank/data" {
		t.Errorf("cached zfsList = %q", cached["zfsList"])
	}
	if cached["zpoolList"] != "tank\t7.27T\t3.14T\t4.13T\t43%\tONLINE" {
		t.Errorf("cached zpoolList = %q", cached["zpoolList"])
	}
	if cached["btrfs"] != "Label: none  uuid: abc123\n\tTotal devices 1 FS bytes used 100.00GiB" {
		t.Errorf("cached btrfs = %q", cached["btrfs"])
	}
}

// TestStorageSectionCachesCapacityLessFindmnt keeps today's capacity-less
// findmnt shape working: the extra columns are additive and must never turn a
// probe into an error.
func TestStorageSectionCachesCapacityLessFindmnt(t *testing.T) {
	legacy := `{"filesystems":[{"target":"/","source":"/dev/vda3","fstype":"xfs","options":"rw,relatime"}]}
===ZFS===
NO_ZFS
===ZPOOL===
NO_ZPOOL
===ZPOOL_LIST===
NO_ZPOOL_LIST
===BTRFS===
NO_BTRFS`
	runner := &fakeRunner{fn: func(string) (string, error) { return legacy, nil }}
	api, store := newHandlerAPI(t, runner)

	body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/storage"))
	if body["success"] != true || body["fromCache"] != false {
		t.Fatalf("legacy envelope = %v", body)
	}

	cached := cachedStorageSection(t, store)
	if got := cached["findmnt"]; got != `{"filesystems":[{"target":"/","source":"/dev/vda3","fstype":"xfs","options":"rw,relatime"}]}` {
		t.Fatalf("legacy findmnt = %q", got)
	}
	if cached["zfsList"] != "NO_ZFS" || cached["btrfs"] != "NO_BTRFS" {
		t.Fatalf("legacy sections = %v", cached)
	}
}

// cachedStorageSection reads the persisted storage blob straight from the store.
func cachedStorageSection(t *testing.T, store *hostcache.Store) map[string]any {
	t.Helper()
	entry, ok, err := store.GetHostSection("node-1", "storage")
	if err != nil || !ok {
		t.Fatalf("storage section not cached: ok=%v err=%v", ok, err)
	}
	var cached map[string]any
	if err := json.Unmarshal(entry.DataJSON, &cached); err != nil {
		t.Fatalf("decode cached storage: %v", err)
	}
	return cached
}

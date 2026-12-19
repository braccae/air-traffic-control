package readonlyapi

import (
	"net/http"
	"testing"
)

// TestDisksParsingEdgeCases pins the lsblk projection branches: byte-size
// fallbacks, nil block devices, mountpoints arrays and the single mountpoint
// field.
func TestDisksParsingEdgeCases(t *testing.T) {
	if got := toInt64(""); got != 0 {
		t.Errorf("toInt64(empty) = %d", got)
	}
	if got := toInt64("1.5"); got != 1 {
		t.Errorf("toInt64(float) = %d", got)
	}
	if got := toInt64("abc"); got != 0 {
		t.Errorf("toInt64(bad) = %d", got)
	}

	lsblk := `{"blockdevices":[` +
		`{"name":"sda","size":100,"mountpoints":["/"," ","/data"],` +
		`"children":[{"name":"sda1","size":2048,"mountpoints":["/boot"]}]},` +
		`{"name":"sdb","size":2048,"mountpoint":"/mnt"}]}`
	runner := &fakeRunner{fn: func(string) (string, error) { return lsblk, nil }}
	api, _ := newHandlerAPI(t, runner)

	body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/disks"))
	disks, _ := body["disks"].([]any)
	if len(disks) != 2 {
		t.Fatalf("disks = %v", disks)
	}
	first, _ := disks[0].(map[string]any)
	if first["mountpoint"] != "/, /data" {
		t.Errorf("mounts join = %v", first["mountpoint"])
	}
	children, _ := first["children"].([]any)
	if len(children) != 1 {
		t.Fatalf("children = %v", children)
	}
	if child, _ := children[0].(map[string]any); child["mountpoint"] != "/boot" {
		t.Errorf("child mount = %v", child["mountpoint"])
	}
	if second, _ := disks[1].(map[string]any); second["mountpoint"] != "/mnt" {
		t.Errorf("single mount = %v", second["mountpoint"])
	}

	// No lsblk output at all: an empty (never nil) disk list.
	runner.fn = func(string) (string, error) { return "", nil }
	body = wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/disks?refresh=true"))
	if disks, ok := body["disks"].([]any); !ok || len(disks) != 0 {
		t.Fatalf("empty lsblk disks = %v", body["disks"])
	}
}

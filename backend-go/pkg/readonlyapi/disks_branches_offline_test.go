package readonlyapi

import (
	"encoding/json"
	"net/http"
	"testing"
)

// TestDisksChildSingleMountpoint pins the child branch that reads the singular
// `mountpoint` field when `mountpoints` is absent.
func TestDisksChildSingleMountpoint(t *testing.T) {
	lsblk := `{"blockdevices":[{"name":"sda","size":100,` +
		`"children":[{"name":"sda1","size":2048,"mountpoint":"/boot"}]}]}`
	runner := &fakeRunner{fn: func(string) (string, error) { return lsblk, nil }}
	api, _ := newHandlerAPI(t, runner)

	body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/disks?refresh=true"))
	disks, _ := body["disks"].([]any)
	if len(disks) != 1 {
		t.Fatalf("disks = %v", disks)
	}
	children, _ := disks[0].(map[string]any)["children"].([]any)
	if len(children) != 1 {
		t.Fatalf("children = %v", children)
	}
	if child, _ := children[0].(map[string]any); child["mountpoint"] != "/boot" {
		t.Errorf("child mountpoint = %v", child["mountpoint"])
	}
}

// TestDisksServesFreshSectionCache pins the early return when a fresh section
// row is also servable, so the probe is skipped entirely.
func TestDisksServesFreshSectionCache(t *testing.T) {
	api, store := newHandlerAPI(t, &fakeRunner{})
	if err := store.UpsertHostSection("node-1", "disks", json.RawMessage(`{"disks":[],"smartAvailable":false}`)); err != nil {
		t.Fatalf("seed section: %v", err)
	}

	body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/disks"))
	if body["fromCache"] != true {
		t.Fatalf("fromCache = %v, want true", body["fromCache"])
	}
}

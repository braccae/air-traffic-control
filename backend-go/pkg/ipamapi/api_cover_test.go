package ipamapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/ipam"
)

// requireErrorBody asserts the handler answered 500 with the standard error
// payload and that its message contains want.
func requireErrorBody(t *testing.T, rec *httptest.ResponseRecorder, want string) {
	t.Helper()
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET /api/ipam = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	if body["success"] != false {
		t.Fatalf("error payload = %+v", body)
	}
	msg, _ := body["error"].(string)
	if !strings.Contains(msg, want) {
		t.Fatalf("error = %q, want it to contain %q", msg, want)
	}
}

func TestSnapshotSectionReadErrors(t *testing.T) {
	t.Run("interfaces", func(t *testing.T) {
		api, store := newTestAPI(t)
		seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
		if _, err := store.SQLDB().Exec(`DROP TABLE host_section_cache`); err != nil {
			t.Fatalf("drop host_section_cache: %v", err)
		}

		rec, _ := getIPAM(t, api)
		requireErrorBody(t, rec, "read interfaces section for node-a")
	})

	t.Run("vms", func(t *testing.T) {
		api, store := newTestAPI(t)
		seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
		if err := store.UpsertHostSection("node-a", "interfaces", json.RawMessage(
			`{"interfaces":[{"name":"eth0","ip":"10.0.0.5/24"}]}`,
		)); err != nil {
			t.Fatalf("seed interfaces: %v", err)
		}
		if err := store.UpsertHostSection("node-a", "vms", json.RawMessage(
			`{"vms":[{"vmid":100,"name":"web"}]}`,
		)); err != nil {
			t.Fatalf("seed vms: %v", err)
		}

		// Keep the real rows but make the vms read fail: json() raises on the
		// invalid literal, and only the vms branch of the CASE evaluates it.
		for _, stmt := range []string{
			`ALTER TABLE host_section_cache RENAME TO host_section_cache_real`,
			`CREATE VIEW host_section_cache AS
			   SELECT host_id, section,
			          CASE WHEN section = 'vms' THEN json('broken') ELSE data_json END AS data_json,
			          updated_at
			   FROM host_section_cache_real`,
		} {
			if _, err := store.SQLDB().Exec(stmt); err != nil {
				t.Fatalf("inject vms read fault: %v", err)
			}
		}

		rec, _ := getIPAM(t, api)
		requireErrorBody(t, rec, "read vms section for node-a")
	})

	t.Run("containers", func(t *testing.T) {
		api, store := newTestAPI(t)
		seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
		if _, err := store.SQLDB().Exec(`DROP TABLE host_containers_cache`); err != nil {
			t.Fatalf("drop host_containers_cache: %v", err)
		}

		rec, _ := getIPAM(t, api)
		requireErrorBody(t, rec, "read containers for node-a")
	})
}

func TestIPAMMapReadsRootAndDockerContainers(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)

	hasDocker := true
	if err := store.UpsertHostContainers("node-a", hostcache.ContainersUpdate{
		RootContainersJSON:   json.RawMessage(`[{"id":"c1","name":"api","ip":"10.1.0.1"}]`),
		DockerContainersJSON: json.RawMessage(`[{"id":"d1","name":"worker","ip":"10.1.0.2"}]`),
		HasDocker:            &hasDocker,
	}); err != nil {
		t.Fatalf("seed containers: %v", err)
	}

	rec, body := getIPAM(t, api)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ipam = %d: %s", rec.Code, rec.Body.String())
	}

	want := map[string]string{"10.1.0.1": "api", "10.1.0.2": "worker"}
	found := map[string]bool{}
	for _, a := range body.Addresses {
		owner, ok := want[a.IP]
		if !ok || a.Source != ipam.SourceContainer {
			continue
		}
		if a.NodeID != "node-a" || a.Owner != owner {
			t.Fatalf("container address %s = %+v, want node-a owner %q", a.IP, a, owner)
		}
		found[a.IP] = true
	}
	if len(found) != len(want) {
		t.Fatalf("container addresses found = %v, want both root and docker lists: %+v", found, body.Addresses)
	}
}

func TestDecodersRejectNilBlobs(t *testing.T) {
	if got := decodeInterfaces("n", nil); got != nil {
		t.Fatalf("decodeInterfaces(nil) = %+v, want nil", got)
	}
	if got := decodeVMs("n", nil); got != nil {
		t.Fatalf("decodeVMs(nil) = %+v, want nil", got)
	}
	if got := decodeContainers("n", nil); got != nil {
		t.Fatalf("decodeContainers(nil) = %+v, want nil", got)
	}
}

func TestDecodeInterfacesFallsBackToBareArray(t *testing.T) {
	// Valid JSON without an interfaces list falls through to the array decode,
	// which fails for an object: no entries, no error.
	for _, raw := range []string{`{}`, `{"interfaces":null}`} {
		if got := decodeInterfaces("n", json.RawMessage(raw)); got != nil {
			t.Fatalf("decodeInterfaces(%s) = %+v, want nil", raw, got)
		}
	}

	got := decodeInterfaces("n", json.RawMessage(`[{"name":"eth0","ip":"10.0.0.1/24"}]`))
	if len(got) != 1 || got[0].NodeID != "n" || got[0].Name != "eth0" {
		t.Fatalf("decodeInterfaces(bare array) = %+v", got)
	}
}

func TestDecodeVMsFallsBackToBareArray(t *testing.T) {
	got := decodeVMs("n", json.RawMessage(`[{"vmid":100,"name":"web"}]`))
	if len(got) != 1 || got[0].NodeID != "n" || got[0].VMID != 100 || got[0].Name != "web" {
		t.Fatalf("decodeVMs(bare array) = %+v", got)
	}
}

func TestDecodeContainersRejectsObject(t *testing.T) {
	if got := decodeContainers("n", json.RawMessage(`{"containers":[]}`)); got != nil {
		t.Fatalf("decodeContainers(object) = %+v, want nil", got)
	}

	got := decodeContainers("n", json.RawMessage(`[{"id":"c1","name":"api"}]`))
	if len(got) != 1 || got[0].NodeID != "n" || got[0].Name != "api" {
		t.Fatalf("decodeContainers(array) = %+v", got)
	}
}

// TestSnapshotEmptyNodeJSONFailsInGetAllHosts pins the Snapshot ceiling: the
// len(h.NodeJSON) > 0 guard (api.go:59) can never be false once GetAllHosts
// succeeds, because GetAllHosts itself rejects an empty node_json blob
// (hostcache/store.go:311). An empty blob therefore surfaces as "read hosts".
func TestSnapshotEmptyNodeJSONFailsInGetAllHosts(t *testing.T) {
	api, store := newTestAPI(t)

	if _, err := store.SQLDB().Exec(`
		INSERT INTO hosts (
			id, name, short_name, group_name, ip, port, ssh_user,
			tailscale_ip, tailscale_host, status, sort_order, vault_secret_id, node_json, updated_at
		) VALUES ('node-empty', 'empty', '', '', '', 22, 'core', '', '', '', 0, NULL, '', 0)`); err != nil {
		t.Fatalf("insert empty node_json host: %v", err)
	}

	rec, _ := getIPAM(t, api)
	requireErrorBody(t, rec, "read hosts")
}

package rcloneapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

func TestNewAPIActorResolution(t *testing.T) {
	for _, tc := range []struct {
		name, sudoUser, user, explicit, want string
	}{
		{"explicit actor wins", "root", "alice", "chosen", "chosen"},
		{"sudo user", "root", "alice", "", "root"},
		{"login user", "", "alice", "", "alice"},
		{"fallback", "", "", "", "atc-coordinator"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SUDO_USER", tc.sudoUser)
			t.Setenv("USER", tc.user)
			api, err := NewAPI(Options{DefaultActor: tc.explicit})
			if err != nil {
				t.Fatalf("NewAPI: %v", err)
			}
			if api.defaultActor != tc.want {
				t.Fatalf("defaultActor = %q, want %q", api.defaultActor, tc.want)
			}
		})
	}
}

func TestHandleRemotesCreateSecretFlow(t *testing.T) {
	clearVaultEnv(t)
	installFakeAnsibleVault(t, fakeVaultScript)
	api, store, _, _ := setupTestRcloneAPI(t)
	var events []map[string]any
	api.broadcast = func(ev map[string]any) { events = append(events, ev) }
	mux := newTestMux(t, api)

	rec := doRequest(mux, http.MethodPost, "/api/rclone/remotes",
		`{"name":"s3-backup","provider":"s3","password":"pw","fields":{"access_key_id":"deadbeef","secret_access_key":"cafebabe","endpoint":"https://s3.example"}}`)
	expectStatus(t, rec, http.StatusOK)
	if len(events) != 1 || events[0]["type"] != "rclone_remotes_updated" {
		t.Fatalf("broadcast events = %v", events)
	}

	rem, found, err := store.GetRcloneRemoteByName("s3-backup")
	if err != nil || !found {
		t.Fatalf("created remote not found: %v", err)
	}
	var cfg map[string]string
	_ = json.Unmarshal([]byte(rem.ConfigJSON), &cfg)
	if cfg["access_key_id"] != "vault:rclone_s3_backup_access_key_id" ||
		cfg["secret_access_key"] != "vault:rclone_s3_backup_secret_access_key" ||
		cfg["endpoint"] != "https://s3.example" {
		t.Fatalf("stored config = %v", cfg)
	}
	for _, name := range []string{"rclone_s3_backup_access_key_id", "rclone_s3_backup_secret_access_key"} {
		if _, found, _ := store.GetVaultVariable(name); !found {
			t.Fatalf("vault variable %s was not stored", name)
		}
	}

	if err := store.UpsertRcloneMount(hostcache.RcloneMount{
		NodeID: "node-1", RemoteID: rem.ID, RemoteName: "s3-backup", MountTarget: "/mnt/s3", Policy: "systemd-mount",
	}); err != nil {
		t.Fatalf("seed mount: %v", err)
	}

	rec = doRequest(mux, http.MethodPost, "/api/rclone/remotes",
		fmt.Sprintf(`{"id":%q,"name":"s3-renamed","provider":"s3","password":"pw","fields":{"access_key_id":"•••••••• (vault: old)","secret_access_key":"  ","region":"us-east-2"}}`, rem.ID))
	expectStatus(t, rec, http.StatusOK)

	updated, found, _ := store.GetRcloneRemote(rem.ID)
	if !found || updated.Name != "s3-renamed" || updated.CreatedAt != rem.CreatedAt {
		t.Fatalf("updated remote = %+v, found=%v", updated, found)
	}
	cfg = nil
	_ = json.Unmarshal([]byte(updated.ConfigJSON), &cfg)
	if cfg["access_key_id"] != "vault:rclone_s3_renamed_access_key_id" ||
		cfg["secret_access_key"] != "vault:rclone_s3_renamed_secret_access_key" ||
		cfg["region"] != "us-east-2" || cfg["endpoint"] != "https://s3.example" {
		t.Fatalf("updated config = %v", cfg)
	}
	mounts, _ := store.GetRcloneMounts("node-1")
	if len(mounts) != 1 || mounts[0].RemoteName != "s3-renamed" {
		t.Fatalf("mounts after rename = %+v", mounts)
	}
}

func TestHandleRemotesCreateBranches(t *testing.T) {
	t.Run("vault reference is stored verbatim", func(t *testing.T) {
		clearVaultEnv(t)
		installFakeAnsibleVault(t, fakeVaultScript)
		api, store, _, _ := setupTestRcloneAPI(t)
		mux := newTestMux(t, api)

		rec := doRequest(mux, http.MethodPost, "/api/rclone/remotes",
			`{"name":"ext","provider":"s3","password":"pw","fields":{"access_key_id":"vault:external_var","secret_access_key":"cafebabe"}}`)
		expectStatus(t, rec, http.StatusOK)
		rem, _, _ := store.GetRcloneRemoteByName("ext")
		var cfg map[string]string
		_ = json.Unmarshal([]byte(rem.ConfigJSON), &cfg)
		if cfg["access_key_id"] != "vault:external_var" {
			t.Fatalf("config = %v, want external vault reference preserved", cfg)
		}
	})

	t.Run("encryption failure", func(t *testing.T) {
		installFakeAnsibleVault(t, `exit 1`)
		api, _, _, _ := setupTestRcloneAPI(t)
		mux := newTestMux(t, api)
		rec := doRequest(mux, http.MethodPost, "/api/rclone/remotes",
			`{"name":"broken","provider":"s3","password":"pw","fields":{"access_key_id":"a","secret_access_key":"b"}}`)
		expectStatus(t, rec, http.StatusBadRequest)
	})

	t.Run("vault store failure", func(t *testing.T) {
		installFakeAnsibleVault(t, fakeVaultScript)
		api, store, _, _ := setupTestRcloneAPI(t)
		mux := newTestMux(t, api)
		_ = store.SQLDB().Close()
		rec := doRequest(mux, http.MethodPost, "/api/rclone/remotes",
			`{"name":"broken","provider":"s3","password":"pw","fields":{"access_key_id":"a","secret_access_key":"b"}}`)
		expectStatus(t, rec, http.StatusInternalServerError)
	})

	t.Run("remote store failure", func(t *testing.T) {
		api, store, _, _ := setupTestRcloneAPI(t)
		mux := newTestMux(t, api)
		_ = store.SQLDB().Close()
		rec := doRequest(mux, http.MethodPost, "/api/rclone/remotes", `{"name":"loc","provider":"local"}`)
		expectStatus(t, rec, http.StatusInternalServerError)
	})

	t.Run("list failure", func(t *testing.T) {
		api, store, _, _ := setupTestRcloneAPI(t)
		mux := newTestMux(t, api)
		_ = store.SQLDB().Close()
		rec := doRequest(mux, http.MethodGet, "/api/rclone/remotes", "")
		expectStatus(t, rec, http.StatusInternalServerError)
	})
}

func TestHandleRemotesVerify(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		installFakeBinary(t, "rclone", `printf 'bucket\n'`)
		api, _, _, _ := setupTestRcloneAPI(t)
		mux := newTestMux(t, api)
		rec := doRequest(mux, http.MethodPost, "/api/rclone/remotes", `{"name":"v","provider":"local","verify":true}`)
		expectStatus(t, rec, http.StatusOK)
	})

	t.Run("failure returns verification payload", func(t *testing.T) {
		installFakeBinary(t, "rclone", `echo "connection refused" >&2; exit 2`)
		api, _, _, _ := setupTestRcloneAPI(t)
		mux := newTestMux(t, api)
		rec := doRequest(mux, http.MethodPost, "/api/rclone/remotes", `{"name":"v","provider":"local","verify":true}`)
		expectStatus(t, rec, http.StatusBadRequest)
		body := decodeBody(t, rec)
		verification, _ := body["verification"].(map[string]any)
		if body["success"] != false || !strings.Contains(fmt.Sprint(body["error"]), "connection refused") ||
			verification["ok"] != false {
			t.Fatalf("verification failure body = %v", body)
		}
	})
}

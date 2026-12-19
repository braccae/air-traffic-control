package rcloneapi

import (
	"net/http"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

// TestHandleRemotesUpsertByNameWithoutID covers the branches that only run when
// a POST omits the remote ID but a remote with the same sanitized name already
// exists: the by-name lookup and the reuse of the existing ID.
func TestHandleRemotesUpsertByNameWithoutID(t *testing.T) {
	api, store, _, _ := setupTestRcloneAPI(t)
	mux := newTestMux(t, api)

	seeded := hostcache.RcloneRemote{
		ID:         "r-seeded",
		Name:       "seeded",
		Provider:   "local",
		Type:       "local",
		ConfigJSON: `{}`,
		CreatedAt:  1234,
		UpdatedAt:  1234,
	}
	if err := store.UpsertRcloneRemote(seeded); err != nil {
		t.Fatalf("seed remote: %v", err)
	}

	rec := doRequest(mux, http.MethodPost, "/api/rclone/remotes", `{"name":"seeded","provider":"local"}`)
	expectStatus(t, rec, http.StatusOK)
	body := decodeBody(t, rec)
	remote, _ := body["remote"].(map[string]any)
	if body["success"] != true || remote["id"] != "r-seeded" {
		t.Fatalf("upsert by name = %+v, want the existing remote ID r-seeded", body)
	}
	if remote["createdAt"] != float64(1234) {
		t.Fatalf("createdAt = %v, want the seeded creation time 1234", remote["createdAt"])
	}
	if remotes, _ := store.GetAllRcloneRemotes(); len(remotes) != 1 {
		t.Fatalf("remotes after upsert = %d, want the existing record updated in place", len(remotes))
	}
}

// TestHandleRemoteSubtreeDeleteEmitsRemainingRemotes covers the response tail
// of a successful DELETE: when other remotes remain, their views are included
// in the broadcast event.
func TestHandleRemoteSubtreeDeleteEmitsRemainingRemotes(t *testing.T) {
	api, store, _, _ := setupTestRcloneAPI(t)
	var events []map[string]any
	api.broadcast = func(ev map[string]any) { events = append(events, ev) }
	mux := newTestMux(t, api)

	for _, r := range []hostcache.RcloneRemote{
		{ID: "r-del", Name: "del", Provider: "local", Type: "local", ConfigJSON: `{}`},
		{ID: "r-keep", Name: "keep", Provider: "local", Type: "local", ConfigJSON: `{}`},
	} {
		if err := store.UpsertRcloneRemote(r); err != nil {
			t.Fatalf("seed remote %s: %v", r.ID, err)
		}
	}

	rec := doRequest(mux, http.MethodDelete, "/api/rclone/remotes/r-del", "")
	expectStatus(t, rec, http.StatusOK)
	if decodeBody(t, rec)["deleted"] != true {
		t.Fatal("expected deleted:true")
	}
	if len(events) != 1 || events[0]["type"] != "rclone_remotes_updated" {
		t.Fatalf("broadcast events = %v, want one rclone_remotes_updated event", events)
	}
	views, _ := events[0]["remotes"].([]RemoteView)
	if len(views) != 1 || views[0].ID != "r-keep" {
		t.Fatalf("remaining remote views = %+v, want only r-keep", views)
	}
}

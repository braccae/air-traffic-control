package kubernetesapi

// Residual coverage for the arms ordinary input cannot reach.
//
// upgrade.go's `state.NodesAhead++` arm used to be a proven ceiling: the target
// was the maximum observed version, so no node could compare above it. The
// target can now come from a cached system-upgrade-controller Plan whose
// intended version is lower than a node's kubelet version, so the arm is
// reachable and covered by TestBuildUpgradeState ("plan target lower than a
// node makes it ahead"). The cases below remain genuinely residual.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// TestOverviewSectionReadErrorIsReported breaks only the section table so the
// hosts read succeeds and Snapshot reaches the section read inside the loop.
func TestOverviewSectionReadErrorIsReported(t *testing.T) {
	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{"serverVersion":"v1.29.4"}`)

	// Honest fault injection through the public handle: the hosts table stays
	// readable, only host_section_cache disappears.
	if _, err := store.SQLDB().Exec(`ALTER TABLE host_section_cache RENAME TO host_section_cache_backup`); err != nil {
		t.Fatalf("rename section table: %v", err)
	}

	rec, _ := getOverview(t, api)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET /api/kubernetes with a broken section table = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	var body overviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	if body.Success || !strings.Contains(body.Error, "read kubernetes section for node-a") {
		t.Fatalf("error payload = %+v, want a section read error for node-a", body)
	}
}

// TestNormalizeWorkloadsSortsByNameWithinKindAndNamespace covers the Name
// tie-break: the comparator only reaches it when Kind and Namespace are equal.
func TestNormalizeWorkloadsSortsByNameWithinKindAndNamespace(t *testing.T) {
	got := normalizeWorkloads([]cachedWorkload{
		{Kind: "Deployment", Namespace: "apps", Name: "b"},
		{Kind: "Deployment", Namespace: "apps", Name: "a"},
	})
	if len(got) != 2 || got[0].Name != "a" || got[1].Name != "b" {
		t.Fatalf("normalizeWorkloads = %+v, want a before b", got)
	}
}

package kubernetesapi

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestOverviewUpgradePlans seeds the system-upgrade-controller plans and
// checks they surface per host and in the totals, normalized and sorted.
func TestOverviewUpgradePlans(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{
		"serverVersion":"v1.29.4+k3s1",
		"upgradePlans":[
			{"name":"k3s-server","namespace":"system-upgrade","concurrency":2,"version":"v1.30.1+k3s1","latestVersion":"v1.29.4+k3s1","latestHash":"sha256:aaaa","complete":true},
			{"name":"k3s-agent","namespace":"system-upgrade","concurrency":0},
			{"name":"  ","namespace":"system-upgrade"}
		]
	}`)

	rec, body := getOverview(t, api)
	if rec.Code != 200 {
		t.Fatalf("GET /api/kubernetes = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Hosts) != 1 {
		t.Fatalf("hosts = %+v, want 1", body.Hosts)
	}
	plans := body.Hosts[0].UpgradePlans
	if len(plans) != 2 {
		t.Fatalf("upgradePlans = %+v, want the nameless entry dropped", plans)
	}
	if plans[0].Name != "k3s-agent" || plans[1].Name != "k3s-server" {
		t.Fatalf("upgradePlans not sorted: %+v", plans)
	}
	if plans[0].Concurrency != 1 {
		t.Errorf("agent concurrency = %d, want the default 1", plans[0].Concurrency)
	}
	if !plans[1].Complete || plans[1].LatestHash != "sha256:aaaa" || plans[1].Version != "v1.30.1+k3s1" {
		t.Errorf("server plan = %+v", plans[1])
	}
	if body.Totals.UpgradePlans != 2 {
		t.Errorf("totals.upgradePlans = %d, want 2", body.Totals.UpgradePlans)
	}
}

// TestOverviewUpgradePlansAbsentKey checks the absent key decodes to an empty,
// non-nil slice instead of a nil panic.
func TestOverviewUpgradePlansAbsentKey(t *testing.T) {
	out, warnings := decodeSection(json.RawMessage(`{"serverVersion":"v1.29.4"}`))
	if len(warnings) != 0 {
		t.Fatalf("warnings = %+v", warnings)
	}
	if out.UpgradePlans == nil || len(out.UpgradePlans) != 0 {
		t.Fatalf("upgradePlans = %+v, want an empty non-nil slice", out.UpgradePlans)
	}

	api, store := newTestAPI(t)
	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{"serverVersion":"v1.29.4"}`)
	_, body := getOverview(t, api)
	if body.Hosts[0].UpgradePlans == nil || len(body.Hosts[0].UpgradePlans) != 0 {
		t.Fatalf("host upgradePlans = %+v, want an empty slice", body.Hosts[0].UpgradePlans)
	}
	if body.Totals.UpgradePlans != 0 {
		t.Fatalf("totals.upgradePlans = %d, want 0", body.Totals.UpgradePlans)
	}
}

// TestOverviewUpgradePlansMalformedKey checks a wrong-typed key only adds a
// per-host warning and keeps the rest of the section.
func TestOverviewUpgradePlansMalformedKey(t *testing.T) {
	api, store := newTestAPI(t)

	seedHost(t, store, `{"id":"node-a","name":"alpha"}`)
	seedSection(t, store, "node-a", `{"serverVersion":"v1.29.4","nodes":[{"name":"n1","ready":true}],"upgradePlans":"nope"}`)

	rec, body := getOverview(t, api)
	if rec.Code != 200 {
		t.Fatalf("GET /api/kubernetes = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if len(body.Hosts) != 1 {
		t.Fatalf("hosts = %+v", body.Hosts)
	}
	host := body.Hosts[0]
	if host.ServerVersion != "v1.29.4" || len(host.Nodes) != 1 {
		t.Errorf("partial host = %+v, want the good fields kept", host)
	}
	if host.UpgradePlans == nil || len(host.UpgradePlans) != 0 {
		t.Errorf("upgradePlans = %+v, want an empty slice", host.UpgradePlans)
	}
	if len(host.Warnings) != 1 || !strings.HasPrefix(host.Warnings[0], "upgradePlans:") {
		t.Errorf("warnings = %+v, want one upgradePlans warning", host.Warnings)
	}
}

// TestNormalizePlansSortsByNameWithinNamespace covers the Name tie-break: the
// comparator only reaches it when the namespaces are equal.
func TestNormalizePlansSortsByNameWithinNamespace(t *testing.T) {
	got := normalizePlans([]cachedPlan{
		{Name: "b", Namespace: "ns"},
		{Name: "a", Namespace: "ns"},
		{Name: "z", Namespace: ""},
	})
	if len(got) != 3 || got[0].Name != "z" || got[1].Name != "a" || got[2].Name != "b" {
		t.Fatalf("normalizePlans = %+v, want z, a, b", got)
	}
}

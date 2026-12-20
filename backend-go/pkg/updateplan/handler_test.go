package updateplan

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

// newTestHandler opens a real SQLite host cache in a temp dir and returns a
// handler with a frozen clock.
func newTestHandler(t *testing.T) (*Handler, *hostcache.Store) {
	t.Helper()
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("open host cache: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	handler, err := NewHandler(HandlerOptions{
		Store: store,
		Now:   func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	return handler, store
}

// seedHost inserts one inventory host.
func seedHost(t *testing.T, store *hostcache.Store, id, name string) {
	t.Helper()
	if err := store.UpsertHost(hostcache.NodeRecord{ID: id, Name: name, SSHUser: "core", Port: 22}); err != nil {
		t.Fatalf("seed host %s: %v", id, err)
	}
}

// seedSection stores a raw section payload for a host.
func seedSection(t *testing.T, store *hostcache.Store, hostID, section, payload string) {
	t.Helper()
	if err := store.UpsertHostSection(hostID, section, json.RawMessage(payload)); err != nil {
		t.Fatalf("seed section %s/%s: %v", hostID, section, err)
	}
}

// doPlan performs a GET against the handler and returns the recorder.
func doPlan(t *testing.T, handler *Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	handler.HandlePlan(rec, req)
	return rec
}

// decodePlan decodes a successful plan response.
func decodePlan(t *testing.T, rec *httptest.ResponseRecorder) Plan {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	var plan Plan
	if err := json.Unmarshal(rec.Body.Bytes(), &plan); err != nil {
		t.Fatalf("decode plan: %v; body: %s", err, rec.Body.String())
	}
	return plan
}

func TestNewHandlerRequiresStore(t *testing.T) {
	if _, err := NewHandler(HandlerOptions{}); err == nil {
		t.Fatal("expected an error without a store")
	}
}

func TestHandlePlanEmptyInventory(t *testing.T) {
	handler, _ := newTestHandler(t)
	plan := decodePlan(t, doPlan(t, handler, "/api/updates/plan"))

	if len(plan.Hosts) != 0 {
		t.Errorf("hosts = %v, want none", plan.Hosts)
	}
	if plan.Totals != (Totals{}) {
		t.Errorf("totals = %+v, want zero", plan.Totals)
	}
	if plan.OverallRisk != RiskLow {
		t.Errorf("overall risk = %q, want low", plan.OverallRisk)
	}
	if plan.GeneratedAt != "2026-01-02T03:04:05Z" {
		t.Errorf("generatedAt = %q, want the injected clock", plan.GeneratedAt)
	}
}

func TestHandlePlanHealthyHost(t *testing.T) {
	handler, store := newTestHandler(t)
	seedHost(t, store, "h1", "alpha")
	seedSection(t, store, "h1", "packages", `{"manager":"apt","isImmutable":false,"updates":[],"updatesCount":0,"rebootRequired":false}`)

	plan := decodePlan(t, doPlan(t, handler, "/api/updates/plan"))
	if len(plan.Hosts) != 1 {
		t.Fatalf("hosts = %d, want 1", len(plan.Hosts))
	}
	host := plan.Hosts[0]
	if host.HostID != "h1" || host.Hostname != "alpha" || host.Manager != "apt" {
		t.Errorf("host = %+v", host)
	}
	if host.Risk != RiskLow {
		t.Errorf("risk = %q, want low", host.Risk)
	}
	if len(host.Blockers) != 0 {
		t.Errorf("blockers = %v, want none", host.Blockers)
	}
	if len(host.Steps) != 1 || host.Steps[0].Kind != StepVerify {
		t.Errorf("steps = %+v, want a single verify step", host.Steps)
	}
}

func TestHandlePlanMalformedSectionIsPerHostBlocker(t *testing.T) {
	handler, store := newTestHandler(t)
	seedHost(t, store, "h1", "alpha")
	seedSection(t, store, "h1", "packages", `{"updates":`)

	plan := decodePlan(t, doPlan(t, handler, "/api/updates/plan"))
	if len(plan.Hosts) != 1 {
		t.Fatalf("hosts = %d, want 1", len(plan.Hosts))
	}
	host := plan.Hosts[0]
	if len(host.Blockers) != 1 || host.Blockers[0] != "no cached package data for this host" {
		t.Errorf("blockers = %v, want the no-data blocker", host.Blockers)
	}
	if len(host.Steps) != 0 {
		t.Errorf("steps = %+v, want none", host.Steps)
	}
	if plan.Totals.BlockedHosts != 1 {
		t.Errorf("blocked hosts = %d, want 1", plan.Totals.BlockedHosts)
	}
}

func TestHandlePlanMissingSectionIsPerHostBlocker(t *testing.T) {
	handler, store := newTestHandler(t)
	seedHost(t, store, "h1", "alpha")

	plan := decodePlan(t, doPlan(t, handler, "/api/updates/plan"))
	if len(plan.Hosts) != 1 || len(plan.Hosts[0].Blockers) != 1 {
		t.Fatalf("plan = %+v, want one blocked host", plan.Hosts)
	}
}

func TestHandlePlanPartialPayloadDoesNotFail(t *testing.T) {
	handler, store := newTestHandler(t)
	seedHost(t, store, "h1", "alpha")
	seedSection(t, store, "h1", "packages", `{"manager":"dnf"}`)

	plan := decodePlan(t, doPlan(t, handler, "/api/updates/plan"))
	if len(plan.Hosts) != 1 {
		t.Fatalf("hosts = %d, want 1", len(plan.Hosts))
	}
	if plan.Hosts[0].Manager != "dnf" {
		t.Errorf("manager = %q, want dnf", plan.Hosts[0].Manager)
	}
	if len(plan.Hosts[0].Blockers) != 0 {
		t.Errorf("blockers = %v, want none for a decodable partial payload", plan.Hosts[0].Blockers)
	}
}

func TestHandlePlanLegacyPackageSection(t *testing.T) {
	handler, store := newTestHandler(t)
	seedHost(t, store, "h1", "alpha")
	seedSection(t, store, "h1", "package", `{"manager":"apk","updates":[{"name":"musl","newVersion":"1.2.5"}],"rebootRequired":false}`)

	plan := decodePlan(t, doPlan(t, handler, "/api/updates/plan"))
	if len(plan.Hosts) != 1 {
		t.Fatalf("hosts = %d, want 1", len(plan.Hosts))
	}
	host := plan.Hosts[0]
	if host.Manager != "apk" || host.Risk != RiskMedium {
		t.Errorf("host = %+v, want medium-risk apk host", host)
	}
	if len(host.Steps) < 2 || host.Steps[0].Kind != StepUpdate {
		t.Errorf("steps = %+v, want an update first", host.Steps)
	}
}

func TestHandlePlanMultipleHostsOrderedDeterministically(t *testing.T) {
	handler, store := newTestHandler(t)
	seedHost(t, store, "h-bravo", "bravo")
	seedHost(t, store, "h-alpha", "alpha")
	seedHost(t, store, "h-charlie", "charlie")
	seedSection(t, store, "h-bravo", "packages", `{"manager":"apt","updates":[{"name":"openssl","security":true}]}`)
	seedSection(t, store, "h-alpha", "packages", `{"manager":"apt","updates":[{"name":"curl"}]}`)
	// charlie has no cached section at all.

	first := doPlan(t, handler, "/api/updates/plan")
	second := doPlan(t, handler, "/api/updates/plan")
	if !bytes.Equal(first.Body.Bytes(), second.Body.Bytes()) {
		t.Fatalf("two identical requests produced different bodies:\n%s\n%s", first.Body.String(), second.Body.String())
	}

	plan := decodePlan(t, first)
	want := []string{"bravo", "alpha", "charlie"}
	if len(plan.Hosts) != len(want) {
		t.Fatalf("hosts = %d, want %d", len(plan.Hosts), len(want))
	}
	for i, hostname := range want {
		if plan.Hosts[i].Hostname != hostname {
			t.Errorf("hosts[%d] = %q, want %q", i, plan.Hosts[i].Hostname, hostname)
		}
	}
	if plan.OverallRisk != RiskHigh {
		t.Errorf("overall risk = %q, want high", plan.OverallRisk)
	}
}

func TestHandlePlanWorkloadsAndDrainQuery(t *testing.T) {
	handler, store := newTestHandler(t)
	seedHost(t, store, "h1", "alpha")
	seedSection(t, store, "h1", "packages", `{"manager":"apt","updates":[{"name":"curl"}]}`)
	if err := store.UpsertHostContainers("h1", hostcache.ContainersUpdate{
		RootContainersJSON: json.RawMessage(`[{"id":"c1"},{"id":"c2"}]`),
		RootPodsJSON:       json.RawMessage(`[{"id":"p1"}]`),
	}); err != nil {
		t.Fatalf("seed containers: %v", err)
	}

	plan := decodePlan(t, doPlan(t, handler, "/api/updates/plan"))
	if len(plan.Hosts) != 1 {
		t.Fatalf("hosts = %d, want 1", len(plan.Hosts))
	}
	if plan.Hosts[0].Steps[0].Kind != StepDrain {
		t.Errorf("steps = %+v, want a drain first", plan.Hosts[0].Steps)
	}
	if plan.Totals.Drains != 1 {
		t.Errorf("drains = %d, want 1", plan.Totals.Drains)
	}

	disabled := decodePlan(t, doPlan(t, handler, "/api/updates/plan?drain=false"))
	if len(disabled.Hosts) != 1 {
		t.Fatalf("hosts = %d, want 1", len(disabled.Hosts))
	}
	for _, step := range disabled.Hosts[0].Steps {
		if step.Kind == StepDrain {
			t.Errorf("drain step present despite drain=false: %+v", disabled.Hosts[0].Steps)
		}
	}
}

func TestHandlePlanRpmOstreeStagedDeployment(t *testing.T) {
	handler, store := newTestHandler(t)
	seedHost(t, store, "h1", "alpha")
	seedSection(t, store, "h1", "packages", `{"manager":"rpm-ostree","isImmutable":true,"pendingDeployment":true,"stagedOrigin":"fedora-coreos","stagedVersion":"41.20260101.0"}`)

	plan := decodePlan(t, doPlan(t, handler, "/api/updates/plan"))
	if len(plan.Hosts) != 1 {
		t.Fatalf("hosts = %d, want 1", len(plan.Hosts))
	}
	host := plan.Hosts[0]
	if host.Risk != RiskHigh {
		t.Errorf("risk = %q, want high", host.Risk)
	}
	kinds := stepKinds(host)
	want := []StepKind{StepUpdate, StepReboot, StepVerify}
	if !equalKinds(kinds, want) {
		t.Errorf("steps = %v, want %v", kinds, want)
	}
}

func TestHandlePlanUnknownManagerWarns(t *testing.T) {
	handler, store := newTestHandler(t)
	seedHost(t, store, "h1", "alpha")
	seedSection(t, store, "h1", "packages", `{"manager":"alien","updates":[{"name":"x","newVersion":"2"}]}`)

	plan := decodePlan(t, doPlan(t, handler, "/api/updates/plan"))
	if len(plan.Hosts) != 1 {
		t.Fatalf("hosts = %d, want 1", len(plan.Hosts))
	}
	if len(plan.Hosts[0].Warnings) == 0 {
		t.Errorf("warnings = %v, want an unknown-manager warning", plan.Hosts[0].Warnings)
	}
}

func TestHandlePlanRejectsNonGET(t *testing.T) {
	handler, _ := newTestHandler(t)
	req := httptest.NewRequest(http.MethodPost, "/api/updates/plan", nil)
	rec := httptest.NewRecorder()
	handler.HandlePlan(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
	if rec.Header().Get("Allow") != http.MethodGet {
		t.Errorf("Allow = %q, want GET", rec.Header().Get("Allow"))
	}
}

func TestHandlePlanInventoryError(t *testing.T) {
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("open host cache: %v", err)
	}
	handler, err := NewHandler(HandlerOptions{Store: store, Now: func() time.Time { return fixedNow }})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	rec := doPlan(t, handler, "/api/updates/plan")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body["success"] != false {
		t.Errorf("body = %v, want success=false", body)
	}
}

// doPlaybook performs a request against the playbook handler.
func doPlaybook(t *testing.T, handler *Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	rec := httptest.NewRecorder()
	handler.HandlePlaybook(rec, req)
	return rec
}

func TestHandlePlaybookSuccess(t *testing.T) {
	handler, store := newTestHandler(t)
	seedHost(t, store, "h1", "alpha")
	seedSection(t, store, "h1", "packages", `{"manager":"apt","updates":[{"name":"curl"}],"rebootRequired":false}`)

	// Go through Register so the new route is exercised too.
	mux := http.NewServeMux()
	handler.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/updates/playbook", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/x-yaml; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := rec.Header().Get("Content-Disposition"); got != `attachment; filename="atc-os-updates.yaml"` {
		t.Errorf("Content-Disposition = %q", got)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"# Generated by ATC from the OS update plan at 2026-01-02T03:04:05Z.",
		"hosts: alpha",
		"ansible.builtin.apt:",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body misses %q:\n%s", want, body)
		}
	}
}

func TestHandlePlaybookDrainQuery(t *testing.T) {
	handler, store := newTestHandler(t)
	seedHost(t, store, "h1", "alpha")
	seedSection(t, store, "h1", "packages", `{"manager":"apt","updates":[{"name":"curl"}]}`)
	if err := store.UpsertHostContainers("h1", hostcache.ContainersUpdate{
		RootContainersJSON: json.RawMessage(`[{"id":"c1"}]`),
	}); err != nil {
		t.Fatalf("seed containers: %v", err)
	}

	tests := []struct {
		name  string
		query string
		drain bool
	}{
		{name: "default drains", query: "", drain: true},
		{name: "drain=false disables", query: "?drain=false", drain: false},
		{name: "malformed value is ignored", query: "?drain=banana", drain: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := doPlaybook(t, handler, http.MethodGet, "/api/updates/playbook"+tt.query)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
			}
			hasDrain := strings.Contains(rec.Body.String(), "Draining is manual")
			if hasDrain != tt.drain {
				t.Errorf("drain step present = %v, want %v:\n%s", hasDrain, tt.drain, rec.Body.String())
			}
		})
	}
}

func TestHandlePlaybookRejectsNonGET(t *testing.T) {
	handler, _ := newTestHandler(t)
	rec := doPlaybook(t, handler, http.MethodPost, "/api/updates/playbook")

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
	if rec.Header().Get("Allow") != http.MethodGet {
		t.Errorf("Allow = %q, want GET", rec.Header().Get("Allow"))
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body["success"] != false {
		t.Errorf("body = %v, want success=false", body)
	}
}

func TestHandlePlaybookInventoryError(t *testing.T) {
	store, err := hostcache.Open(filepath.Join(t.TempDir(), "hosts-cache.sqlite"))
	if err != nil {
		t.Fatalf("open host cache: %v", err)
	}
	handler, err := NewHandler(HandlerOptions{Store: store, Now: func() time.Time { return fixedNow }})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	rec := doPlaybook(t, handler, http.MethodGet, "/api/updates/playbook")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body["success"] != false || !strings.Contains(body["error"].(string), "read host inventory") {
		t.Errorf("body = %v, want success=false with the inventory error", body)
	}
}

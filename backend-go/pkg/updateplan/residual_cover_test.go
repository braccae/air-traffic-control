package updateplan

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

// This file covers the residual arms left after the main suites: context
// deadlines, cache read failures, malformed cached fields, sort tie-breaks and
// the empty-input mapping helpers. It reuses the fixtures declared in the
// existing *_test.go files (newTestHandler, seedHost, doPlan, testPlan, ...).

func TestResidualCollectStatesHonoursCancelledContext(t *testing.T) {
	handler, store := newTestHandler(t)
	seedHost(t, store, "h1", "alpha")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	states, err := handler.collectStates(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if states != nil {
		t.Errorf("states = %v, want nil on a cancelled read", states)
	}
}

func TestResidualReadPackageSectionHonoursCancelledContext(t *testing.T) {
	handler, _ := newTestHandler(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	entry, ok, err := handler.readPackageSection(ctx, "h1")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if ok || len(entry.DataJSON) != 0 {
		t.Errorf("entry = %+v ok = %v, want nothing", entry, ok)
	}
}

func TestResidualHandlePlanSurvivesHostSectionReadError(t *testing.T) {
	handler, store := newTestHandler(t)
	seedHost(t, store, "h1", "alpha")
	// Fault injection through the public escape hatch: the inventory stays
	// readable while the section table is gone.
	if _, err := store.SQLDB().Exec(`DROP TABLE host_section_cache`); err != nil {
		t.Fatalf("drop host_section_cache: %v", err)
	}

	plan := decodePlan(t, doPlan(t, handler, "/api/updates/plan"))
	if len(plan.Hosts) != 1 {
		t.Fatalf("hosts = %d, want 1", len(plan.Hosts))
	}
	if blockers := plan.Hosts[0].Blockers; len(blockers) != 1 || blockers[0] != "no cached package data for this host" {
		t.Errorf("blockers = %v, want the no-data blocker", blockers)
	}
}

func TestResidualDecodePackagePayloadRejectsBadUpdateList(t *testing.T) {
	state := HostUpdateState{HostID: "h1", Hostname: "alpha"}

	got := decodePackagePayload(state, json.RawMessage(`{"updates":"not-an-array"}`))
	if got.HasData {
		t.Errorf("HasData = true for an undecodable update list: %+v", got)
	}
	if len(got.Updates) != 0 {
		t.Errorf("updates = %v, want none", got.Updates)
	}
}

func TestResidualDecodePackagePayloadIgnoresUnknownFields(t *testing.T) {
	state := HostUpdateState{HostID: "h1", Hostname: "alpha"}

	got := decodePackagePayload(state, json.RawMessage(`{"stagedOrigin":"x"}`))
	if got.HasData {
		t.Errorf("HasData = true although no recognized field was present: %+v", got)
	}
	if got.Manager != "" || len(got.Updates) != 0 {
		t.Errorf("state = %+v, want the input untouched", got)
	}
}

func TestResidualDecodePackagePayloadNamesStagedDeployment(t *testing.T) {
	state := HostUpdateState{HostID: "h1", Hostname: "alpha"}

	got := decodePackagePayload(state, json.RawMessage(`{"pendingDeployment":true,"stagedOrigin":"  ","stagedVersion":"v2"}`))
	if !got.HasData || !got.RebootRequired {
		t.Fatalf("state = %+v, want data with a required reboot", got)
	}
	if len(got.Updates) != 1 {
		t.Fatalf("updates = %v, want the synthesized deployment", got.Updates)
	}
	if update := got.Updates[0]; update.Name != "staged deployment" || update.NewVersion != "v2" {
		t.Errorf("update = %+v, want the unnamed staged deployment", update)
	}
}

func TestResidualCountWorkloadsSkipsEmptyAndInvalidBlobs(t *testing.T) {
	entry := hostcache.ContainersEntry{
		RootContainersJSON:   json.RawMessage(``),
		RootPodsJSON:         json.RawMessage(`{"not":"a list"}`),
		DockerContainersJSON: json.RawMessage(`[{"id":"d1"},{"id":"d2"}]`),
	}

	if got := countWorkloads(entry); got != 2 {
		t.Errorf("countWorkloads = %d, want only the two valid docker entries", got)
	}
}

func TestResidualFirstNonEmptyReturnsEmpty(t *testing.T) {
	if got := firstNonEmpty("", "   ", "\t\n"); got != "" {
		t.Errorf("firstNonEmpty = %q, want empty", got)
	}
	if got := firstNonEmpty("  ", " alpha ", "bravo"); got != "alpha" {
		t.Errorf("firstNonEmpty = %q, want the first trimmed value", got)
	}
}

func TestResidualNormalizeUpdatesNamesAnonymousUpdate(t *testing.T) {
	got := normalizeUpdates([]Update{{NewVersion: "2.0"}})
	if len(got) != 1 || got[0].Name != "unknown package" {
		t.Fatalf("updates = %+v, want one named unknown package", got)
	}
}

func TestResidualNormalizeUpdatesTieBreaksOnCurrentVersion(t *testing.T) {
	got := normalizeUpdates([]Update{
		{Name: "pkg", NewVersion: "2.0", CurrentVersion: "9.0"},
		{Name: "pkg", NewVersion: "2.0", CurrentVersion: "1.0"},
	})
	if len(got) != 2 {
		t.Fatalf("updates = %+v, want 2", got)
	}
	if got[0].CurrentVersion != "1.0" || got[1].CurrentVersion != "9.0" {
		t.Errorf("order = %q, %q, want the current version tie-break", got[0].CurrentVersion, got[1].CurrentVersion)
	}
}

func TestResidualBuildHostPlanFallsBackToHostID(t *testing.T) {
	plan := BuildHostPlan(HostUpdateState{
		HostID: "h-fallback", Hostname: "   ", Manager: "apt", HasData: true,
	}, fixedOptions())

	if plan.Hostname != "h-fallback" {
		t.Errorf("hostname = %q, want the host ID fallback", plan.Hostname)
	}
}

func TestResidualBuildPlanTieBreaksOnHostID(t *testing.T) {
	plan := BuildPlan([]HostUpdateState{
		{HostID: "h-zulu", Hostname: "alpha", Manager: "apt", HasData: true},
		{HostID: "h-alpha", Hostname: "alpha", Manager: "apt", HasData: true},
	}, fixedOptions())

	if len(plan.Hosts) != 2 {
		t.Fatalf("hosts = %d, want 2", len(plan.Hosts))
	}
	if plan.Hosts[0].HostID != "h-alpha" || plan.Hosts[1].HostID != "h-zulu" {
		t.Errorf("order = %q, %q, want the host ID tie-break", plan.Hosts[0].HostID, plan.Hosts[1].HostID)
	}
}

func TestResidualNeedsBecomeFalseWithoutPrivilegedSteps(t *testing.T) {
	if needsBecome(HostPlan{Steps: []Step{{Kind: StepDrain}}}) {
		t.Error("needsBecome = true for a drain-only plan, want false")
	}
	if needsBecome(HostPlan{}) {
		t.Error("needsBecome = true for a plan without steps, want false")
	}
}

func TestResidualBuildQueueTasksSkipsUnselectedHosts(t *testing.T) {
	plan := testPlan(
		updatableHost("h-alpha", "alpha", "apt"),
		updatableHost("h-bravo", "bravo", "apt"),
	)

	result, err := BuildQueueTasks(plan, approve("alpha"), DefaultQueueOptions())
	if err != nil {
		t.Fatalf("BuildQueueTasks: %v", err)
	}
	if len(result.Tasks) != 1 || len(result.Hosts) != 1 || result.Hosts[0] != "alpha" {
		t.Errorf("result = %+v, want only alpha", result)
	}
}

func TestResidualPrimaryModuleWithoutSteps(t *testing.T) {
	if got := primaryModule(nil); got != "" {
		t.Errorf("primaryModule(nil) = %q, want empty", got)
	}
}

// TestResidualBuildPlaybookEncodesHostileStrings probes the yaml encoder error
// arm (playbook.go:65-66, reached through handler.go:144-149). yaml.v3 encodes
// invalid UTF-8 as !!binary instead of failing, and every value the playbook
// carries is a string, bool, int or list, so no plan input can make Encode fail.
func TestResidualBuildPlaybookEncodesHostileStrings(t *testing.T) {
	hostile := string([]byte{0xff, 0xfe, 0x00, 'x'})
	plan := Plan{
		Hosts: []HostPlan{{
			HostID:   "h\x00st",
			Hostname: "alpha.example",
			Manager:  "apt\x00",
			Risk:     RiskHigh,
			Steps: []Step{
				{Kind: StepUpdate, Title: hostile, Detail: strings.Repeat("long-", 512)},
				{Kind: StepVerify, Title: "verify\x00", Detail: hostile},
			},
		}},
		OverallRisk: RiskHigh,
		Totals:      Totals{Hosts: 1},
		GeneratedAt: "2026-01-02T03:04:05Z",
	}

	document, err := BuildPlaybook(plan, PlaybookOptions{})
	if err != nil {
		t.Fatalf("BuildPlaybook failed on hostile strings; the ceiling claim is wrong: %v", err)
	}
	if !strings.Contains(string(document), "!!binary") {
		t.Errorf("document does not mark the invalid UTF-8 as binary:\n%s", document)
	}
}

package updateplan

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"
)

// fixedNow is the injected clock used everywhere a plan is marshaled.
var fixedNow = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// fixedOptions returns default options with a frozen clock.
func fixedOptions() Options {
	opts := DefaultOptions()
	opts.Now = func() time.Time { return fixedNow }
	return opts
}

// stepKinds extracts the ordered step kinds from a host plan.
func stepKinds(plan HostPlan) []StepKind {
	out := make([]StepKind, 0, len(plan.Steps))
	for _, step := range plan.Steps {
		out = append(out, step.Kind)
	}
	return out
}

// equalKinds compares two step-kind sequences.
func equalKinds(a, b []StepKind) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestDefaultOptionsDrains(t *testing.T) {
	if !DefaultOptions().DrainEnabled {
		t.Fatal("DefaultOptions must enable draining")
	}
}

func TestBuildHostPlanRules(t *testing.T) {
	oneUpdate := []Update{{Name: "curl", CurrentVersion: "1.0", NewVersion: "2.0"}}
	securityUpdate := []Update{{Name: "openssl", CurrentVersion: "3.0", NewVersion: "3.1", Security: true}}

	tests := []struct {
		name         string
		state        HostUpdateState
		opts         Options
		wantRisk     RiskLevel
		wantKinds    []StepKind
		wantBlocker  string
		wantWarning  string
		wantTitleHas string
	}{
		{
			name:        "no cached data is a blocker with no steps",
			state:       HostUpdateState{HostID: "h1", Hostname: "alpha", HasData: false},
			opts:        fixedOptions(),
			wantRisk:    RiskLow,
			wantKinds:   nil,
			wantBlocker: "no cached package data for this host",
		},
		{
			name:         "current host only verifies",
			state:        HostUpdateState{HostID: "h1", Hostname: "alpha", Manager: "apt", HasData: true},
			opts:         fixedOptions(),
			wantRisk:     RiskLow,
			wantKinds:    []StepKind{StepVerify},
			wantTitleHas: "already current",
		},
		{
			name:      "regular update is medium risk",
			state:     HostUpdateState{HostID: "h1", Hostname: "alpha", Manager: "dnf", HasData: true, Updates: oneUpdate},
			opts:      fixedOptions(),
			wantRisk:  RiskMedium,
			wantKinds: []StepKind{StepUpdate, StepVerify},
		},
		{
			name:      "security update is high risk",
			state:     HostUpdateState{HostID: "h1", Hostname: "alpha", Manager: "apt", HasData: true, Updates: securityUpdate},
			opts:      fixedOptions(),
			wantRisk:  RiskHigh,
			wantKinds: []StepKind{StepUpdate, StepVerify},
		},
		{
			name:      "immutable manager plans a reboot even without the flag",
			state:     HostUpdateState{HostID: "h1", Hostname: "alpha", Manager: "bootc", HasData: true, Updates: oneUpdate},
			opts:      fixedOptions(),
			wantRisk:  RiskHigh,
			wantKinds: []StepKind{StepUpdate, StepReboot, StepVerify},
		},
		{
			name:      "reboot required plans a reboot",
			state:     HostUpdateState{HostID: "h1", Hostname: "alpha", Manager: "dnf", HasData: true, Updates: oneUpdate, RebootRequired: true},
			opts:      fixedOptions(),
			wantRisk:  RiskHigh,
			wantKinds: []StepKind{StepUpdate, StepReboot, StepVerify},
		},
		{
			name:      "reboot required without updates still reboots and verifies",
			state:     HostUpdateState{HostID: "h1", Hostname: "alpha", Manager: "apt", HasData: true, RebootRequired: true},
			opts:      fixedOptions(),
			wantRisk:  RiskHigh,
			wantKinds: []StepKind{StepReboot, StepVerify},
		},
		{
			name:      "workloads add a drain step when enabled",
			state:     HostUpdateState{HostID: "h1", Hostname: "alpha", Manager: "apt", HasData: true, Updates: oneUpdate, RunningWorkloads: 3},
			opts:      fixedOptions(),
			wantRisk:  RiskMedium,
			wantKinds: []StepKind{StepDrain, StepUpdate, StepVerify},
		},
		{
			name:      "drain is omitted when disabled",
			state:     HostUpdateState{HostID: "h1", Hostname: "alpha", Manager: "apt", HasData: true, Updates: oneUpdate, RunningWorkloads: 3},
			opts:      Options{DrainEnabled: false, Now: func() time.Time { return fixedNow }},
			wantRisk:  RiskMedium,
			wantKinds: []StepKind{StepUpdate, StepVerify},
		},
		{
			name:      "workloads without pending work do not drain",
			state:     HostUpdateState{HostID: "h1", Hostname: "alpha", Manager: "apt", HasData: true, RunningWorkloads: 3},
			opts:      fixedOptions(),
			wantRisk:  RiskLow,
			wantKinds: []StepKind{StepVerify},
		},
		{
			name:        "unknown manager warns but still plans",
			state:       HostUpdateState{HostID: "h1", Hostname: "alpha", Manager: "mystery", HasData: true, Updates: oneUpdate},
			opts:        fixedOptions(),
			wantRisk:    RiskMedium,
			wantKinds:   []StepKind{StepUpdate, StepVerify},
			wantWarning: `unknown package manager "mystery"`,
		},
		{
			name:        "missing manager warns",
			state:       HostUpdateState{HostID: "h1", Hostname: "alpha", HasData: true},
			opts:        fixedOptions(),
			wantRisk:    RiskLow,
			wantKinds:   []StepKind{StepVerify},
			wantWarning: "no package manager reported",
		},
		{
			name:      "immutable host with no pending work only verifies",
			state:     HostUpdateState{HostID: "h1", Hostname: "alpha", Manager: "rpm-ostree", Immutable: true, HasData: true},
			opts:      fixedOptions(),
			wantRisk:  RiskLow,
			wantKinds: []StepKind{StepVerify},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan := BuildHostPlan(tt.state, tt.opts)

			if plan.Risk != tt.wantRisk {
				t.Errorf("risk = %q, want %q", plan.Risk, tt.wantRisk)
			}
			if got := stepKinds(plan); !equalKinds(got, tt.wantKinds) {
				t.Errorf("step kinds = %v, want %v", got, tt.wantKinds)
			}
			if tt.wantBlocker != "" {
				if len(plan.Blockers) != 1 || plan.Blockers[0] != tt.wantBlocker {
					t.Errorf("blockers = %v, want [%q]", plan.Blockers, tt.wantBlocker)
				}
			} else if len(plan.Blockers) != 0 {
				t.Errorf("blockers = %v, want none", plan.Blockers)
			}
			if tt.wantWarning != "" {
				found := false
				for _, warning := range plan.Warnings {
					if bytes.Contains([]byte(warning), []byte(tt.wantWarning)) {
						found = true
					}
				}
				if !found {
					t.Errorf("warnings = %v, want one containing %q", plan.Warnings, tt.wantWarning)
				}
			}
			if tt.wantTitleHas != "" {
				if len(plan.Steps) != 1 || !bytes.Contains([]byte(plan.Steps[0].Title), []byte(tt.wantTitleHas)) {
					t.Errorf("steps = %+v, want a single title containing %q", plan.Steps, tt.wantTitleHas)
				}
			}
			if plan.HostID != tt.state.HostID {
				t.Errorf("host id = %q, want %q", plan.HostID, tt.state.HostID)
			}
			if plan.Hostname == "" {
				t.Error("hostname must never be empty")
			}
			if plan.Steps == nil || plan.Blockers == nil || plan.Warnings == nil {
				t.Errorf("JSON slices must be non-nil: steps=%v blockers=%v warnings=%v", plan.Steps, plan.Blockers, plan.Warnings)
			}
		})
	}
}

func TestBuildHostPlanSortsUpdatesDeterministically(t *testing.T) {
	state := HostUpdateState{
		HostID:   "h1",
		Hostname: "alpha",
		Manager:  "apt",
		HasData:  true,
		Updates: []Update{
			{Name: "zeta", NewVersion: "2"},
			{Name: "alpha", NewVersion: "9"},
			{Name: "alpha", NewVersion: "1"},
			{Name: "  "},
		},
	}
	first := BuildHostPlan(state, fixedOptions())
	second := BuildHostPlan(state, fixedOptions())
	firstJSON, err := json.Marshal(first)
	if err != nil {
		t.Fatalf("marshal first: %v", err)
	}
	secondJSON, _ := json.Marshal(second)
	if !bytes.Equal(firstJSON, secondJSON) {
		t.Fatalf("same input produced different plans:\n%s\n%s", firstJSON, secondJSON)
	}
}

func TestBuildPlanOrdersByRiskThenHostname(t *testing.T) {
	states := []HostUpdateState{
		{HostID: "id-medium", Hostname: "bravo", Manager: "apt", HasData: true, Updates: []Update{{Name: "curl"}}},
		{HostID: "id-high-b", Hostname: "zulu", Manager: "apt", HasData: true, Updates: []Update{{Name: "openssl", Security: true}}},
		{HostID: "id-low", Hostname: "charlie", Manager: "apt", HasData: true},
		{HostID: "id-high-a", Hostname: "alpha", Manager: "apt", HasData: true, Updates: []Update{{Name: "openssl", Security: true}}},
	}
	plan := BuildPlan(states, fixedOptions())

	want := []string{"alpha", "zulu", "bravo", "charlie"}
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

func TestBuildPlanIsByteIdenticalAcrossInputOrder(t *testing.T) {
	forward := []HostUpdateState{
		{HostID: "h1", Hostname: "alpha", Manager: "dnf", HasData: true, Updates: []Update{{Name: "b"}, {Name: "a"}}},
		{HostID: "h2", Hostname: "bravo", Manager: "bootc", HasData: true, Updates: []Update{{Name: "image", NewVersion: "2"}}, RunningWorkloads: 2},
		{HostID: "h3", Hostname: "charlie", Manager: "apt", HasData: false},
	}
	reversed := []HostUpdateState{forward[2], forward[1], forward[0]}

	first, err := json.Marshal(BuildPlan(forward, fixedOptions()))
	if err != nil {
		t.Fatalf("marshal forward: %v", err)
	}
	second, err := json.Marshal(BuildPlan(reversed, fixedOptions()))
	if err != nil {
		t.Fatalf("marshal reversed: %v", err)
	}
	if !bytes.Equal(first, second) {
		t.Fatalf("plan depends on input order:\n%s\n%s", first, second)
	}
}

func TestBuildPlanTotals(t *testing.T) {
	states := []HostUpdateState{
		{
			HostID:           "h1",
			Hostname:         "alpha",
			Manager:          "apt",
			HasData:          true,
			Updates:          []Update{{Name: "a", Security: true}, {Name: "b"}},
			RebootRequired:   true,
			RunningWorkloads: 1,
		},
		{HostID: "h2", Hostname: "bravo", Manager: "apt", HasData: true},
		{HostID: "h3", Hostname: "charlie", Manager: "apt", HasData: false},
	}
	plan := BuildPlan(states, fixedOptions())

	want := Totals{
		Hosts:           3,
		Updates:         2,
		SecurityUpdates: 1,
		Reboots:         1,
		Drains:          1,
		BlockedHosts:    1,
		HighRiskHosts:   1,
		LowRiskHosts:    2,
	}
	if plan.Totals != want {
		t.Errorf("totals = %+v, want %+v", plan.Totals, want)
	}
}

func TestBuildPlanEmpty(t *testing.T) {
	plan := BuildPlan(nil, fixedOptions())

	if plan.Hosts == nil || len(plan.Hosts) != 0 {
		t.Errorf("hosts = %v, want an empty non-nil slice", plan.Hosts)
	}
	if plan.OverallRisk != RiskLow {
		t.Errorf("overall risk = %q, want low", plan.OverallRisk)
	}
	if plan.GeneratedAt != "2026-01-02T03:04:05Z" {
		t.Errorf("generatedAt = %q, want the injected clock", plan.GeneratedAt)
	}
	if plan.Totals != (Totals{}) {
		t.Errorf("totals = %+v, want zero", plan.Totals)
	}

	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !bytes.Contains(raw, []byte(`"hosts":[]`)) {
		t.Errorf("empty hosts must marshal as []: %s", raw)
	}
}

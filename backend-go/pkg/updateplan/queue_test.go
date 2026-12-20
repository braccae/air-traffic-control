package updateplan

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/ansqueue"
)

// testPlan builds a plan with the shared frozen clock.
func testPlan(states ...HostUpdateState) Plan {
	return BuildPlan(states, fixedOptions())
}

// updatableHost is a host with cached data and one pending update.
func updatableHost(id, name, manager string) HostUpdateState {
	return HostUpdateState{
		HostID: id, Hostname: name, Manager: manager, HasData: true,
		Updates: []Update{{Name: "pkg"}},
	}
}

// approve is a valid request for the given hosts.
func approve(hosts ...string) QueueRequest {
	return QueueRequest{Confirm: QueueConfirmPhrase, Hosts: hosts}
}

// stepModules extracts the ordered module names from queue steps.
func stepModules(steps []ansqueue.Step) []string {
	out := make([]string, 0, len(steps))
	for _, step := range steps {
		out = append(out, step.Module)
	}
	return out
}

// hasDebugMessage reports whether any step is a debug step whose message
// contains want.
func hasDebugMessage(steps []ansqueue.Step, want string) bool {
	for _, step := range steps {
		if step.Module != "ansible.builtin.debug" {
			continue
		}
		if msg, _ := step.Parameters["msg"].(string); strings.Contains(msg, want) {
			return true
		}
	}
	return false
}

// mustJSON marshals a value for cross-format comparison.
func mustJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(raw)
}

func TestDefaultQueueOptions(t *testing.T) {
	opts := DefaultQueueOptions()
	if !opts.DrainEnabled {
		t.Error("DefaultQueueOptions must enable draining")
	}
	if opts.MaxHosts != 10 {
		t.Errorf("MaxHosts = %d, want 10", opts.MaxHosts)
	}
	if opts.Now == nil {
		t.Error("Now must default to the system clock")
	}
}

func TestBuildQueueTasksRefusesInvalidRequests(t *testing.T) {
	plan := testPlan(
		updatableHost("h-alpha", "alpha", "apt"),
		updatableHost("h-bravo", "bravo", "dnf"),
		HostUpdateState{HostID: "h-blocked", Hostname: "blocked", Manager: "apt"},
		updatableHost("h-unsafe", "web[1]", "apt"),
	)

	tests := []struct {
		name string
		req  QueueRequest
		opts QueueOptions
		want error
	}{
		{name: "missing confirmation", req: QueueRequest{Hosts: []string{"alpha"}}, want: ErrApprovalRequired},
		{name: "wrong case", req: QueueRequest{Confirm: "Queue OS updates", Hosts: []string{"alpha"}}, want: ErrApprovalRequired},
		{name: "not trimmed", req: QueueRequest{Confirm: " queue os updates", Hosts: []string{"alpha"}}, want: ErrApprovalRequired},
		{name: "no hosts", req: QueueRequest{Confirm: QueueConfirmPhrase}, want: ErrNoHosts},
		{name: "empty host list", req: QueueRequest{Confirm: QueueConfirmPhrase, Hosts: []string{}}, want: ErrNoHosts},
		{name: "unknown host", req: approve("nope"), want: ErrUnknownHost},
		{name: "blocked host refuses the whole request", req: approve("alpha", "blocked"), want: ErrBlockedHost},
		{name: "unsafe hostname", req: approve("web[1]"), want: ErrUnsafeHostname},
		{name: "over the cap", req: approve("alpha", "bravo"), opts: QueueOptions{DrainEnabled: true, MaxHosts: 1}, want: ErrTooManyHosts},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := tt.opts
			if opts.MaxHosts == 0 {
				opts = DefaultQueueOptions()
			}
			result, err := BuildQueueTasks(plan, tt.req, opts)
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
			if len(result.Tasks) != 0 || len(result.Hosts) != 0 {
				t.Errorf("result = %+v, want nothing compiled on refusal", result)
			}
		})
	}
}

func TestBuildQueueTasksCollapsesDuplicates(t *testing.T) {
	plan := testPlan(updatableHost("h1", "alpha", "apt"))
	opts := DefaultQueueOptions()
	opts.MaxHosts = 1

	result, err := BuildQueueTasks(plan, approve("alpha", "alpha", "alpha"), opts)
	if err != nil {
		t.Fatalf("BuildQueueTasks: %v", err)
	}
	if len(result.Tasks) != 1 || len(result.Hosts) != 1 || result.Hosts[0] != "alpha" {
		t.Errorf("result = %+v, want one alpha task", result)
	}
}

func TestBuildQueueTasksZeroCapUsesDefault(t *testing.T) {
	states := make([]HostUpdateState, 0, DefaultMaxHosts+1)
	hosts := make([]string, 0, DefaultMaxHosts+1)
	for i := 0; i <= DefaultMaxHosts; i++ {
		name := "host-" + string(rune('a'+i))
		states = append(states, updatableHost("id-"+name, name, "apt"))
		hosts = append(hosts, name)
	}
	opts := QueueOptions{DrainEnabled: true} // MaxHosts zero -> default

	if _, err := BuildQueueTasks(testPlan(states...), approve(hosts...), opts); !errors.Is(err, ErrTooManyHosts) {
		t.Fatalf("error = %v, want ErrTooManyHosts", err)
	}
}

func TestBuildQueueTasksMatchesPlaybookMapping(t *testing.T) {
	managers := []string{"apt", "dnf", "yum", "apk", "bootc", "rpm-ostree", "rpm_ostree", "ostree", "alien", " DNF "}
	for i, manager := range managers {
		t.Run(strings.TrimSpace(manager)+"-"+string(rune('0'+i)), func(t *testing.T) {
			state := updatableHost("h1", "echo", manager)
			result, err := BuildQueueTasks(testPlan(state), approve("echo"), DefaultQueueOptions())
			if err != nil {
				t.Fatalf("BuildQueueTasks: %v", err)
			}
			if len(result.Tasks) != 1 {
				t.Fatalf("tasks = %d, want 1", len(result.Tasks))
			}
			steps := result.Tasks[0].Steps
			playbookTasks := firstTasks(t, state)
			if len(steps) != len(playbookTasks) {
				t.Fatalf("steps = %d, playbook tasks = %d; mappings drifted", len(steps), len(playbookTasks))
			}
			for j, step := range steps {
				module, args := taskModule(t, playbookTasks[j])
				if step.Module != module {
					t.Errorf("step %d module = %q, playbook = %q", j, step.Module, module)
				}
				if got, want := mustJSON(t, step.Parameters), mustJSON(t, args); got != want {
					t.Errorf("step %d parameters = %s, playbook = %s", j, got, want)
				}
			}
		})
	}
}

func TestBuildQueueTasksTaskMetadata(t *testing.T) {
	plan := testPlan(updatableHost("h1", "alpha", "apt"))
	result, err := BuildQueueTasks(plan, approve("alpha"), DefaultQueueOptions())
	if err != nil {
		t.Fatalf("BuildQueueTasks: %v", err)
	}
	if len(result.Tasks) != 1 {
		t.Fatalf("tasks = %d, want 1", len(result.Tasks))
	}
	task := result.Tasks[0]

	if task.ID != "" {
		t.Errorf("ID = %q, want empty (the store assigns it)", task.ID)
	}
	if task.Title != "OS update: alpha" {
		t.Errorf("Title = %q", task.Title)
	}
	if task.Category != "os-update" {
		t.Errorf("Category = %q", task.Category)
	}
	if task.TargetNodeID != "h1" || task.TargetNodeName != "alpha" || task.TargetHostRoute != "alpha" {
		t.Errorf("target = %q/%q/%q", task.TargetNodeID, task.TargetNodeName, task.TargetHostRoute)
	}
	if task.PrimaryModule != "ansible.builtin.apt" {
		t.Errorf("PrimaryModule = %q, want the first step's module", task.PrimaryModule)
	}
	if task.Status != ansqueue.StatusStaged {
		t.Errorf("Status = %q, want staged", task.Status)
	}
	if task.Become == nil || !*task.Become {
		t.Errorf("Become = %v, want true (verify needs elevation)", task.Become)
	}
	if task.CreatedAt != 0 || task.ExecutedAt != 0 {
		t.Errorf("timestamps = %d/%d, want the store to assign them", task.CreatedAt, task.ExecutedAt)
	}
	if task.SecretsMasked != nil || task.Extra != nil {
		t.Errorf("SecretsMasked/Extra must stay empty: %v/%v", task.SecretsMasked, task.Extra)
	}
}

func TestBuildQueueTasksDrainOption(t *testing.T) {
	plan := testPlan(HostUpdateState{
		HostID: "h1", Hostname: "alpha", Manager: "apt", HasData: true,
		Updates: []Update{{Name: "curl"}}, RunningWorkloads: 2,
	})

	enabled, err := BuildQueueTasks(plan, approve("alpha"), DefaultQueueOptions())
	if err != nil {
		t.Fatalf("BuildQueueTasks: %v", err)
	}
	if !hasDebugMessage(enabled.Tasks[0].Steps, "Draining is manual") {
		t.Errorf("drain enabled: steps = %+v, want the manual drain reminder", enabled.Tasks[0].Steps)
	}

	opts := DefaultQueueOptions()
	opts.DrainEnabled = false
	disabled, err := BuildQueueTasks(plan, approve("alpha"), opts)
	if err != nil {
		t.Fatalf("BuildQueueTasks: %v", err)
	}
	if hasDebugMessage(disabled.Tasks[0].Steps, "Draining is manual") {
		t.Errorf("drain disabled: steps = %+v, want no drain reminder", disabled.Tasks[0].Steps)
	}
	if len(disabled.Tasks[0].Steps) != len(enabled.Tasks[0].Steps)-1 {
		t.Errorf("drain disabled removed %d steps, want 1", len(enabled.Tasks[0].Steps)-len(disabled.Tasks[0].Steps))
	}
}

func TestBuildQueueTasksRebootOnlyWhenPlanned(t *testing.T) {
	tests := []struct {
		name       string
		state      HostUpdateState
		wantReboot bool
	}{
		{name: "plain update", state: updatableHost("h1", "alpha", "apt")},
		{name: "reboot required", state: HostUpdateState{
			HostID: "h2", Hostname: "bravo", Manager: "dnf", HasData: true,
			Updates: []Update{{Name: "kernel"}}, RebootRequired: true,
		}, wantReboot: true},
		{name: "immutable image", state: updatableHost("h3", "charlie", "bootc"), wantReboot: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := BuildQueueTasks(testPlan(tt.state), approve(tt.state.Hostname), DefaultQueueOptions())
			if err != nil {
				t.Fatalf("BuildQueueTasks: %v", err)
			}
			hasReboot := false
			for _, module := range stepModules(result.Tasks[0].Steps) {
				if module == "ansible.builtin.reboot" {
					hasReboot = true
				}
			}
			if hasReboot != tt.wantReboot {
				t.Errorf("reboot present = %v, want %v (steps %v)", hasReboot, tt.wantReboot, stepModules(result.Tasks[0].Steps))
			}
		})
	}
}

// TestBuildQueueTasksVerifyStepMetadata: queued verify commands carry the
// same register/changed_when/failed_when the playbook uses, so the follow-up
// assert can read atc_verify.
func TestBuildQueueTasksVerifyStepMetadata(t *testing.T) {
	plan := testPlan(updatableHost("h1", "alpha", "apt"))
	result, err := BuildQueueTasks(plan, approve("alpha"), DefaultQueueOptions())
	if err != nil {
		t.Fatalf("BuildQueueTasks: %v", err)
	}
	if len(result.Tasks) != 1 {
		t.Fatalf("tasks = %d, want 1", len(result.Tasks))
	}

	registered := 0
	assertSeen := false
	for _, step := range result.Tasks[0].Steps {
		switch step.Module {
		case "ansible.builtin.command":
			registered++
			if step.Register != verifyRegister {
				t.Errorf("Register = %q, want %q", step.Register, verifyRegister)
			}
			if step.ChangedWhen != false {
				t.Errorf("ChangedWhen = %v, want false", step.ChangedWhen)
			}
			if step.FailedWhen != false {
				t.Errorf("FailedWhen = %v, want false", step.FailedWhen)
			}
		case "ansible.builtin.assert":
			that, _ := step.Parameters["that"].([]string)
			if len(that) == 1 && strings.Contains(that[0], "atc_verify.stdout_lines") {
				assertSeen = true
			}
		}
	}
	if registered != 1 {
		t.Fatalf("registered command steps = %d, want exactly the verify command", registered)
	}
	if !assertSeen {
		t.Errorf("apt assert no longer references atc_verify.stdout_lines: %+v", result.Tasks[0].Steps)
	}
}

func TestBuildQueueTasksDeterministic(t *testing.T) {
	plan := testPlan(
		updatableHost("h2", "bravo", "bootc"),
		updatableHost("h1", "alpha", "apt"),
	)
	opts := DefaultQueueOptions()
	opts.Now = func() time.Time { return fixedNow }

	first, err := BuildQueueTasks(plan, approve("alpha", "bravo"), opts)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	second, err := BuildQueueTasks(plan, approve("alpha", "bravo"), opts)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Errorf("same input produced different results:\n%+v\n%+v", first, second)
	}
}

func TestBuildQueueTasksPlanOrder(t *testing.T) {
	plan := testPlan(
		updatableHost("h-low", "bravo", "apt"),
		HostUpdateState{HostID: "h-high", Hostname: "zulu", Manager: "apt", HasData: true, Updates: []Update{{Name: "openssl", Security: true}}},
		updatableHost("h-med", "alpha", "apt"),
	)
	// Request order differs from plan order (risk high -> medium -> low).
	result, err := BuildQueueTasks(plan, approve("bravo", "zulu", "alpha"), DefaultQueueOptions())
	if err != nil {
		t.Fatalf("BuildQueueTasks: %v", err)
	}
	want := []string{"zulu", "alpha", "bravo"}
	if !reflect.DeepEqual(result.Hosts, want) {
		t.Fatalf("hosts = %v, want plan order %v", result.Hosts, want)
	}
	for i, task := range result.Tasks {
		if task.TargetNodeName != want[i] {
			t.Errorf("tasks[%d] targets %q, want %q", i, task.TargetNodeName, want[i])
		}
	}
}

func TestBuildQueueTasksNoCachedStrings(t *testing.T) {
	state := HostUpdateState{
		HostID: "h1", Hostname: "web-01", Manager: " DNF ", HasData: true,
		Updates:          []Update{{Name: "kernel; reboot --now", NewVersion: "6.0"}},
		RebootRequired:   true,
		RunningWorkloads: 1,
	}
	result, err := BuildQueueTasks(testPlan(state), approve("web-01"), DefaultQueueOptions())
	if err != nil {
		t.Fatalf("BuildQueueTasks: %v", err)
	}
	raw := mustJSON(t, result.Tasks[0].Steps)
	for _, cached := range []string{"kernel; reboot --now", "6.0", " DNF "} {
		if strings.Contains(raw, cached) {
			t.Errorf("cached string %q leaked into steps: %s", cached, raw)
		}
	}
	foundDNF := false
	for _, module := range stepModules(result.Tasks[0].Steps) {
		if module == "ansible.builtin.dnf" {
			foundDNF = true
		}
	}
	if !foundDNF {
		t.Errorf("steps = %v, want the normalized dnf update", stepModules(result.Tasks[0].Steps))
	}
}

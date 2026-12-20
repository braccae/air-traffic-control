package updateplan

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// renderPlaybook renders a plan and fails the test on error.
func renderPlaybook(t *testing.T, plan Plan, opts PlaybookOptions) string {
	t.Helper()
	document, err := BuildPlaybook(plan, opts)
	if err != nil {
		t.Fatalf("BuildPlaybook: %v", err)
	}
	return string(document)
}

// decodePlays parses the rendered document; YAML ignores the header comments.
func decodePlays(t *testing.T, document string) []map[string]any {
	t.Helper()
	var plays []map[string]any
	if err := yaml.Unmarshal([]byte(document), &plays); err != nil {
		t.Fatalf("decode playbook: %v\n%s", err, document)
	}
	return plays
}

// oneHostPlan builds a single-host plan from a state.
func oneHostPlan(state HostUpdateState) Plan {
	return BuildPlan([]HostUpdateState{state}, fixedOptions())
}

// firstTasks renders a one-host plan and returns that host's tasks.
func firstTasks(t *testing.T, state HostUpdateState) []any {
	t.Helper()
	plays := decodePlays(t, renderPlaybook(t, oneHostPlan(state), PlaybookOptions{}))
	if len(plays) != 1 {
		t.Fatalf("plays = %d, want 1", len(plays))
	}
	tasks, ok := plays[0]["tasks"].([]any)
	if !ok {
		t.Fatalf("play %v has no tasks", plays[0]["name"])
	}
	return tasks
}

// taskModule returns the module name and decoded arguments for one task.
func taskModule(t *testing.T, task any) (string, map[string]any) {
	t.Helper()
	fields, ok := task.(map[string]any)
	if !ok {
		t.Fatalf("task = %v, want a mapping", task)
	}
	for key, value := range fields {
		if strings.HasPrefix(key, "ansible.builtin.") {
			args, _ := value.(map[string]any)
			return key, args
		}
	}
	t.Fatalf("task %v calls no ansible.builtin module", fields)
	return "", nil
}

// wantStrings asserts a decoded YAML string list.
func wantStrings(t *testing.T, got any, want ...string) {
	t.Helper()
	items, ok := got.([]any)
	if !ok || len(items) != len(want) {
		t.Fatalf("list = %v, want %v", got, want)
	}
	for i, item := range items {
		if item != want[i] {
			t.Errorf("list[%d] = %v, want %q", i, item, want[i])
		}
	}
}

func TestBuildPlaybookAptHostWithDrainRebootAndVerify(t *testing.T) {
	tasks := firstTasks(t, HostUpdateState{
		HostID: "h1", Hostname: "alpha", Manager: "apt", HasData: true,
		Updates:          []Update{{Name: "curl", Security: true}},
		RebootRequired:   true,
		RunningWorkloads: 2,
	})
	if len(tasks) != 5 {
		t.Fatalf("tasks = %d, want drain, update, reboot, verify, assert", len(tasks))
	}

	module, args := taskModule(t, tasks[0])
	msg, _ := args["msg"].(string)
	if module != "ansible.builtin.debug" || !strings.Contains(msg, "Draining is manual") ||
		!strings.Contains(msg, "2 running workloads") {
		t.Errorf("drain = %s %v, want a manual-drain reminder with the detail", module, args)
	}
	module, args = taskModule(t, tasks[1])
	if module != "ansible.builtin.apt" || args["upgrade"] != "dist" || args["update_cache"] != true {
		t.Errorf("update = %s %v, want the fixed apt upgrade", module, args)
	}
	module, args = taskModule(t, tasks[2])
	if module != "ansible.builtin.reboot" || args["reboot_timeout"] != 600 ||
		args["connect_timeout"] != 30 || args["msg"] != "ATC: rebooting after OS updates" {
		t.Errorf("reboot = %s %v, want the fixed reboot arguments", module, args)
	}
	module, args = taskModule(t, tasks[3])
	if module != "ansible.builtin.command" {
		t.Fatalf("verify = %s, want command", module)
	}
	wantStrings(t, args["argv"], "apt-get", "-s", "-o", "Debug::NoLocking=1", "upgrade")
	module, args = taskModule(t, tasks[4])
	if module != "ansible.builtin.assert" {
		t.Fatalf("assert = %s", module)
	}
	wantStrings(t, args["that"], "atc_verify.stdout_lines | select('match', '^Inst') | list | length == 0")
}

func TestBuildPlaybookDnfHost(t *testing.T) {
	tasks := firstTasks(t, HostUpdateState{
		HostID: "h1", Hostname: "bravo", Manager: "dnf", HasData: true,
		Updates: []Update{{Name: "kernel"}},
	})
	module, args := taskModule(t, tasks[0])
	if module != "ansible.builtin.dnf" || args["name"] != "*" || args["state"] != "latest" {
		t.Errorf("update = %s %v, want the fixed dnf upgrade", module, args)
	}
	module, args = taskModule(t, tasks[1])
	if module != "ansible.builtin.command" {
		t.Fatalf("verify = %s, want command", module)
	}
	wantStrings(t, args["argv"], "dnf", "-q", "check-update")
	_, args = taskModule(t, tasks[2])
	wantStrings(t, args["that"], "atc_verify.rc == 0")
}

func TestBuildPlaybookImmutableBootcHost(t *testing.T) {
	tasks := firstTasks(t, HostUpdateState{
		HostID: "h1", Hostname: "delta", Manager: "bootc", HasData: true,
		Updates: []Update{{Name: "image", NewVersion: "2"}},
	})
	module, args := taskModule(t, tasks[0])
	if module != "ansible.builtin.command" {
		t.Fatalf("update = %s, want command", module)
	}
	wantStrings(t, args["argv"], "bootc", "upgrade")
	if module, _ := taskModule(t, tasks[1]); module != "ansible.builtin.reboot" {
		t.Fatalf("second task = %s, want the immutable reboot", module)
	}
	module, args = taskModule(t, tasks[2])
	if module != "ansible.builtin.command" {
		t.Fatalf("verify = %s, want command", module)
	}
	wantStrings(t, args["argv"], "bootc", "status")
	_, args = taskModule(t, tasks[3])
	msg, _ := args["msg"].(string)
	if !strings.Contains(msg, "{{ atc_verify.stdout | trim }}") || !strings.Contains(msg, "Expected:") {
		t.Errorf("verify msg = %q, want the result and the post-condition", msg)
	}
}

func TestBuildPlaybookRemainingManagers(t *testing.T) {
	tests := []struct {
		manager     string
		updateArgv  []string
		verifyIndex int
		verifyArgv  []string
		followUp    string
	}{
		{manager: "apk", updateArgv: []string{"apk", "upgrade", "--no-cache"}, verifyIndex: 1, verifyArgv: []string{"apk", "version", "-l", "<"}, followUp: "ansible.builtin.assert"},
		{manager: "yum", verifyIndex: 1, verifyArgv: []string{"dnf", "-q", "check-update"}, followUp: "ansible.builtin.assert"},
		{manager: "rpm-ostree", updateArgv: []string{"rpm-ostree", "upgrade"}, verifyIndex: 2, verifyArgv: []string{"rpm-ostree", "status"}, followUp: "ansible.builtin.debug"},
		{manager: "ostree", updateArgv: []string{"rpm-ostree", "upgrade"}, verifyIndex: 2, verifyArgv: []string{"rpm-ostree", "status"}, followUp: "ansible.builtin.debug"},
	}
	for _, tt := range tests {
		t.Run(tt.manager, func(t *testing.T) {
			tasks := firstTasks(t, HostUpdateState{
				HostID: "h1", Hostname: "echo", Manager: tt.manager, HasData: true,
				Updates: []Update{{Name: "image"}},
			})
			module, args := taskModule(t, tasks[0])
			if tt.updateArgv == nil {
				if module != "ansible.builtin.dnf" {
					t.Errorf("update = %s, want dnf for yum", module)
				}
			} else {
				if module != "ansible.builtin.command" {
					t.Fatalf("update = %s, want command", module)
				}
				wantStrings(t, args["argv"], tt.updateArgv...)
			}
			module, args = taskModule(t, tasks[tt.verifyIndex])
			if module != "ansible.builtin.command" {
				t.Fatalf("verify = %s, want command", module)
			}
			wantStrings(t, args["argv"], tt.verifyArgv...)
			if module, _ := taskModule(t, tasks[tt.verifyIndex+1]); module != tt.followUp {
				t.Errorf("verify follow-up = %s, want %s", module, tt.followUp)
			}
		})
	}
}

func TestBuildPlaybookUnknownManager(t *testing.T) {
	tasks := firstTasks(t, HostUpdateState{
		HostID: "h1", Hostname: "golf", Manager: "alien", HasData: true,
		Updates: []Update{{Name: "x"}},
	})
	module, args := taskModule(t, tasks[0])
	if module != "ansible.builtin.debug" {
		t.Fatalf("update = %s, want debug", module)
	}
	if msg, _ := args["msg"].(string); !strings.Contains(msg, "No package manager is known") ||
		!strings.Contains(msg, "alien") {
		t.Errorf("update msg = %q, want the unknown-manager explanation", msg)
	}
	_, args = taskModule(t, tasks[1])
	if msg, _ := args["msg"].(string); !strings.Contains(msg, "Expect 0 pending updates") {
		t.Errorf("verify msg = %q, want the step post-conditions", msg)
	}
}

func TestBuildPlaybookBlockedHost(t *testing.T) {
	plays := decodePlays(t, renderPlaybook(t,
		oneHostPlan(HostUpdateState{HostID: "h1", Hostname: "hotel", Manager: "apt"}),
		PlaybookOptions{}))
	if _, ok := plays[0]["become"]; ok {
		t.Errorf("play = %v, want no become for a read-only blocker", plays[0])
	}
	tasks := plays[0]["tasks"].([]any)
	if len(tasks) != 1 {
		t.Fatalf("tasks = %d, want only the blocker debug", len(tasks))
	}
	module, args := taskModule(t, tasks[0])
	if module != "ansible.builtin.debug" || args["msg"] != "Blocked: no cached package data for this host" {
		t.Errorf("blocker = %s %v", module, args)
	}
}

func TestBuildPlaybookCurrentHostVerifiesOnly(t *testing.T) {
	plays := decodePlays(t, renderPlaybook(t,
		oneHostPlan(HostUpdateState{HostID: "h1", Hostname: "india", Manager: "apt", HasData: true}),
		PlaybookOptions{}))
	if plays[0]["become"] != true {
		t.Errorf("play = %v, want become for the verify tasks", plays[0])
	}
	tasks := plays[0]["tasks"].([]any)
	if len(tasks) != 2 {
		t.Fatalf("tasks = %d, want verify and assert", len(tasks))
	}
	for _, task := range tasks {
		if module, _ := taskModule(t, task); module == "ansible.builtin.apt" {
			t.Errorf("current host must not update: %v", task)
		}
	}
}

// TestBuildPlaybookVerifyCommandMetadata pins the register/changed_when/
// failed_when contract on every manager with a verify command: exactly one
// command registers atc_verify with both conditions forced to false.
func TestBuildPlaybookVerifyCommandMetadata(t *testing.T) {
	managers := []string{"apt", "dnf", "yum", "apk", "bootc", "rpm-ostree", "rpm_ostree", "ostree"}
	for _, manager := range managers {
		t.Run(manager, func(t *testing.T) {
			tasks := firstTasks(t, HostUpdateState{
				HostID: "h1", Hostname: "echo", Manager: manager, HasData: true,
				Updates: []Update{{Name: "pkg"}},
			})
			registered := 0
			for _, task := range tasks {
				fields, ok := task.(map[string]any)
				if !ok {
					t.Fatalf("task = %v, want a mapping", task)
				}
				register, hasRegister := fields["register"]
				if !hasRegister {
					continue
				}
				registered++
				if register != verifyRegister {
					t.Errorf("register = %v, want %q", register, verifyRegister)
				}
				if fields["changed_when"] != false {
					t.Errorf("changed_when = %v, want false", fields["changed_when"])
				}
				if fields["failed_when"] != false {
					t.Errorf("failed_when = %v, want false", fields["failed_when"])
				}
				if _, isCommand := fields["ansible.builtin.command"]; !isCommand {
					t.Errorf("registered task is not a command: %v", fields)
				}
			}
			if registered != 1 {
				t.Fatalf("registered tasks = %d, want exactly the one verify command", registered)
			}
		})
	}
}

func TestBuildPlaybookUnsafeHostname(t *testing.T) {
	for _, hostname := range []string{"web[1]", "*.example.com", "tag:worker", "web 01", "-leading"} {
		t.Run(hostname, func(t *testing.T) {
			document := renderPlaybook(t, oneHostPlan(HostUpdateState{
				HostID: "host-1", Hostname: hostname, Manager: "apt", HasData: true,
			}), PlaybookOptions{})
			plays := decodePlays(t, document)
			if len(plays) != 1 {
				t.Fatalf("plays = %d, want 1", len(plays))
			}
			if plays[0]["hosts"] != "localhost" || plays[0]["connection"] != "local" {
				t.Errorf("play = %v, want the localhost skip play", plays[0])
			}
			if plays[0]["name"] != "ATC OS updates: skipped host" {
				t.Errorf("play name = %v, want the skip name", plays[0]["name"])
			}
			if strings.Contains(document, "hosts: "+hostname) {
				t.Errorf("unsafe hostname became a hosts pattern:\n%s", document)
			}
			_, args := taskModule(t, plays[0]["tasks"].([]any)[0])
			msg, _ := args["msg"].(string)
			if !strings.Contains(msg, `"host-1"`) || !strings.Contains(msg, "unsafe") {
				t.Errorf("skip msg = %q, want the host ID and the unsafe reason", msg)
			}
		})
	}
}

func TestBuildPlaybookEmptyPlan(t *testing.T) {
	document := renderPlaybook(t, BuildPlan(nil, fixedOptions()), PlaybookOptions{})
	for _, line := range []string{
		"# Generated by ATC from the OS update plan at 2026-01-02T03:04:05Z.",
		"# Review before running: ATC never executes this playbook.",
		"# Overall risk: low; hosts: 0.",
		"---",
		"[]",
	} {
		if !strings.Contains(document, line) {
			t.Errorf("document misses %q:\n%s", line, document)
		}
	}
	if plays := decodePlays(t, document); len(plays) != 0 {
		t.Errorf("plays = %v, want none", plays)
	}
}

func TestBuildPlaybookDeterministic(t *testing.T) {
	plan := oneHostPlan(HostUpdateState{
		HostID: "h1", Hostname: "alpha", Manager: "apt", HasData: true,
		Updates: []Update{{Name: "curl"}},
	})
	plan.GeneratedAt = "1999-12-31T23:59:59Z"

	first := renderPlaybook(t, plan, PlaybookOptions{})
	second := renderPlaybook(t, plan, PlaybookOptions{})
	if first != second {
		t.Fatalf("two renders differ:\n%s\n%s", first, second)
	}
	if !strings.HasPrefix(first, "# Generated by ATC from the OS update plan at 1999-12-31T23:59:59Z.\n") {
		t.Errorf("header does not carry the plan timestamp:\n%s", first)
	}
}

func TestBuildPlaybookCustomName(t *testing.T) {
	plays := decodePlays(t, renderPlaybook(t,
		oneHostPlan(HostUpdateState{HostID: "h1", Hostname: "alpha", Manager: "apt", HasData: true}),
		PlaybookOptions{Name: "Night shift"}))
	if plays[0]["name"] != "Night shift: alpha (low risk)" {
		t.Errorf("play name = %v, want the custom prefix", plays[0]["name"])
	}
}

func TestBuildPlaybookNeverUsesShell(t *testing.T) {
	var states []HostUpdateState
	for _, manager := range []string{"apt", "dnf", "apk", "bootc", "rpm-ostree", "alien"} {
		states = append(states, HostUpdateState{
			HostID: manager, Hostname: manager + "-host", Manager: manager, HasData: true,
			Updates: []Update{{Name: "pkg"}}, RunningWorkloads: 1,
		})
	}
	document := renderPlaybook(t, BuildPlan(states, fixedOptions()), PlaybookOptions{})
	if strings.Contains(document, "ansible.builtin.shell") {
		t.Errorf("playbook uses ansible.builtin.shell:\n%s", document)
	}
}

func TestBuildPlaybookArgvIsFixedConstants(t *testing.T) {
	allowed := map[string]bool{
		"apt-get": true, "-s": true, "-o": true, "Debug::NoLocking=1": true,
		"upgrade": true, "dnf": true, "-q": true, "check-update": true,
		"apk": true, "version": true, "-l": true, "<": true, "--no-cache": true,
		"bootc": true, "status": true, "rpm-ostree": true,
	}
	plan := oneHostPlan(HostUpdateState{
		HostID: "h1", Hostname: "web-01", Manager: " DNF ", HasData: true,
		Updates:          []Update{{Name: "kernel; reboot"}},
		RebootRequired:   true,
		RunningWorkloads: 1,
	})
	document := renderPlaybook(t, plan, PlaybookOptions{})

	var decoded any
	if err := yaml.Unmarshal([]byte(document), &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var argvLists [][]string
	var walk func(any)
	walk = func(value any) {
		switch typed := value.(type) {
		case map[string]any:
			if raw, ok := typed["argv"]; ok {
				var argv []string
				for _, item := range raw.([]any) {
					argv = append(argv, item.(string))
				}
				argvLists = append(argvLists, argv)
			}
			for _, child := range typed {
				walk(child)
			}
		case []any:
			for _, child := range typed {
				walk(child)
			}
		}
	}
	walk(decoded)

	if len(argvLists) == 0 {
		t.Fatal("no argv lists found; the test would be vacuous")
	}
	for _, argv := range argvLists {
		for _, item := range argv {
			if !allowed[item] {
				t.Errorf("argv contains %q, which is not a fixed table constant", item)
			}
			for _, cached := range []string{"web-01", "kernel; reboot", " DNF "} {
				if strings.Contains(item, cached) {
					t.Errorf("cached string %q appears inside argv %v", cached, argv)
				}
			}
		}
	}
	foundDnf := false
	for _, argv := range argvLists {
		if len(argv) == 3 && argv[0] == "dnf" && argv[1] == "-q" && argv[2] == "check-update" {
			foundDnf = true
		}
	}
	if !foundDnf {
		t.Errorf("normalized manager did not select the fixed dnf argv: %v", argvLists)
	}
}

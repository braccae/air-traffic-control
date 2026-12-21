package podman

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/ssh"
	"air-traffic-control/backend/pkg/types"
)

// pruneFakeRunner is an offline CommandRunner: it records every command and
// answers through run, so no test ever touches a host.
type pruneFakeRunner struct {
	commands []string
	run      func(command string) (string, error)
}

func (f *pruneFakeRunner) RunCommand(_ ssh.Config, command string) (string, error) {
	f.commands = append(f.commands, command)
	if f.run != nil {
		return f.run(command)
	}
	return "", nil
}

func (f *pruneFakeRunner) rmiCommands() []string {
	var out []string
	for _, command := range f.commands {
		if strings.Contains(command, "podman rmi") {
			out = append(out, command)
		}
	}
	return out
}

// pruneHostRunner answers the rootful image and container reads with the given
// JSON and every other probe with empty output, so the manager sees only the
// rootful store with no unprivileged users.
func pruneHostRunner(imagesJSON, containersJSON string) *pruneFakeRunner {
	return &pruneFakeRunner{run: func(command string) (string, error) {
		switch {
		case strings.Contains(command, "libpod/images/json"):
			return imagesJSON, nil
		case strings.Contains(command, "containers/json?all=true"):
			return containersJSON, nil
		default:
			return "", nil
		}
	}}
}

const (
	pruneIDOne = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	pruneIDTwo = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func pruneHostPlan(t *testing.T, imagesJSON string) PrunePlan {
	t.Helper()
	images, err := parseImagesJSON(imagesJSON, "root", 0)
	if err != nil {
		t.Fatalf("parseImagesJSON: %v", err)
	}
	usages, _ := ClassifyImages(images, nil)
	return BuildPrunePlan(usages)
}

func TestIsValidPruneHash(t *testing.T) {
	for _, valid := range []string{"e3b0c44298fc1c14", "  e3b0c44298fc1c14  "} {
		if !IsValidPruneHash(valid) {
			t.Errorf("%q must be valid", valid)
		}
	}
	for _, invalid := range []string{"", "E3B0C44298FC1C14", "e3b0c44298fc1c1", "e3b0c44298fc1c144", "zzzzzzzzzzzzzzzz", "e3b0c44298fc1c1g"} {
		if IsValidPruneHash(invalid) {
			t.Errorf("%q must be invalid", invalid)
		}
	}
}

func TestVerifyPruneConfirmation(t *testing.T) {
	plan := BuildPrunePlan([]ImageUsage{pruneUsage(pruneImage("abc", 10), false)})
	empty := BuildPrunePlan(nil)

	cases := []struct {
		name  string
		plan  PrunePlan
		input string
		ok    bool
	}{
		{"matching hash", plan, plan.PlanHash, true},
		{"surrounding spaces are tolerated", plan, "  " + plan.PlanHash + " ", true},
		{"empty plan with its own hash", empty, empty.PlanHash, true},
		{"wrong hash", plan, "0000000000000000", false},
		{"uppercase hash", plan, strings.ToUpper(plan.PlanHash), false},
		{"short hash", plan, plan.PlanHash[:15], false},
		{"empty hash", plan, "", false},
		{"empty plan with a foreign hash", empty, plan.PlanHash, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := VerifyPruneConfirmation(tc.plan, tc.input)
			if tc.ok {
				if err != nil {
					t.Fatalf("expected nil, got %v", err)
				}
				return
			}
			if !errors.Is(err, ErrPrunePlanChanged) {
				t.Fatalf("expected ErrPrunePlanChanged, got %v", err)
			}
			if !strings.Contains(err.Error(), tc.plan.PlanHash) {
				t.Errorf("error %q must report the current hash %q", err, tc.plan.PlanHash)
			}
		})
	}
}

func TestPruneTargets(t *testing.T) {
	store := func(id, user string, uid int, rootless bool, size int64) types.PodmanImage {
		return types.PodmanImage{ID: id, User: user, UID: uid, Rootless: rootless, Size: size, Dangling: true}
	}
	plan := func(images ...types.PodmanImage) PrunePlan {
		return PrunePlan{Candidates: images}
	}

	empty := PruneTargets(PrunePlan{})
	if len(empty) != 0 || empty == nil {
		t.Errorf("expected a non-nil empty slice, got %#v", empty)
	}

	one := PruneTargets(plan(store("a", "root", 0, false, 10), store("b", "root", 0, false, 20)))
	if len(one) != 1 || one[0].User != "root" || one[0].UID != 0 || one[0].Rootless || one[0].Bytes != 30 {
		t.Fatalf("expected one rootful target with 30 bytes, got %#v", one)
	}
	if len(one[0].IDs) != 2 || one[0].IDs[0] != "a" || one[0].IDs[1] != "b" {
		t.Errorf("expected plan order a, b, got %v", one[0].IDs)
	}

	twoStores := PruneTargets(plan(store("shared", "alice", 1000, true, 5), store("shared", "root", 0, false, 7)))
	if len(twoStores) != 2 {
		t.Fatalf("the same ID in two stores must stay two targets, got %#v", twoStores)
	}
	if twoStores[0].Rootless || !twoStores[1].Rootless || twoStores[1].User != "alice" {
		t.Errorf("expected rootful first then alice, got %#v", twoStores)
	}

	deduped := PruneTargets(plan(store("dup", "alice", 1000, true, 5), store("dup", "alice", 1000, true, 5), store("other", "alice", 1000, true, 2)))
	if len(deduped) != 1 || len(deduped[0].IDs) != 2 || deduped[0].Bytes != 7 {
		t.Fatalf("expected exact IDs deduped within the store, got %#v", deduped)
	}

	ordered := PruneTargets(plan(
		store("1", "bob", 1001, true, 1),
		store("2", "alice", 1001, true, 1),
		store("3", "alice", 1000, true, 1),
		store("4", "root", 0, false, 1),
	))
	got := []string{}
	for _, target := range ordered {
		got = append(got, target.User)
	}
	want := []string{"root", "alice", "alice", "bob"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("target order = %v, want %v", got, want)
	}
	if ordered[1].UID != 1000 || ordered[2].UID != 1001 {
		t.Errorf("expected UID ascending inside one user, got %#v", ordered)
	}
}

func TestPruneRemoveCommand(t *testing.T) {
	rootful := PruneTarget{User: "root", UID: 0}
	id64 := strings.Repeat("a", 64)
	id12 := strings.Repeat("b", 12)

	cmd, err := PruneRemoveCommand(rootful, id64)
	want := "run0 --background=no podman rmi " + id64 + " 2>&1 || sudo -n podman rmi " + id64 + " 2>&1 || doas -n podman rmi " + id64 + " 2>&1 || podman rmi " + id64 + " 2>&1"
	if err != nil || cmd != want {
		t.Fatalf("rootful command = %q, %v; want %q", cmd, err, want)
	}

	if cmd, err := PruneRemoveCommand(rootful, id12); err != nil || !strings.Contains(cmd, "podman rmi "+id12) {
		t.Errorf("12-char ID must be accepted: %q, %v", cmd, err)
	}
	stripped, err := PruneRemoveCommand(rootful, "sha256:"+id64)
	if err != nil || strings.Contains(stripped, "sha256:") || !strings.Contains(stripped, id64) {
		t.Errorf("sha256: prefix must be stripped: %q, %v", stripped, err)
	}

	rootless := PruneTarget{Rootless: true, User: "alice", UID: 1000}
	userCmd, err := PruneRemoveCommand(rootless, id64)
	if err != nil {
		t.Fatalf("rootless command: %v", err)
	}
	for _, fragment := range []string{"XDG_RUNTIME_DIR=/run/user/1000", "--user alice", "-u alice", "podman rmi " + id64} {
		if !strings.Contains(userCmd, fragment) {
			t.Errorf("rootless command %q must contain %q", userCmd, fragment)
		}
	}

	for _, target := range []PruneTarget{rootful, rootless} {
		cmd, err := PruneRemoveCommand(target, id64)
		if err != nil {
			t.Fatalf("build command: %v", err)
		}
		for _, forbidden := range []string{"--force", " -f", "image prune", " -a", ";"} {
			if strings.Contains(cmd, forbidden) {
				t.Errorf("command %q must not contain %q", cmd, forbidden)
			}
		}
	}

	for _, bad := range []string{"", "-f", "--force", "; rm -rf /", "abc def", strings.ToUpper(id64), strings.Repeat("a", 11), strings.Repeat("a", 65), "zzzzzzzzzzzz"} {
		if cmd, err := PruneRemoveCommand(rootful, bad); err == nil || cmd != "" {
			t.Errorf("ID %q must be rejected, got %q, %v", bad, cmd, err)
		}
	}

	for _, user := range []string{"", "Alice", "root; rm -rf /", "9lives", "with space"} {
		if cmd, err := PruneRemoveCommand(PruneTarget{Rootless: true, User: user, UID: 1000}, id64); err == nil || cmd != "" {
			t.Errorf("user %q must be rejected, got %q, %v", user, cmd, err)
		}
	}
	if cmd, err := PruneRemoveCommand(PruneTarget{Rootless: true, User: "alice", UID: -1}, id64); err == nil || cmd != "" {
		t.Errorf("negative uid must be rejected, got %q, %v", cmd, err)
	}
}

func TestPruneReportAddRemovedAndAddFailure(t *testing.T) {
	var report PruneReport
	report.AddRemoved(types.PodmanImage{ID: "ok", User: "alice", UID: 1000, Rootless: true, Size: 100})
	report.AddRemoved(types.PodmanImage{ID: "negative", Size: -5})
	report.AddFailure(types.PodmanImage{ID: "bad"}, errors.New("rmi refused"))
	report.AddFailure(types.PodmanImage{ID: "nil-err"}, nil)

	if len(report.Removed) != 2 || report.Removed[0].Size != 100 || report.Removed[1].Size != 0 {
		t.Errorf("removals = %#v", report.Removed)
	}
	if report.FreedBytes != 100 {
		t.Errorf("FreedBytes = %d, want 100 (negative clamped, failures ignored)", report.FreedBytes)
	}
	if len(report.Failed) != 2 || report.Failed[0].Error != "rmi refused" || report.Failed[1].Error != "unknown error" {
		t.Errorf("failures = %#v", report.Failed)
	}
}

func TestPruneImages_ContextCanceled(t *testing.T) {
	runner := pruneHostRunner("[]", "[]")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := NewManager(runner, ssh.Config{}).PruneImages(ctx, emptyPlanHash()); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if len(runner.commands) != 0 {
		t.Errorf("a canceled context must run no command, got %v", runner.commands)
	}
}

func TestPruneImages_ImageReadFailure(t *testing.T) {
	runner := &pruneFakeRunner{run: func(command string) (string, error) {
		if strings.Contains(command, "libpod/images/json") {
			return "", errors.New("ssh refused")
		}
		return "", nil
	}}

	_, err := NewManager(runner, ssh.Config{}).PruneImages(context.Background(), emptyPlanHash())
	if err == nil {
		t.Fatal("expected the image read failure")
	}
	if len(runner.rmiCommands()) != 0 {
		t.Errorf("no removal may run after a failed read: %v", runner.commands)
	}
}

func TestPruneImages_ContainerReadFailure(t *testing.T) {
	runner := &pruneFakeRunner{run: func(command string) (string, error) {
		switch {
		case strings.Contains(command, "libpod/images/json"):
			return "[]", nil
		case strings.Contains(command, "containers/json?all=true"):
			return "", errors.New("ssh refused")
		case strings.Contains(command, "ps -eo uid,user:32,args"):
			return "", errors.New("probe refused")
		default:
			return "", nil
		}
	}}

	if _, err := NewManager(runner, ssh.Config{}).PruneImages(context.Background(), emptyPlanHash()); err == nil || !strings.Contains(err.Error(), "failed to list containers") {
		t.Fatalf("expected a container read error, got %v", err)
	}
}

func TestPruneImages_HashMismatchRunsNothing(t *testing.T) {
	imagesJSON := `[{"Id":"` + pruneIDOne + `","Size":100}]`
	runner := pruneHostRunner(imagesJSON, "[]")
	plan := pruneHostPlan(t, imagesJSON)

	report, err := NewManager(runner, ssh.Config{}).PruneImages(context.Background(), "0000000000000000")
	if !errors.Is(err, ErrPrunePlanChanged) {
		t.Fatalf("expected ErrPrunePlanChanged, got %v", err)
	}
	if report.PlanHash != plan.PlanHash {
		t.Errorf("report hash = %q, want the current %q", report.PlanHash, plan.PlanHash)
	}
	if len(report.Removed) != 0 || len(report.Failed) != 0 || report.FreedBytes != 0 {
		t.Errorf("nothing may be booked on a mismatch: %#v", report)
	}
	if rmi := runner.rmiCommands(); len(rmi) != 0 {
		t.Fatalf("hash mismatch must run ZERO removals, got %v", rmi)
	}
}

func TestPruneImages_MatchRemovesEveryCandidate(t *testing.T) {
	imagesJSON := `[{"Id":"` + pruneIDOne + `","Size":100},{"Id":"` + pruneIDTwo + `","Size":50}]`
	runner := pruneHostRunner(imagesJSON, "[]")
	plan := pruneHostPlan(t, imagesJSON)

	report, err := NewManager(runner, ssh.Config{}).PruneImages(context.Background(), plan.PlanHash)
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	rmi := runner.rmiCommands()
	if len(rmi) != 2 || len(report.Removed) != 2 {
		t.Fatalf("expected one removal per candidate, got commands=%v report=%#v", rmi, report)
	}
	if report.FreedBytes != 150 || report.PlanHash != plan.PlanHash {
		t.Errorf("FreedBytes = %d, PlanHash = %q", report.FreedBytes, report.PlanHash)
	}
	if !strings.Contains(rmi[0], pruneIDOne) || !strings.Contains(rmi[1], pruneIDTwo) {
		t.Errorf("removals must follow plan order: %v", rmi)
	}
}

func TestPruneImages_FailingIDIsRecordedAndLaterIDsStillRun(t *testing.T) {
	imagesJSON := `[{"Id":"` + pruneIDOne + `","Size":100},{"Id":"` + pruneIDTwo + `","Size":50}]`
	runner := pruneHostRunner(imagesJSON, "[]")
	runner.run = func(command string) (string, error) {
		switch {
		case strings.Contains(command, "libpod/images/json"):
			return imagesJSON, nil
		case strings.Contains(command, "containers/json?all=true"):
			return "[]", nil
		case strings.Contains(command, "podman rmi "+pruneIDOne):
			return "", errors.New("image is in use")
		default:
			return "", nil
		}
	}
	plan := pruneHostPlan(t, imagesJSON)

	report, err := NewManager(runner, ssh.Config{}).PruneImages(context.Background(), plan.PlanHash)
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if len(report.Failed) != 1 || report.Failed[0].ID != pruneIDOne || !strings.Contains(report.Failed[0].Error, "in use") {
		t.Errorf("expected the first removal recorded as failed, got %#v", report.Failed)
	}
	if len(report.Removed) != 1 || report.Removed[0].ID != pruneIDTwo || report.FreedBytes != 50 {
		t.Errorf("later IDs must still run: %#v", report)
	}
	if len(runner.rmiCommands()) != 2 {
		t.Errorf("both removals must be attempted: %v", runner.rmiCommands())
	}
}

func TestPruneImages_InvalidCandidateIDIsRecordedNotRun(t *testing.T) {
	imagesJSON := `[{"Id":"short","Size":10}]`
	runner := pruneHostRunner(imagesJSON, "[]")
	plan := pruneHostPlan(t, imagesJSON)

	report, err := NewManager(runner, ssh.Config{}).PruneImages(context.Background(), plan.PlanHash)
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if len(report.Failed) != 1 || !strings.Contains(report.Failed[0].Error, "invalid image id") {
		t.Errorf("expected an invalid-id failure, got %#v", report.Failed)
	}
	if len(runner.rmiCommands()) != 0 {
		t.Errorf("an invalid ID must never reach a command: %v", runner.commands)
	}
}

func TestPruneImages_ContextCanceledAfterImageRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	runner := &pruneFakeRunner{run: func(command string) (string, error) {
		if strings.Contains(command, "libpod/images/json") {
			cancel()
			return "[]", nil
		}
		return "", nil
	}}

	if _, err := NewManager(runner, ssh.Config{}).PruneImages(ctx, emptyPlanHash()); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if len(runner.rmiCommands()) != 0 {
		t.Errorf("no removal may run on a canceled context: %v", runner.commands)
	}
}

func TestPruneImages_ContextCanceledBetweenRemovals(t *testing.T) {
	imagesJSON := `[{"Id":"` + pruneIDOne + `","Size":100},{"Id":"` + pruneIDTwo + `","Size":50}]`
	plan := pruneHostPlan(t, imagesJSON)
	ctx, cancel := context.WithCancel(context.Background())
	runner := &pruneFakeRunner{run: func(command string) (string, error) {
		switch {
		case strings.Contains(command, "libpod/images/json"):
			return imagesJSON, nil
		case strings.Contains(command, "containers/json?all=true"):
			return "[]", nil
		case strings.Contains(command, "podman rmi "):
			cancel()
			return "", nil
		default:
			return "", nil
		}
	}}

	report, err := NewManager(runner, ssh.Config{}).PruneImages(ctx, plan.PlanHash)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if len(report.Removed) != 1 || len(runner.rmiCommands()) != 1 {
		t.Errorf("the loop must stop before the second removal: report=%#v commands=%v", report, runner.rmiCommands())
	}
}

func TestPruneImages_EmptyPlanRunsNothing(t *testing.T) {
	runner := pruneHostRunner("[]", "[]")
	plan := pruneHostPlan(t, "[]")

	report, err := NewManager(runner, ssh.Config{}).PruneImages(context.Background(), plan.PlanHash)
	if err != nil {
		t.Fatalf("PruneImages: %v", err)
	}
	if len(runner.rmiCommands()) != 0 || len(report.Removed) != 0 || len(report.Failed) != 0 || report.FreedBytes != 0 {
		t.Errorf("an empty plan must run nothing: commands=%v report=%#v", runner.commands, report)
	}
	if report.PlanHash != plan.PlanHash {
		t.Errorf("report hash = %q, want %q", report.PlanHash, plan.PlanHash)
	}
}

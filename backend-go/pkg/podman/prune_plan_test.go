package podman

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"air-traffic-control/backend/pkg/types"
)

// pruneImage builds an image for the prune plan tests. dangling is derived
// from the tags exactly like ClassifyImages does.
func pruneImage(id string, size int64, tags ...string) types.PodmanImage {
	return types.PodmanImage{ID: id, RepoTags: tags, Size: size, Dangling: len(tags) == 0, User: "root", UID: 0, Rootless: false}
}

func pruneUsage(img types.PodmanImage, inUse bool) ImageUsage {
	return ImageUsage{Image: img, InUse: inUse}
}

func emptyPlanHash() string {
	sum := sha256.Sum256(nil)
	return hex.EncodeToString(sum[:])[:16]
}

func TestBuildPrunePlan_EmptyInput(t *testing.T) {
	plan := BuildPrunePlan(nil)

	if plan.Policy != PrunePolicyDanglingOnly {
		t.Errorf("Policy = %q, want %q", plan.Policy, PrunePolicyDanglingOnly)
	}
	if plan.Candidates == nil {
		t.Error("Candidates must be non-nil so the JSON is []")
	}
	if len(plan.Candidates) != 0 {
		t.Errorf("expected no candidates, got %+v", plan.Candidates)
	}
	if plan.CandidateBytes != 0 || plan.InUseSkipped != 0 || plan.TaggedSkipped != 0 {
		t.Errorf("expected zero counters, got %+v", plan)
	}
	if plan.PlanHash != emptyPlanHash() || plan.PlanHash != "e3b0c44298fc1c14" {
		t.Errorf("PlanHash = %q, want the hash of the empty string", plan.PlanHash)
	}
}

func TestBuildPrunePlan_Classification(t *testing.T) {
	cases := []struct {
		name          string
		img           types.PodmanImage
		inUse         bool
		wantCandidate bool
		wantInUse     int
		wantTagged    int
	}{
		{"dangling unused is a candidate", pruneImage("a", 10), false, true, 0, 0},
		{"dangling in use is skipped", pruneImage("b", 10), true, false, 1, 0},
		{"tagged unused is never pruned", pruneImage("c", 10, "nginx:1"), false, false, 0, 1},
		{"tagged in use counts nowhere", pruneImage("d", 10, "nginx:1"), true, false, 0, 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := BuildPrunePlan([]ImageUsage{pruneUsage(tc.img, tc.inUse)})
			if got := len(plan.Candidates); (got == 1) != tc.wantCandidate {
				t.Errorf("candidates = %d, want candidate %v", got, tc.wantCandidate)
			}
			if plan.InUseSkipped != tc.wantInUse {
				t.Errorf("InUseSkipped = %d, want %d", plan.InUseSkipped, tc.wantInUse)
			}
			if plan.TaggedSkipped != tc.wantTagged {
				t.Errorf("TaggedSkipped = %d, want %d", plan.TaggedSkipped, tc.wantTagged)
			}
		})
	}
}

func TestBuildPrunePlan_SameIDInTwoStoresKeepsBoth(t *testing.T) {
	rootful := pruneImage("shared", 100)
	alice := types.PodmanImage{ID: "shared", Size: 50, Dangling: true, User: "alice", UID: 1000, Rootless: true}
	plan := BuildPrunePlan([]ImageUsage{pruneUsage(alice, false), pruneUsage(rootful, false)})

	if len(plan.Candidates) != 2 {
		t.Fatalf("expected both stores kept for a shared ID, got %+v", plan.Candidates)
	}
	if plan.Candidates[0].User != "root" || plan.Candidates[1].User != "alice" {
		t.Errorf("expected size-descending store order root then alice, got %+v", plan.Candidates)
	}
	if plan.CandidateBytes != 150 {
		t.Errorf("CandidateBytes = %d, want 150", plan.CandidateBytes)
	}
}

func TestBuildPrunePlan_Ordering(t *testing.T) {
	store := func(user string, uid int, rootless bool) types.PodmanImage {
		return types.PodmanImage{ID: "shared", Size: 100, Dangling: true, User: user, UID: uid, Rootless: rootless}
	}
	plan := BuildPrunePlan([]ImageUsage{
		pruneUsage(store("bob", 1000, true), false),
		pruneUsage(pruneImage("z", 200), false),
		pruneUsage(store("alice", 1001, true), false),
		pruneUsage(pruneImage("b", 300), false),
		pruneUsage(store("root", 0, false), false),
		pruneUsage(pruneImage("a", 300), false),
		pruneUsage(store("alice", 1000, true), false),
	})

	want := []string{"a", "b", "z", "shared", "shared", "shared", "shared"}
	if len(plan.Candidates) != len(want) {
		t.Fatalf("expected %d candidates, got %d", len(want), len(plan.Candidates))
	}
	for i, id := range want {
		if plan.Candidates[i].ID != id {
			t.Fatalf("candidate %d ID = %q, want %q (%+v)", i, plan.Candidates[i].ID, id, plan.Candidates)
		}
	}
	users := []string{plan.Candidates[3].User, plan.Candidates[4].User, plan.Candidates[5].User, plan.Candidates[6].User}
	wantUsers := []string{"root", "alice", "alice", "bob"}
	for i := range wantUsers {
		if users[i] != wantUsers[i] {
			t.Fatalf("store order = %v, want %v", users, wantUsers)
		}
	}
	if plan.Candidates[4].UID != 1000 || plan.Candidates[5].UID != 1001 {
		t.Errorf("expected UID ascending inside one user, got %+v", plan.Candidates)
	}
}

func TestBuildPrunePlan_NegativeSizeClampsToZero(t *testing.T) {
	plan := BuildPrunePlan([]ImageUsage{pruneUsage(pruneImage("negative", -5), false)})

	if len(plan.Candidates) != 1 || plan.Candidates[0].Size != 0 {
		t.Errorf("expected the candidate size clamped to 0, got %+v", plan.Candidates)
	}
	if plan.CandidateBytes != 0 {
		t.Errorf("CandidateBytes = %d, want 0", plan.CandidateBytes)
	}
}

func TestBuildPrunePlan_Hash(t *testing.T) {
	base := types.PodmanImage{ID: "id-1", Size: 10, Dangling: true, User: "alice", UID: 1000, Rootless: true}
	hash := func(img types.PodmanImage) string {
		return BuildPrunePlan([]ImageUsage{pruneUsage(img, false)}).PlanHash
	}

	baseHash := hash(base)
	if len(baseHash) != 16 {
		t.Fatalf("PlanHash = %q, want 16 chars", baseHash)
	}
	for _, r := range baseHash {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			t.Fatalf("PlanHash %q is not lowercase hex", baseHash)
		}
	}

	permuted := BuildPrunePlan([]ImageUsage{
		pruneUsage(pruneImage("second", 20), false),
		pruneUsage(base, false),
	})
	reordered := BuildPrunePlan([]ImageUsage{
		pruneUsage(base, false),
		pruneUsage(pruneImage("second", 20), false),
	})
	if permuted.PlanHash != reordered.PlanHash {
		t.Errorf("hash must be stable across input permutations: %q != %q", permuted.PlanHash, reordered.PlanHash)
	}

	changed := map[string]types.PodmanImage{
		"id":       {ID: "id-2", Size: 10, Dangling: true, User: "alice", UID: 1000, Rootless: true},
		"size":     {ID: "id-1", Size: 11, Dangling: true, User: "alice", UID: 1000, Rootless: true},
		"user":     {ID: "id-1", Size: 10, Dangling: true, User: "bob", UID: 1000, Rootless: true},
		"rootless": {ID: "id-1", Size: 10, Dangling: true, User: "alice", UID: 1000, Rootless: false},
	}
	for field, img := range changed {
		if got := hash(img); got == baseHash {
			t.Errorf("hash must change with %s, got %q", field, got)
		}
	}
}

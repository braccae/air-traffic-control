package podman

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"air-traffic-control/backend/pkg/types"
)

// PrunePolicyDanglingOnly removes only images with no tags and no container.
const PrunePolicyDanglingOnly = "dangling-only"

// PrunePlan is the read-only removal plan for one host. It names exactly what
// the policy would remove, what it refuses to touch, and the bytes at stake.
// Nothing in it mutates the host: it is a description of a future action.
type PrunePlan struct {
	Policy         string              `json:"policy"`
	Candidates     []types.PodmanImage `json:"candidates"`
	CandidateBytes int64               `json:"candidateBytes"`
	InUseSkipped   int                 `json:"inUseSkipped"`  // dangling but referenced by a container
	TaggedSkipped  int                 `json:"taggedSkipped"` // unused but tagged: never pruned by this policy
	// PlanHash is a non-secret, non-authenticating confirmation token: it only
	// proves the plan the user saw is the plan being confirmed.
	PlanHash string `json:"planHash"`
}

// BuildPrunePlan derives the plan from the classification. Deterministic: the
// same usages always produce the same candidates, ordering and hash. A
// candidate must be dangling AND unused in its own store; a negative size is
// invalid and is clamped to 0 so the row, the byte total and the hash agree.
func BuildPrunePlan(usages []ImageUsage) PrunePlan {
	plan := PrunePlan{Policy: PrunePolicyDanglingOnly, Candidates: []types.PodmanImage{}}

	for _, usage := range usages {
		img := usage.Image
		if img.Size < 0 {
			img.Size = 0
		}
		switch {
		case img.Dangling && usage.InUse:
			plan.InUseSkipped++
		case img.Dangling:
			plan.Candidates = append(plan.Candidates, img)
			plan.CandidateBytes += img.Size
		case !usage.InUse:
			plan.TaggedSkipped++
		}
	}

	sort.SliceStable(plan.Candidates, func(i, j int) bool {
		a, b := plan.Candidates[i], plan.Candidates[j]
		if a.Size != b.Size {
			return a.Size > b.Size
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		if a.Rootless != b.Rootless {
			return !a.Rootless
		}
		if a.User != b.User {
			return a.User < b.User
		}
		return a.UID < b.UID
	})

	plan.PlanHash = prunePlanHash(plan.Candidates)
	return plan
}

// prunePlanHash is the first 16 lowercase hex chars of sha256 over the sorted
// candidate lines "<rootless>|<user>|<uid>|<id>|<size>", joined with "\n" and
// without a trailing newline. An empty plan hashes the empty string.
func prunePlanHash(candidates []types.PodmanImage) string {
	lines := make([]string, 0, len(candidates))
	for _, img := range candidates {
		lines = append(lines, fmt.Sprintf("%t|%s|%d|%s|%d", img.Rootless, img.User, img.UID, img.ID, img.Size))
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])[:16]
}

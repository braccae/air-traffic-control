package podman

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"air-traffic-control/backend/pkg/types"
)

// ErrPrunePlanChanged reports that the hash the user confirmed no longer
// matches the host's current prune plan. Nothing is removed when it is
// returned: the caller must show the fresh plan instead.
var ErrPrunePlanChanged = errors.New("prune plan changed since preview")

var (
	pruneHashPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)
	pruneIDPattern   = regexp.MustCompile(`^[0-9a-f]{12,64}$`)
	pruneUserPattern = regexp.MustCompile(`^[a-z_][a-z0-9_-]*$`)
)

// IsValidPruneHash reports whether value has the shape of a plan hash: exactly
// 16 lowercase hex characters, with only surrounding spaces tolerated.
func IsValidPruneHash(value string) bool {
	return pruneHashPattern.MatchString(strings.TrimSpace(value))
}

// VerifyPruneConfirmation checks the hash echoed by the user against the plan
// freshly re-read from the host. A malformed hash and a mismatch both wrap
// ErrPrunePlanChanged and report the current plan hash.
func VerifyPruneConfirmation(plan PrunePlan, confirmHash string) error {
	hash := strings.TrimSpace(confirmHash)
	if !pruneHashPattern.MatchString(hash) || hash != plan.PlanHash {
		return fmt.Errorf("%w: current plan hash is %s", ErrPrunePlanChanged, plan.PlanHash)
	}
	return nil
}

// PruneTarget is one image store's share of a prune plan: the exact image IDs
// to remove, in plan order, and the bytes they account for.
type PruneTarget struct {
	Rootless bool     `json:"rootless"`
	User     string   `json:"user"`
	UID      int      `json:"uid"`
	IDs      []string `json:"ids"`
	Bytes    int64    `json:"bytes"`
}

type pruneStoreKey struct {
	rootless bool
	user     string
	uid      int
}

// PruneTargets groups the plan's candidates by store identity (rootless, user,
// uid). Plan order is kept inside each store, exact duplicate IDs are removed
// once per store, and the same image ID in two stores stays two targets.
// Rootful targets come first, then rootless ones by user and UID.
func PruneTargets(plan PrunePlan) []PruneTarget {
	targets := []PruneTarget{}
	index := map[pruneStoreKey]int{}
	seen := map[pruneStoreKey]map[string]bool{}
	for _, img := range plan.Candidates {
		key := pruneStoreKey{rootless: img.Rootless, user: img.User, uid: img.UID}
		idx, ok := index[key]
		if !ok {
			idx = len(targets)
			index[key] = idx
			seen[key] = map[string]bool{}
			targets = append(targets, PruneTarget{Rootless: img.Rootless, User: img.User, UID: img.UID, IDs: []string{}})
		}
		if seen[key][img.ID] {
			continue
		}
		seen[key][img.ID] = true
		targets[idx].IDs = append(targets[idx].IDs, img.ID)
		if img.Size > 0 {
			targets[idx].Bytes += img.Size
		}
	}
	sort.SliceStable(targets, func(i, j int) bool {
		a, b := targets[i], targets[j]
		if a.Rootless != b.Rootless {
			return !a.Rootless
		}
		if a.User != b.User {
			return a.User < b.User
		}
		return a.UID < b.UID
	})
	return targets
}

// PruneRemoveCommand validates one image ID and builds the fixed `podman rmi`
// command for its store. The ID must be 12-64 lowercase hex characters after an
// optional sha256: prefix; every escalation branch runs exactly `podman rmi`
// without --force, so an image a container started using meanwhile survives.
func PruneRemoveCommand(target PruneTarget, imageID string) (string, error) {
	id := strings.TrimPrefix(strings.TrimSpace(imageID), "sha256:")
	if !pruneIDPattern.MatchString(id) {
		return "", fmt.Errorf("invalid image id %q", imageID)
	}
	rmi := "podman rmi " + id + " 2>&1"
	if !target.Rootless {
		return "run0 --background=no " + rmi + " || sudo -n " + rmi + " || doas -n " + rmi + " || " + rmi, nil
	}
	user := strings.TrimSpace(target.User)
	if !pruneUserPattern.MatchString(user) {
		return "", fmt.Errorf("invalid store user %q", target.User)
	}
	if target.UID < 0 {
		return "", fmt.Errorf("invalid store uid %d", target.UID)
	}
	return fmt.Sprintf(
		"run0 --background=no --user %s %s || sudo -n -u %s XDG_RUNTIME_DIR=/run/user/%d %s || doas -n -u %s XDG_RUNTIME_DIR=/run/user/%d %s || %s",
		user, rmi, user, target.UID, rmi, user, target.UID, rmi, rmi,
	), nil
}

// PruneRemoval records one image that was removed.
type PruneRemoval struct {
	ID       string `json:"id"`
	User     string `json:"user"`
	UID      int    `json:"uid"`
	Rootless bool   `json:"rootless"`
	Size     int64  `json:"size"`
}

// PruneFailure records one image that could not be removed and why.
type PruneFailure struct {
	ID       string `json:"id"`
	User     string `json:"user"`
	UID      int    `json:"uid"`
	Rootless bool   `json:"rootless"`
	Error    string `json:"error"`
}

// PruneReport is the outcome of one confirmed prune: the plan hash it ran
// against, what was removed, what failed and the bytes actually freed.
type PruneReport struct {
	PlanHash   string         `json:"planHash"`
	Removed    []PruneRemoval `json:"removed"`
	Failed     []PruneFailure `json:"failed"`
	FreedBytes int64          `json:"freedBytes"`
}

// AddRemoved books a successful removal. Only removals add to FreedBytes, and
// a negative size is clamped to 0.
func (r *PruneReport) AddRemoved(img types.PodmanImage) {
	size := img.Size
	if size < 0 {
		size = 0
	}
	r.Removed = append(r.Removed, PruneRemoval{ID: img.ID, User: img.User, UID: img.UID, Rootless: img.Rootless, Size: size})
	r.FreedBytes += size
}

// AddFailure books a failed removal. It never touches FreedBytes.
func (r *PruneReport) AddFailure(img types.PodmanImage, err error) {
	message := "unknown error"
	if err != nil {
		message = err.Error()
	}
	r.Failed = append(r.Failed, PruneFailure{ID: img.ID, User: img.User, UID: img.UID, Rootless: img.Rootless, Error: message})
}

// PruneImages re-reads every image store and container on the host, rebuilds
// the dangling-only plan and removes exactly its candidates when confirmHash
// matches the current plan. The fresh read is the safety property: a plan that
// changed since the preview is refused with ErrPrunePlanChanged before any
// command runs. One failed removal is recorded and does not stop the rest.
func (m *Manager) PruneImages(ctx context.Context, confirmHash string) (PruneReport, error) {
	if err := ctx.Err(); err != nil {
		return PruneReport{}, err
	}
	images, err := m.ListAllImages()
	if err != nil {
		return PruneReport{}, err
	}
	if err := ctx.Err(); err != nil {
		return PruneReport{}, err
	}
	containers, err := m.ListAllContainers()
	if err != nil {
		return PruneReport{}, fmt.Errorf("failed to list containers before prune: %w", err)
	}

	usages, _ := ClassifyImages(images, containers)
	plan := BuildPrunePlan(usages)
	report := PruneReport{PlanHash: plan.PlanHash}
	if err := VerifyPruneConfirmation(plan, confirmHash); err != nil {
		return report, err
	}

	byStore := map[pruneStoreKey]map[string]types.PodmanImage{}
	for _, img := range plan.Candidates {
		key := pruneStoreKey{rootless: img.Rootless, user: img.User, uid: img.UID}
		if byStore[key] == nil {
			byStore[key] = map[string]types.PodmanImage{}
		}
		if _, exists := byStore[key][img.ID]; !exists {
			byStore[key][img.ID] = img
		}
	}

	for _, target := range PruneTargets(plan) {
		for _, id := range target.IDs {
			if err := ctx.Err(); err != nil {
				return report, err
			}
			img := byStore[pruneStoreKey{rootless: target.Rootless, user: target.User, uid: target.UID}][id]
			cmd, err := PruneRemoveCommand(target, id)
			if err != nil {
				report.AddFailure(img, err)
				continue
			}
			if _, err := m.sshMgr.RunCommand(m.cfg, cmd); err != nil {
				report.AddFailure(img, err)
				continue
			}
			report.AddRemoved(img)
		}
	}
	return report, nil
}

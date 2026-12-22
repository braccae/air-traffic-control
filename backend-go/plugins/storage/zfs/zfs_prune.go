package zfs

import (
	"fmt"
	"strings"
)

// maxPruneTargets caps the destroy list, the same cap as the advisory
// retention plan, so one staged task stays small and reviewable.
const maxPruneTargets = 200

// SnapshotPruneTargets validates the dataset and the snapshot name list and
// returns the deduplicated destroy targets as dataset@snapshot, in input order.
//
// snapshots is a comma or newline separated list of snapshot names without @.
// Every name must match the shared ZFS snapshot charset, duplicates are removed
// keeping the first occurrence and at most maxPruneTargets names are accepted
// after deduplication. Errors name the offending field and the accepted
// charset, never the rejected value.
func SnapshotPruneTargets(dataset, snapshots string) ([]string, error) {
	if err := validateDatasetPath(dataset); err != nil {
		return nil, fmt.Errorf("invalid dataset: %w", err)
	}

	entries := strings.FieldsFunc(snapshots, func(r rune) bool {
		return r == ',' || r == '\n'
	})
	seen := make(map[string]struct{}, len(entries))
	targets := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := strings.TrimSpace(entry)
		if name == "" {
			continue
		}
		if !snapshotNamePattern.MatchString(name) {
			return nil, fmt.Errorf("invalid snapshots: every name must match %s", snapshotNamePattern)
		}
		if _, duplicate := seen[name]; duplicate {
			continue
		}
		seen[name] = struct{}{}
		targets = append(targets, dataset+"@"+name)
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("invalid snapshots: must be non-empty and match %s", snapshotNamePattern)
	}
	if len(targets) > maxPruneTargets {
		return nil, fmt.Errorf("invalid snapshots: at most %d names are accepted", maxPruneTargets)
	}
	return targets, nil
}

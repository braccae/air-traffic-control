package zfs

import (
	"fmt"
	"regexp"
	"strings"
)

// snapshotNamePattern is the ZFS snapshot charset (the name after @): it
// starts with a letter or digit, so @, /, whitespace, quotes, shell
// metacharacters and a leading dash (option injection) are rejected.
var snapshotNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*$`)

// SnapshotSendCommand validates the source, target and optional base snapshot
// and returns the bash command for one zfs send | zfs receive replication,
// e.g. set -o pipefail; zfs send 'tank/data@auto-1' | zfs receive 'tank/backup'.
//
// from is the base snapshot of an incremental send and must be empty for a
// full send; force adds -F, which rolls the target back to the last common
// snapshot. Every interpolated literal is single-quoted and was validated
// first. pipefail makes a failed send fail the whole step instead of being
// masked by a successful receive. Errors name the offending field and the
// accepted charset, never the rejected value.
func SnapshotSendCommand(dataset, snapshot, target, from string, force bool) (string, error) {
	if err := validateDatasetPath(dataset); err != nil {
		return "", fmt.Errorf("invalid dataset: %w", err)
	}
	if err := validateDatasetPath(target); err != nil {
		return "", fmt.Errorf("invalid target: %w", err)
	}
	if snapshot == "" {
		return "", fmt.Errorf("invalid snapshot: must be non-empty and match %s", snapshotNamePattern)
	}
	if !snapshotNamePattern.MatchString(snapshot) {
		return "", fmt.Errorf("invalid snapshot: must match %s", snapshotNamePattern)
	}
	if from != "" {
		if !snapshotNamePattern.MatchString(from) {
			return "", fmt.Errorf("invalid from: must match %s", snapshotNamePattern)
		}
		if from == snapshot {
			return "", fmt.Errorf("invalid from: must differ from snapshot")
		}
	}
	if target == dataset || strings.HasPrefix(target, dataset+"/") {
		return "", fmt.Errorf("invalid target: must not be the source dataset or nested under it")
	}

	send := "zfs send "
	if from != "" {
		send += "-i '" + dataset + "@" + from + "' "
	}
	send += "'" + dataset + "@" + snapshot + "'"

	receive := "zfs receive "
	if force {
		receive += "-F "
	}
	receive += "'" + target + "'"

	return "set -o pipefail; " + send + " | " + receive, nil
}

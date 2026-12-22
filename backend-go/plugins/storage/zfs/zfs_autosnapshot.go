package zfs

import (
	"fmt"
	"regexp"
	"strings"
)

// DefaultAutoSnapshotTag is the snapshot name prefix used when snapshot_auto
// receives no tag.
const DefaultAutoSnapshotTag = "auto"

var (
	// datasetComponentPattern is the ZFS dataset charset: every path component
	// starts with a letter or digit, so whitespace, quotes, shell metacharacters
	// and a leading dash (option injection) are rejected.
	datasetComponentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*$`)
	// autoSnapshotTagPattern is the snapshot tag charset. It is narrower than
	// the dataset one because a tag is only ever a name prefix.
	autoSnapshotTagPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

// TimestampedSnapshotCommand validates dataset and tag and returns the shell
// command for one timestamped ZFS snapshot, e.g.
// zfs snapshot 'tank/data@auto'-$(date -u +%Y%m%d-%H%M%S).
//
// Only the literal dataset@tag is single-quoted: the date substitution stays
// unquoted so the shell expands it when the task runs, which is what makes the
// action safe for recurring schedules. Errors name the offending field and the
// accepted charset, never the rejected value.
func TimestampedSnapshotCommand(dataset, tag string) (string, error) {
	if err := validateDatasetPath(dataset); err != nil {
		return "", fmt.Errorf("invalid dataset: %w", err)
	}

	if tag == "" {
		tag = DefaultAutoSnapshotTag
	}
	if !autoSnapshotTagPattern.MatchString(tag) {
		return "", fmt.Errorf("invalid tag: must match %s", autoSnapshotTagPattern)
	}

	return "zfs snapshot '" + dataset + "@" + tag + "'-$(date -u +%Y%m%d-%H%M%S)", nil
}

// validateDatasetPath checks a ZFS dataset path component by component. Every
// component must match datasetComponentPattern and must not be . or .., so
// whitespace, quotes, shell metacharacters, a leading dash (option injection)
// and relative path segments are rejected. The returned error is only the
// reason: callers prefix it with the offending field name, and it never
// contains the rejected value.
func validateDatasetPath(dataset string) error {
	if dataset == "" {
		return fmt.Errorf("must be non-empty and each path component must match %s", datasetComponentPattern)
	}
	for _, component := range strings.Split(dataset, "/") {
		if component == "." || component == ".." || !datasetComponentPattern.MatchString(component) {
			return fmt.Errorf("each path component must match %s and must not be . or ..", datasetComponentPattern)
		}
	}
	return nil
}

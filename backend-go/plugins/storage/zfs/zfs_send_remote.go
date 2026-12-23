package zfs

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const (
	// maxRemoteHostLen caps the remote host at the DNS name limit.
	maxRemoteHostLen = 255
	// maxRemotePort is the highest valid TCP port.
	maxRemotePort = 65535
)

var (
	// remoteHostPattern is the remote destination charset: a hostname, IPv4
	// address or ssh alias. It must start and end with a letter or digit, so a
	// leading dash (ssh option injection), @ (user), : (port/IPv6) and any
	// whitespace or shell metacharacter are rejected.
	remoteHostPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)
	// remoteUserPattern is the ssh user charset. It starts with a letter or
	// underscore, so a leading dash cannot be read as an ssh option.
	remoteUserPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,31}$`)
)

// SnapshotSendRemoteCommand validates the source, the remote destination and
// the optional base snapshot and returns the bash command for one
// zfs send | ssh ... zfs receive replication, e.g.
// set -o pipefail; zfs send 'tank/data@auto-1' | ssh -o BatchMode=yes -o
// StrictHostKeyChecking=yes -o ConnectTimeout=15 'backup.example' zfs receive
// 'tank/backup'.
//
// The ssh options are deliberate: BatchMode=yes fails instead of prompting
// (the daemon cannot answer a password or passphrase prompt), and
// StrictHostKeyChecking=yes never auto-trusts an unknown host key - the daemon
// user's known_hosts must already trust the remote (the SSH CA known_hosts
// trust install is how that line gets there) - which also overrides a
// permissive user ssh config. ConnectTimeout=15 makes an unreachable host fail
// the task instead of hanging it.
//
// remoteUser and remotePort are optional (the ssh config user and port 22).
// from is the base snapshot of an incremental send and must differ from
// snapshot; force adds -F, which rolls the remote target back to the last
// common snapshot. Every interpolated literal is single-quoted and was
// validated first. pipefail makes a failed send fail the whole step instead of
// being masked by a successful receive. Errors name the offending field and the
// accepted charset, never the rejected value.
func SnapshotSendRemoteCommand(dataset, snapshot, target, from, remoteHost, remoteUser, remotePort string, force bool) (string, error) {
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
	if remoteHost == "" {
		return "", fmt.Errorf("invalid remote_host: must be non-empty and match %s", remoteHostPattern)
	}
	if len(remoteHost) > maxRemoteHostLen {
		return "", fmt.Errorf("invalid remote_host: must be at most %d characters", maxRemoteHostLen)
	}
	if !remoteHostPattern.MatchString(remoteHost) {
		return "", fmt.Errorf("invalid remote_host: must be a hostname, IPv4 address or ssh alias matching %s", remoteHostPattern)
	}
	if remoteUser != "" && !remoteUserPattern.MatchString(remoteUser) {
		return "", fmt.Errorf("invalid remote_user: must match %s", remoteUserPattern)
	}
	if remotePort != "" {
		for _, r := range remotePort {
			if r < '0' || r > '9' {
				return "", fmt.Errorf("invalid remote_port: must be digits only, between 1 and %d", maxRemotePort)
			}
		}
		port, err := strconv.Atoi(remotePort)
		if err != nil || port < 1 || port > maxRemotePort {
			return "", fmt.Errorf("invalid remote_port: must be between 1 and %d", maxRemotePort)
		}
	}

	send := "zfs send "
	if from != "" {
		send += "-i '" + dataset + "@" + from + "' "
	}
	send += "'" + dataset + "@" + snapshot + "'"

	dest := remoteHost
	if remoteUser != "" {
		dest = remoteUser + "@" + remoteHost
	}
	ssh := "ssh -o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=15 "
	if remotePort != "" {
		ssh += "-p '" + remotePort + "' "
	}
	ssh += "'" + dest + "' "

	receive := "zfs receive "
	if force {
		receive += "-F "
	}
	receive += "'" + target + "'"

	return "set -o pipefail; " + send + " | " + ssh + receive, nil
}

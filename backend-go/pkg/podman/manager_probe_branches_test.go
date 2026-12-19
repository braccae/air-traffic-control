package podman

import (
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/ssh"
)

// TestProbeUnprivilegedUsers_BranchEdges exercises the defensive branches of
// the process/passwd/subuid/linger/run-user scan:
//   - a "root" line in /etc/subuid is ignored,
//   - a duplicated linger entry only flips Linger on an existing candidate,
//   - a /run/user/<uid> entry whose uid is absent from /etc/passwd becomes a
//     numeric candidate,
//   - a ps line owned by "root" with a non-zero uid is skipped,
//   - a ps line whose user is unknown to /etc/passwd still yields a candidate
//     with its container synthesized from conmon args.
func TestProbeUnprivilegedUsers_BranchEdges(t *testing.T) {
	runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "ps -eo"):
			return strings.Join([]string{
				"1000 root /usr/bin/conmon -c root-proc",
				"1234 ghost /usr/bin/conmon -c ghost-proc",
			}, "\n"), nil
		case strings.Contains(cmd, "/etc/passwd"):
			return strings.Join([]string{
				"root:x:0:0:root:/root:/bin/bash",
				"alice:x:1001:1001:Alice:/home/alice:/bin/bash",
			}, "\n"), nil
		case strings.Contains(cmd, "/etc/subuid"):
			return strings.Join([]string{
				"root:100000:65536",
				"ghost:200000:65536",
			}, "\n"), nil
		case strings.Contains(cmd, "linger"):
			// Duplicated on purpose: the second line hits the
			// "candidate already exists" branch.
			return "alice\nalice\n", nil
		case strings.Contains(cmd, "ls -1d /run/user"):
			return "/run/user/4321/libpod\n", nil
		default:
			return "[]", nil
		}
	}}

	users, err := NewManager(runner, ssh.Config{}).ProbeUnprivilegedUsers()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(users) != 1 || users[0].User != "ghost" || users[0].UID != 1234 {
		t.Fatalf("expected only ghost (uid 1234), got %+v", users)
	}
	if users[0].SubUIDRange != "200000:65536" {
		t.Errorf("expected ghost subuid range 200000:65536, got %q", users[0].SubUIDRange)
	}
	if len(users[0].Containers) != 1 || users[0].Containers[0].ID != "ghost-proc" {
		t.Errorf("expected one container extracted from conmon args, got %+v", users[0].Containers)
	}
}

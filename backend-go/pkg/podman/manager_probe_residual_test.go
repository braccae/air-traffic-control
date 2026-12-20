package podman

import (
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/ssh"
)

// Residual coverage for ProbeUnprivilegedUsers.
//
// The package profile reports five uncovered blocks, all in manager.go. Four of
// them are unreachable given invariants established earlier in the function and
// are documented here as ceilings:
//
//   - manager.go:214 (continue under "if len(parts) == 0"): parts comes from
//     strings.Split, which always returns at least one element, so the guard at
//     manager.go:213 can never be true.
//   - manager.go:276 (c.UID = uid under "if c.UID == 0"): every candidate is
//     created with a non-zero UID - passwd entries with uid 0 are skipped at
//     manager.go:158, /run/user uids are skipped at manager.go:217, and ps uids
//     are skipped at manager.go:245 - so c.UID is never 0 at this point.
//   - manager.go:292 and manager.go:293-296 (passwdByUser fallback under
//     "if cand.UID == 0"): the same invariant holds for cand in the final loop,
//     so its guard at manager.go:291 is never true either.
//
// manager.go:299 (continue under "if cand.UID == 0 || cand.User == \"root\"")
// is reachable through the second operand and is covered below.
func TestProbeUnprivilegedUsers_SkipsRootNamedCandidate(t *testing.T) {
	runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "ps -eo"):
			return "", nil
		case strings.Contains(cmd, "/etc/passwd"):
			// Synthetic entry: a user literally named "root" with a non-zero
			// UID. A real /etc/passwd gives root uid 0 (and uid-0 entries are
			// filtered), so this is the only way a "root" candidate can exist
			// by the final loop.
			return "root:x:1000:1000:Root:/root:/bin/bash\n", nil
		case strings.Contains(cmd, "/etc/subuid"):
			return "root:100000:65536\n", nil
		case strings.Contains(cmd, "linger"):
			return "", nil
		case strings.Contains(cmd, "ls -1d /run/user"):
			return "/run/user/1000/podman/podman.sock\n", nil
		default:
			return "[]", nil
		}
	}}

	users, err := NewManager(runner, ssh.Config{}).ProbeUnprivilegedUsers()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(users) != 0 {
		t.Fatalf("expected root-named candidate to be skipped, got %+v", users)
	}
}

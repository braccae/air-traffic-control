# Host security posture (`system/security`)

`system/security` is a read-only system plugin that answers "how is this host
configured for security": the authentication knobs in `sshd_config`, the
mandatory access control state (AppArmor and SELinux), the kernel hardening
sysctls and the permissions of sensitive files. It reports findings with a
severity and never changes anything: it does not edit `sshd_config`, load a MAC
policy, write a sysctl or change a file mode, and it declares no mutation
action.

## Data sources

The plugin runs exactly these fixed commands over the host connection:

| Purpose | Command |
| --- | --- |
| Probe | `test -d /proc/sys/kernel` |
| sshd config | `for f in /etc/ssh/sshd_config /etc/ssh/sshd_config.d/*.conf; do if [ -r "$f" ]; then printf '== %s\n' "$f"; nl -ba "$f"; fi; done 2>/dev/null` |
| AppArmor | `cat /sys/module/apparmor/parameters/enabled 2>/dev/null` |
| SELinux | `cat /sys/fs/selinux/enforce 2>/dev/null; cat /etc/selinux/config 2>/dev/null` |
| Hardening sysctls | `for f in randomize_va_space kptr_restrict dmesg_restrict perf_event_paranoid; do printf '%s\t' "$f"; cat "/proc/sys/kernel/$f" 2>/dev/null; done` |
| File permissions | `stat -c '%a %U:%G %n' /etc/shadow /etc/ssh/ssh_host_ed25519_key /etc/ssh/ssh_host_rsa_key 2>/dev/null` |

Every source is world-readable and needs **no package, no elevation and no
root**. Nothing read from the host is ever interpolated into a command; the
strings above are constants. The contents of `/etc/shadow` and the SSH private
keys are never read: only their mode, owner and group.

## Payload

`Read` returns `State`:

```json
{
  "summary": {"findings": 1, "critical": 0, "warning": 1, "info": 0, "checks": 9},
  "findings": [
    {"severity": "warning", "category": "ssh", "title": "ssh: password authentication enabled", "detail": "passwordauthentication yes at /etc/ssh/sshd_config:63", "source": "/etc/ssh/sshd_config"}
  ],
  "ssh": [
    {"name": "passwordauthentication", "value": "yes", "file": "/etc/ssh/sshd_config", "line": 63}
  ],
  "mac": {"appArmor": "enabled", "selinux": "enforcing", "selinuxPolicy": "targeted"},
  "sysctls": [
    {"name": "randomize_va_space", "value": "2", "assessment": "ok"}
  ],
  "files": [
    {"path": "/etc/shadow", "mode": "640", "owner": "root", "group": "shadow", "assessment": "ok"}
  ],
  "truncated": false,
  "readOnly": true,
  "collectedAt": "2026-12-20T12:00:00Z"
}
```

`findings`, `ssh`, `sysctls` and `files` are always present as `[]`, never
`null`. `warnings` is omitted when empty.

## Severity semantics

Severities are exactly `critical`, `warning` and `info`, and findings are
sorted by severity rank, then category, title and source.

| source | critical | warning | info |
| --- | --- | --- | --- |
| SSH | `PermitEmptyPasswords yes` | `PasswordAuthentication yes`, `PermitRootLogin yes`, `PubkeyAuthentication no` | `PermitRootLogin prohibit-password`, non-default `Port` |
| MAC | - | SELinux permissive, no MAC enforced | - |
| sysctl | - | ASLR disabled or partial, `perf_event_paranoid <= 1` | `kptr_restrict 0`, `dmesg_restrict 0` |
| file | world-readable, world-writable or not owned by root | group-writable, group/other-accessible | - |

`summary.checks` counts every check that was evaluated: each checked SSH
keyword occurrence, the two MAC checks, each readable sysctl and each stat row.
`summary.findings` and the per-severity counts are computed before the SSH row
cap.

## SSH rules

- Only `PasswordAuthentication`, `PermitRootLogin`, `PermitEmptyPasswords`,
  `PubkeyAuthentication` and `Port` are evaluated. The keyword is
  case-insensitive and stored lowercase; the value is kept verbatim per
  occurrence.
- Blank lines and comments (including indented ones) are ignored.
- A directive inside a `Match` block is marked `conditional: true` and does not
  drive the plain finding; `Match all` ends the block.
- Values are never reconciled: when occurrences disagree, every row carries a
  `note` naming the conflicting occurrences and exactly one finding reports the
  ambiguity. No "effective" value is guessed (OpenSSH takes the first value,
  but that is not reimplemented here). Documented aliases compare as the same
  setting (`PermitRootLogin without-password` is `prohibit-password`), and
  `Port` is repeatable: sshd listens on every occurrence, so ports are never
  ambiguous and each non-default one is reported.
- Rows are kept in file order (file, then line), capped at 256 with
  `truncated: true`. Findings and the summary still cover every row.

## MAC, sysctl and file rules

- AppArmor is `enabled` (`Y`), `disabled` (`N`) or `unknown`. SELinux is
  `enforcing` (enforce flag `1`), `permissive` (`0`), `disabled` (only when the
  boot config says so and the enforce flag is unreadable) or `unknown`. An
  unknown state is a warning, not a finding: it is not evidence that no MAC is
  enforced.
- `randomize_va_space`: `2` ok, `1` partial, `0` disabled. `kptr_restrict` and
  `dmesg_restrict`: `0` exposes information, anything else is ok.
  `perf_event_paranoid`: `1` or lower is too open, `2` or higher is ok.
- `/etc/shadow` is expected to be `640 root:shadow` or tighter. A
  world-writable mode is critical, ahead of world-readable (also critical) and
  group-writable (a warning). SSH host keys are expected to be `600 root:root`.
  Other stat paths are checked for world-writability and root ownership.

## Limits and failure handling

- Every source is optional: a failed command is one warning naming the source,
  never an error, and an unreadable MAC or sysctl value is a warning too. Empty
  stat output is simply no file rows. A host with none of them still returns a
  valid payload with empty arrays.
- Only context cancellation or deadline expiry is returned as an error.
- A nil runner returns an empty payload with the `runner is nil` warning.
- The output is deterministic apart from `collectedAt`: the same host output
  always produces the same payload.

## Discovery and compatibility

`Probe` reports `ONLINE` when `/proc/sys/kernel` exists, `UNAVAILABLE` with the
command error otherwise, and `OFFLINE` when no runner is available.
`Requirements` is empty because every source is baseline and world-readable.
The plugin is compatible with every OS family except `windows` and
`router_switch`.

## What it never does

- No elevation: it runs as the connected unprivileged user.
- No mutation: no config edits, policy changes, sysctl writes or `chmod`.
- No secret values: it never reads `/etc/shadow`, private key material or
  password hashes; SSH values are configuration text only.

## Cross-host overview API

`GET /api/security` aggregates the cached `security` section of every host into
one read-only overview: one row per host with a cached section (`host`,
`summary`, `findings`, `mac`, `truncated`, `collectedAt`, optional `warnings`),
plus fleet `totals` and a top-level `warnings` list. It only reads state already
in the host cache: it never probes a host, opens SSH or runs a command, and it
never writes to the cache. A host without a cached section is skipped, a
malformed cached entry becomes a per-host warning instead of failing the
overview, and rows are sorted by host display name. The `totals` severity counts
sum each row's `summary` (authoritative, since it covers findings dropped by the
plugin's list caps); `hosts` counts every returned row and `withFindings` counts
rows with a critical or warning count above zero. Only `GET` is served; any
other method returns `405`.

## Security posture page

The Datacenter settings page **Security & Access → Security Posture**
(`src/components/SecurityView.tsx`, slug `security-posture`) renders the
`GET /api/security` overview read-only: fleet totals (hosts, hosts with
findings, findings, critical, warning, info), top-level warnings, and one card
per host with its summary severity badges, AppArmor/SELinux state (and SELinux
policy when reported), collection time, per-host warnings, a truncation marker
whenever the listed findings are fewer than the summary counted, and the
findings table (severity, category, title, detail, source). It never probes a
host or changes anything, and an empty cache shows an honest empty state.

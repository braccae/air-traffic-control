# Restic backups and restore drills

The `backup/restic` plugin drives [restic](https://restic.net) on managed hosts:
encrypted, deduplicated snapshots plus repository verification. Every action
compiles to a declarative Ansible task, so host mutations still flow through the
queue. The plugin never stores the repository password: the host environment
(or the play's vault-provided environment) supplies `RESTIC_PASSWORD`.

## Management actions

| action | what it runs | notes |
| --- | --- | --- |
| `backup` | `restic -r <repo> backup [--tag <tags>] <path>` | requires `path`; writes a snapshot |
| `check` | `restic -r <repo> check` | repository index and pack integrity |
| `restore-drill` | a content-verified test restore (below) | proves a snapshot can actually be restored |

`repo` defaults to `/var/backups/restic` (`DefaultRepoPath`) unless the
datacenter-wide Restic settings page or a per-host override supplies another
repository.

## Restore drill

`restore-drill` is the pass/fail evidence that a backup is restorable, not just
present. It restores one snapshot into a temporary directory and asks restic to
verify the restored file contents, then reports what it restored.

Options:

| option | default | meaning |
| --- | --- | --- |
| `repo` | `/var/backups/restic` | restic repository path or URL |
| `snapshot` | `latest` | snapshot ID (or prefix) to restore |
| `targetParent` | `/var/tmp` | absolute parent directory for the temporary restore |

The compiled `ansible.builtin.shell` script:

```sh
set -eu
mkdir -p '<targetParent>'
tmp=$(mktemp -d '<targetParent>/atc-restic-drill.XXXXXX')
trap 'rm -rf "$tmp"' EXIT INT TERM HUP
restic -r '<repo>' restore '<snapshot>' --target "$tmp" --verify
files=$(find "$tmp" -type f | wc -l)
kib=$(du -sk "$tmp" | cut -f1)
echo 'RESTIC_DRILL_OK snapshot=<snapshot> files='"$files"' kib='"$kib"
```

- The drill always creates its own `mktemp -d` directory and the `trap` removes
  only that directory, on success, failure or interrupt. Nothing else under
  `targetParent` is touched.
- `restore --verify` re-reads the restored files and compares their content, so
  a corrupt or truncated restore fails the task. This requires a restic build
  with `restore --verify` (restic 0.19.1 on the ATC host has it); a host with an
  older restic fails loudly instead of silently skipping verification.
- Because of `set -eu`, a failed restore or verification exits non-zero: the
  Ansible task's pass/fail status *is* the drill evidence.
- The success line `RESTIC_DRILL_OK snapshot=<snapshot> files=<n> kib=<n>`
  records the snapshot, restored file count and restored size in KiB in the
  task output.
- `repo`, `snapshot` and `targetParent` are interpolated into a shell script,
  so each is single-quote escaped (`pkg/restic.EscapeSingleQuotes`). A relative
  `targetParent` and blank `repo`/`snapshot` values are rejected before
  compilation.
- No privilege escalation is requested: the drill reads the repository and
  writes only its temporary directory.

## Drill evidence and scheduling

The `RESTIC_DRILL_OK snapshot=<snapshot> files=<n> kib=<n>` line is parsed in
the frontend by `parseDrillEvidence` in `src/utils/resticDrill.ts`. It scans a
string as-is, or the JSON serialization of any other input, so a line nested
inside Ansible JSON is found too. `drillStateFromQueueResult` maps the
`/api/queue/execute` response to `{status: 'ok', evidence}` or
`{status: 'failed', error}` from `inner.jsonOutput`, and `App.tsx` stores that
state for the selected host. It is not a persisted API field:
`ResticBackupPolicy` renders it as `Last drill OK · snapshot ... · files ...
KiB` (or the failure message) and the state resets on host change.

The restic card (`ResticBackupPolicy`) provides **Test restore** to run the
drill through the queue and **Schedule monthly drill** (shown while the host has
no drill schedule). `App.tsx` creates a host-scoped `ansible_steps` cron
schedule with the default `0 4 1 * *` expression via `POST /api/cron/schedules`,
lists the host's drill schedules from `GET /api/cron/schedules`, and provides
**Run now** (`POST /api/cron/schedules/:id/run`) and **Delete**
(`DELETE /api/cron/schedules/:id`). Schedule rows are filtered to
`ansible_steps` schedules whose payload title starts with
`Restic restore drill`.

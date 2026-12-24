# ZFS storage and pool health (`storage/zfs`)

`storage/zfs` is the OpenZFS storage plugin. Its read returns five raw command
outputs: `findmnt` (ZFS mounts), `zfsList` (datasets), `zpoolStatus`
(`zpool status` text), `zpoolList` (`zpool list -H` capacity columns) and the
snapshot inventory described below. A successful read is now cached as the
`zfs` host section, and the background section sweep refreshes it when section
refresh is enabled, so the pool status text stays available to the aggregation
APIs without re-reading the host.

The collection schema is `v5`: `v3` added the snapshot inventory, `v4` added
the advisory snapshot retention plan and `v5` adds the typed pool status,
compared to `v2`, which had only the four raw sections.

## Pool health rules

The alerting engine reads the cached `zfs` section and judges the `zpoolStatus`
text line by line (`pool:` starts a pool, `state:` is its state, `errors:`
belongs to the current pool). Each pool produces at most one alert, with the
pool name as the alert source:

- `zfs_pool_failed` (**critical**) - the pool is `FAULTED`, `UNAVAIL`,
  `REMOVED` or `SUSPENDED`, or its errors line is anything other than
  `No known data errors` (for example `3 data errors`).
- `zfs_pool_degraded` (**warning**) - the pool is `DEGRADED`, `OFFLINE` or in a
  state word the rule does not know; the message names the pool and the raw
  state.

A pool that is `ONLINE` with no data errors produces no alert.

### Per-vdev health

The same `zpoolStatus` text carries a `config:` tree that names every vdev and
device with its own state and READ/WRITE/CKSUM counters. The rule builds that
tree from the indentation of each row, so a disk nested under `mirror-0` or
`logs` keeps its full path, and judges every leaf (a row with no children):

- `zfs_pool_failed` (**critical**) - the leaf is `FAULTED`, `UNAVAIL`,
  `REMOVED` or `SUSPENDED`, or any of its READ/WRITE/CKSUM counters is
  non-zero, even while the pool itself is `ONLINE` and reports no data errors.
- `zfs_pool_degraded` (**warning**) - the leaf is any other state except
  `ONLINE` (for example `OFFLINE` or `DEGRADED`).

`AVAIL` and `INUSE` spare rows, and group rows such as `logs`, `cache` or
`spares` that carry no state, produce nothing. Counts may be plain integers or
zpool's abbreviated form (`1.5K` is 1536); a count that does not parse is a
warning and counts as 0, while the pool's `errors:` line stays the backstop for
real data errors.

Vdev alerts reuse the pool rule kinds but not their source: the source is the
pool plus the vdev path (`tank/mirror-0/sdb`, `tank/logs/nvme0n1p1`), and the
message names the vdev, the pool, its state and any non-zero counters and note.
A pool alert and one vdev alert per unhealthy leaf can therefore fire together
for the same pool - a `DEGRADED` pool with a `FAULTED` disk yields both `tank`
and `tank/mirror-0/sdb` - and a silence or acknowledgment matches by kind and
host, not by source, so it mutes every alert of that kind on the host.

## Typed pool status

The raw `zpoolStatus` text stays in the payload unchanged - the alerting rules
above still read it - and the read also parses it into two derived keys:

- `poolStatus`: one record per pool block, in file order. Each record carries
  the pool name and state; the last scan (`ScanKind` is `scrub`, `resilver` or
  `none`, with `ScanInProgress`, `ScanCanceled`, `PercentDone` - `-1` when the
  text has no percentage - `LastScan`, `ScanErrors` from the `with N errors`
  clause and `RepairedBytes` from `repaired`/`resilvered`); the pool's own
  READ/WRITE/CKSUM counters from its config row; and the errors line
  (`DataErrors` plus `KnownDataErrors`, which is true when the line reports
  data errors or is unrecognized, and false for the clean
  `No known data errors` sentinel).
- `poolStatusSummary`: pool count, per-state counts (sorted by state), the
  number of pools scrubbing or resilvering right now, the number of pools with
  any error signal, the sorted names of pools without a finished scrub, the
  newest scan time and the malformed count.

`RepairedBytes` is an upper bound, never an exact accounting: zpool prints
abbreviated binary sizes (`0B`, `1.2T`) and the parser parses the number as a
float, multiplies by the matching 1024 power and truncates.

A pool block starts at `pool:` and owns everything until the next one, so
config tables and `status:`/`action:` text never start a pool. Only the pool's
own config row (the first non-header row named like the pool) contributes
counters; group rows (`logs`, `spares`), the `NAME STATE ...` header and rows
with non-integer columns are skipped, not malformed. A scan date that does not
parse leaves `LastScan` zero and counts as malformed without dropping the pool,
while a truncated block with no `state:` line is skipped and counted.
`NO_ZPOOL` (the unprivileged-host fallback), `no pools available` and empty
text parse to an empty record list.

This is read-only: parsing changes nothing on the host and no action is
compiled from it.

## Snapshot inventory

The read command ends with one more marker section after `===ZPOOL_LIST===`:

```sh
; echo '===SNAPSHOTS==='; (sudo -n zfs list -H -p -t snapshot -o name,used,refer,creation 2>/dev/null || zfs list -H -p -t snapshot -o name,used,refer,creation 2>/dev/null || echo 'NO_SNAPSHOTS')
```

The marker chain is split sequentially, so each section keeps its own text and
`zpoolList` never swallows the snapshot rows. `-H` drops the header, `-p` prints
exact integers and `-t snapshot` lists snapshots only. When listing fails (for
example no passwordless sudo and an unprivileged user) the section is the
literal `NO_SNAPSHOTS`, which parses to an empty inventory, exactly like a
missing section or a host with no snapshots.

The raw section stays in the cached payload, and two derived keys are added:

- `snapshots`: the newest 200 parsed rows, ordered by creation time descending
  and then full name ascending. Each row carries the dataset, the snapshot name,
  the full `dataset@name`, used bytes, referenced bytes, creation time and the
  auto heuristic below.
- `snapshotSummary`: aggregates over **every** parsed row, not just the capped
  list: total rows, summed used bytes, distinct datasets, automatic versus
  manual counts, oldest and newest creation time, exclusive age buckets
  (`Last24h` for age under 24 hours including future timestamps, `Days7` for 24
  hours to 7 days, `Days30` for 7 to 30 days, `Older` for 30 days and more),
  malformed row count, and the top 10 datasets by used bytes.

A row is malformed - skipped and counted, never returned as a zero record -
when it has fewer than four columns, when the name is not `dataset@snapshot`
with both parts non-empty and exactly one `@`, or when used/refer/creation are
not integers (creation must also be positive). Extra columns, CRLF endings and
runs of spaces or tabs are tolerated.

### Auto snapshot heuristic

`IsAutoSnapshot` is a naming-convention heuristic, not a ZFS property: it
lowercases the snapshot part (after `@`) and treats it as automatic when it
starts with `auto-`, `autosnap`, `zfs-auto-snap`, `sanoid_`, `hourly-`,
`daily-`, `weekly-` or `monthly-`, or contains `zfs-auto-snap`. A user snapshot
with a manual name is therefore reported as manual, and an unusual automation
naming scheme is reported as manual too.

### Used bytes are an upper bound

`TotalUsedBytes` sums each snapshot's `used` property. Blocks shared between
snapshots are counted once per snapshot, so the total is an **upper bound** and
must never be presented as reclaimable space; real reclaim depends on which
snapshots are destroyed together.

## Snapshot retention

The read payload also carries `snapshotRetention`: a deterministic, **advisory**
prune plan computed from every parsed snapshot, never only from the capped 200.
The plan itself deletes nothing: it only proposes candidates. Destroying
snapshots is a separate, explicit operator action (`snapshot_prune` below)
staged through the mutation queue.

The policy is generational and applied per dataset. A snapshot is kept when
**any** enabled window keeps it:

- `KeepLast` - always keep the N newest snapshots of the dataset.
- `KeepDaily` - keep the newest snapshot of each of the last N UTC days.
- `KeepWeekly` - keep the newest snapshot of each of the last N ISO weeks.
- `KeepMonthly` - keep the newest snapshot of each of the last N calendar
  months.

Within a dataset snapshots are ordered newest first (creation time descending,
then full name ascending). The newest `KeepLast` rows are kept, then each
enabled window keeps the newest row of every bucket it has not covered yet. A
future creation time counts as the current bucket, matching the age buckets of
`snapshotSummary`. All-zero windows disable the policy and keep everything;
negative windows are clamped to zero and windows above 1000 to 1000.

The plan reports per-dataset and total counts (`Total`, `Keep`, `Prune`), the
`PruneBytes` sum and a `PlanHash`. `PruneBytes` sums each candidate's used bytes,
so shared blocks are counted once per snapshot: it is an **upper bound**, not
reclaimable space. `Candidates` is the newest-first prune list capped at 200,
while the counts and byte total always cover every candidate.

`PlanHash` is the first 16 hex characters of a SHA-256 over the normalized
policy and every candidate (full name and used bytes, sorted by full name). The
same inventory and policy produce the same hash, and any changed candidate or
window produces a different one. It is an advisory token that the prune UI
shows in its confirmation - a way to show an operator approved exactly this
plan - and not a security control: the action does not verify it.

The four windows live in the ZFS settings page (`storage/zfs`), as the integer
fields `snapshotKeepLast`, `snapshotKeepDaily`, `snapshotKeepWeekly` and
`snapshotKeepMonthly`, each bounded to 0-1000. Their defaults are 10, 7, 4 and 6.

## Snapshot scheduling

The ZFS snapshot schedule panel (`ZfsSnapshotSchedulePanel`, rendered by
`ZfsManagementView.tsx`) lists and manages this host's recurring snapshot
schedules. Creating one compiles the server-owned `snapshot_auto` action and
stores the resulting `ansible_steps` schedule through `/api/cron/schedules`; the
panel also supports Run now (`POST /api/cron/schedules/:id/run`) and Delete.

Due schedules are executed by `pkg/cronapi`: `Scheduler.Tick`
(`backend-go/pkg/cronapi/scheduler.go:130`) advances each due schedule's next
run and calls `executeSchedule` (`scheduler.go:201`); `RunNow`
(`scheduler.go:176`) fires one on demand. For an `ansible_steps` schedule
`executeSchedule` enqueues the compiled steps into the mutation queue as a
staged task (`scheduler.go:236-274`), while a `playbook` schedule calls
`RunPlaybook` directly (`scheduler.go:230`).

Send replication and prune remain manual: the send panel stages
`snapshot_send`/`snapshot_send_remote` and the prune panel stages
`snapshot_prune` into the mutation queue, and the operator must run the task
from the queue.

## Timestamped snapshot action

The `snapshot_auto` management action takes a snapshot whose name carries the
run timestamp:

```sh
zfs snapshot '<dataset>@<tag>'-$(date -u +%Y%m%d-%H%M%S)
```

`dataset` is required and must be a plain ZFS path (`tank/data`,
`rpool/ROOT/pve-1`, `tank/vm:disks`); `tag` defaults to `auto` and accepts
letters, digits, dot, underscore and dash. Both are validated before the shell
string is built, and only the literal `dataset@tag` is single-quoted, so the
date substitution is expanded by the shell at execution time.

The timestamp is UTC at second resolution (`YYYYMMDD-HHMMSS`). Two runs inside
the same second produce the same snapshot name: the second `zfs snapshot` fails
with `dataset already exists` and the task fails visibly instead of silently
reusing the first snapshot. The action is not idempotent - every run is meant to
create a new snapshot - and the schedule panel that drives it already exists:
`ZfsSnapshotSchedulePanel` in `ZfsManagementView.tsx` schedules repeated
`snapshot_auto` calls through `/api/cron/schedules`.

## Snapshot send replication

The `snapshot_send` management action replicates one snapshot to another
dataset **on the same host** with `zfs send | zfs receive`:

```sh
set -o pipefail; zfs send 'tank/data@auto-1' | zfs receive 'tank/backup'
```

`dataset`, `snapshot` (without `@`) and `target` are required. `dataset` and
`target` are validated component by component like the timestamped snapshot
dataset, `snapshot` accepts letters, digits, dot, underscore, colon and dash,
and the target must not be the source dataset or a child of it. Every
interpolated literal is single-quoted and was validated first.

- **Full vs incremental:** with no `from` the whole snapshot stream is sent.
  Setting `from` sends only the delta with `-i` and requires that base snapshot
  to exist on both the source and the target.
- **`force`:** the default receive refuses to clobber a target that has
  diverged. `force: true` adds `-F`, which rolls the target back to the last
  common snapshot first - **discarding newer target state** - so it is only for
  an explicit operator decision.
- **Failure is visible:** `set -o pipefail` makes a failed send fail the whole
  step instead of being masked by a successful receive.
- **Privilege:** the step runs as root (`become: true`).

### Remote replication over ssh

The `snapshot_send_remote` management action replicates one snapshot to a
dataset on another host:

```sh
set -o pipefail; zfs send 'tank/data@auto-1' | ssh -o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=15 'backup.example' zfs receive 'tank/backup'
```

`dataset`, `snapshot`, `target` and `remote_host` are required; `remote_user`,
`remote_port`, `from` and `force` are optional. The source dataset, the target
and the base snapshot are validated exactly like the local action, and the
target must not equal the source dataset or nest under it **even though it
lives on another host**: with `force` a receive into the source name would roll
the source back, and reusing the source path on a mirror is always a mistake.
Use a distinct path on the mirror, such as `backup/tank/data` or
`tank/backup`.

- **Remote host:** `remote_host` is a hostname, IPv4 address or ssh alias
  (letters, digits, dot and dash; no leading dash, no `@`, no `:`). IPv6
  addresses are out of scope because the colon is not accepted. `remote_user`
  is an ssh user name and `remote_port` a TCP port between 1 and 65535;
  leaving them empty uses the ssh config user and port 22.
- **Key-based auth only:** `BatchMode=yes` means the daemon never answers a
  password or passphrase prompt - a missing key fails the task instead of
  hanging it.
- **known_hosts prerequisite:** `StrictHostKeyChecking=yes` never auto-trusts
  an unknown host key and overrides a permissive user ssh config. The
  `known_hosts` of the account the step runs as (root, because the step becomes
  root) must already trust the remote; the SSH CA `@cert-authority` line (see
  [SSH CA](ssh-ca.md)) is how that trust is installed.
- **No arbitrary ssh options:** there is no `ssh_options` field; the command
  carries only the three fixed options above plus the optional `-p` port.
- **Remote privileges:** the remote user must be allowed to run `zfs receive`
  on the target (root or a delegated dataset).
- **`force`:** the default receive refuses to clobber a diverged target.
  `force: true` adds `-F`, which rolls the remote target back to the last
  common snapshot first - **discarding newer remote target state**.

## Snapshot prune

The `snapshot_prune` management action permanently destroys an explicit list of
snapshots of one dataset through the mutation queue:

- `dataset` is required and is validated component by component like every
  other ZFS dataset path.
- `snapshots` is required: a comma or newline separated list of snapshot names
  without `@`, at most 200 after duplicates are removed. Each name must start
  with a letter or digit followed by letters, digits, dot, underscore, colon or
  dash - the same charset as the send action - so `@`, `/`, whitespace, quotes,
  `$`, backticks and a leading dash are rejected. Duplicates keep their first
  occurrence and the targets keep the input order.

Nothing runs when the task is staged: the operator still has to execute it from
the queue. The compiled task has exactly one step per snapshot, in input order,
and each step is a plain non-recursive `zfs destroy <dataset>@<snapshot>` run
through `ansible.builtin.command` with an `argv` list - no shell, no quoting.
`community.general.zfs` is deliberately not used: its destroy path always adds
`-R`, which would also remove same-named snapshots in child datasets and
dependents. The action is not idempotent: destroying a snapshot that no longer
exists exits non-zero, so the step fails visibly instead of being silently
skipped.

The advisory retention plan's `PlanHash` is **not** verified by this action. It
is a confirmation aid for the operator, not a security control: the compile
step has no snapshot inventory, so it cannot check that the submitted list
still matches the plan that was reviewed.

The retention plan panel stages this action from the plan, one dataset at a
time. Its confirmation shows the dataset, the exact number of snapshots that
will be staged, the `PlanHash` (or `none`) and that bytes are an upper bound;
it stages only the candidates the plan lists, so when the 200-candidate cap hides
some of a dataset's prune count the row shows the omitted remainder and says it
cannot be staged from there. Staging only queues the task - nothing is
destroyed until the operator runs it.

## Hosts without root

The plugin runs `sudo -n zpool status ... || zpool status ... || echo NO_ZPOOL`.
On a host where `zpool status` needs root and no passwordless sudo is
configured, the cached status is the literal `NO_ZPOOL`. The rule then emits one
per-host warning and **no alert**: it never guesses a pool state from missing
output. Granting passwordless sudo for `zpool status` (or ZFS delegation to the
connecting user) restores real pool health reporting.

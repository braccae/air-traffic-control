# ZFS storage and pool health (`storage/zfs`)

`storage/zfs` is the OpenZFS storage plugin. Its read returns five raw command
outputs: `findmnt` (ZFS mounts), `zfsList` (datasets), `zpoolStatus`
(`zpool status` text), `zpoolList` (`zpool list -H` capacity columns) and the
snapshot inventory described below. A successful read is now cached as the
`zfs` host section, and the background section sweep refreshes it when section
refresh is enabled, so the pool status text stays available to the aggregation
APIs without re-reading the host.

The collection schema is `v4`: `v3` added the snapshot inventory and `v4` adds
the advisory snapshot retention plan, compared to `v2`, which had only the four
raw sections.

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
The plan deletes nothing - there is no destroy action, no API and no UI for it
yet. Snapshot destruction is a destructive host action reserved for a later,
owner-gated increment.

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
window produces a different one. It is an advisory token for a future
confirmation flow - a way to prove an operator approved exactly this plan - and
not a security control.

The four windows live in the ZFS settings page (`storage/zfs`), as the integer
fields `snapshotKeepLast`, `snapshotKeepDaily`, `snapshotKeepWeekly` and
`snapshotKeepMonthly`, each bounded to 0-1000. Their defaults are 10, 7, 4 and 6.

### What remains for the epic

This increment is read-only. Still to come for snapshot and replication policy:
schedule execution, `zfs send` replication, and a prune action that destroys
snapshots through the mutation queue.

## Hosts without root

The plugin runs `sudo -n zpool status ... || zpool status ... || echo NO_ZPOOL`.
On a host where `zpool status` needs root and no passwordless sudo is
configured, the cached status is the literal `NO_ZPOOL`. The rule then emits one
per-host warning and **no alert**: it never guesses a pool state from missing
output. Granting passwordless sudo for `zpool status` (or ZFS delegation to the
connecting user) restores real pool health reporting.

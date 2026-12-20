# ZFS storage and pool health (`storage/zfs`)

`storage/zfs` is the OpenZFS storage plugin. Its read returns four raw command
outputs: `findmnt` (ZFS mounts), `zfsList` (datasets), `zpoolStatus`
(`zpool status` text) and `zpoolList` (`zpool list -H` capacity columns). A
successful read is now cached as the `zfs` host section, and the background
section sweep refreshes it when section refresh is enabled, so the pool status
text stays available to the aggregation APIs without re-reading the host.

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

## Hosts without root

The plugin runs `sudo -n zpool status ... || zpool status ... || echo NO_ZPOOL`.
On a host where `zpool status` needs root and no passwordless sudo is
configured, the cached status is the literal `NO_ZPOOL`. The rule then emits one
per-host warning and **no alert**: it never guesses a pool state from missing
output. Granting passwordless sudo for `zpool status` (or ZFS delegation to the
connecting user) restores real pool health reporting.

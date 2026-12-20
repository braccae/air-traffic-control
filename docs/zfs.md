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

A pool that is `ONLINE` with no data errors produces no alert. The vdev config
tree is not parsed yet, so a single faulted disk inside an otherwise healthy
pool is reported by the pool state ZFS gives it, not per vdev.

## Hosts without root

The plugin runs `sudo -n zpool status ... || zpool status ... || echo NO_ZPOOL`.
On a host where `zpool status` needs root and no passwordless sudo is
configured, the cached status is the literal `NO_ZPOOL`. The rule then emits one
per-host warning and **no alert**: it never guesses a pool state from missing
output. Granting passwordless sudo for `zpool status` (or ZFS delegation to the
connecting user) restores real pool health reporting.

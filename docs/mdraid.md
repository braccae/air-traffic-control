# mdraid software RAID (`storage/mdraid`)

`storage/mdraid` is a read-only storage plugin that reports Linux md software
RAID health. It reads `/proc/mdstat`, the kernel's own view of every md array,
and returns a structured payload with array levels, members, redundancy and
rebuild progress.

## Data source

`/proc/mdstat` is world-readable, needs no elevation, and exists whenever the
running kernel has MD support - even when no arrays are configured. The plugin
runs exactly two commands:

| Purpose | Command |
| --- | --- |
| Probe | `test -r /proc/mdstat` |
| Read | `cat /proc/mdstat` |

No host package is required. `mdadm` is deliberately **not** invoked: with the
v1 scope, `mdadm --detail` would need super-user privileges, so mdadm-based
enrichment is out of scope. The plugin is therefore read-only and cannot
create, assemble, stop or repair an array.

## mdstat format

The format is documented by the kernel in
`Documentation/admin-guide/md.rst`:

```
Personalities : [raid1] [raid6] [raid5] [raid4]
md0 : active raid1 sdb1[1] sda1[0]
      976630464 blocks super 1.2 [2/2] [UU]

md1 : active raid5 sdc1[2] sdd1[1] sde1[0]
      2929893888 blocks super 1.2 level 5, 512k chunk, algorithm 2 [3/3] [UUU]
      [=>...................]  resync =  7.9% (231487488/2929893888) finish=123.4min speed=36448K/sec

md2 : active raid1 sda1[0]
      976630464 blocks super 1.2 [2/1] [U_]

unused devices: <none>
```

Per array block:

- **Header** `<name> : <tokens...>` - the name before the first `:`; `raidN`,
  `linear` and `multipath` tokens set the level; device tokens such as
  `sdb1[1]`, `sdc1[2](F)`, `sdd1[0](S)` and `sde1[1](R)` become members with a
  slot and a failed/spare/replacement flag; remaining words (`active`,
  `inactive`, `(auto-read-only)`, `resyncing`, ...) are the array state.
- **Detail line** - `N blocks` is the array size. The kernel counts **1 KiB
  blocks**, so `976630464 blocks` is about 931 GiB. `[n/m]` is the
  raid/working device pair and `[UU_]` maps slots to up (`U`) or down (`_`).
- **Progress line** - `resync`, `recovery`, `reshape`, `check` or `repair`
  with an optional percent, `finish=` time in minutes and `speed=` rate.

## Payload

`Read` returns `State`:

```json
{
  "source": "mdstat",
  "arrays": [
    {
      "name": "md0",
      "level": "raid1",
      "state": ["active"],
      "raidDevices": 2,
      "workingDevices": 2,
      "failedDevices": 0,
      "spareDevices": 0,
      "degraded": false,
      "sizeBlocks": 976630464,
      "devices": [
        {"device": "sda1", "slot": 0},
        {"device": "sdb1", "slot": 1}
      ]
    }
  ],
  "summary": {"arrays": 1, "degraded": 0, "rebuilding": 0, "failedDevices": 0}
}
```

An array is `degraded` when `workingDevices < raidDevices`, when a member is
marked failed, or when the slot map contains `_`. `rebuild` is present only
while a progress line is reported.

## Parsing rules and limits

- Arrays are sorted by name and members by slot for deterministic output.
- At most 16 arrays are returned (with a truncation warning) and at most 64
  members per array.
- Device names must match `^[A-Za-z0-9._-]+$`; other tokens are dropped with a
  warning instead of being stored.
- Malformed numbers, unknown lines and `bitmap:` lines are tolerated with a
  warning, never a panic.
- A failed `cat /proc/mdstat` is a warning with an empty array list. Only a
  canceled or expired context is returned as an error.
- `Personalities :`, `Events :`, `bitmap :` and `unused devices:` stanzas are
  ignored.

## Caching and alerting

A successful `Read` is cached as the `mdraid` host section (the background section sweep refreshes it when enabled), so the payload stays available to aggregation APIs without re-reading the host. The `alertsapi` rule consumes that section: a degraded array raises a `mdraid_degraded` warning naming the `<workingDevices>/<raidDevices>` devices, while an array that is inactive or has no working devices raises a `mdraid_failed` critical. A rebuild in progress is treated as recovery, not an alert.

## Discovery and compatibility

`Probe` reports `ONLINE` with details `/proc/mdstat` when the file is
readable, `UNAVAILABLE` with the command error when it is not, and `OFFLINE`
when no runner is available. The plugin is compatible with every OS family
except `windows` and `router_switch`, matching the other storage plugins.

## Out of scope

- Any mutation (`mdadm --create/--stop/--fail/--remove/--add/--grow`).
- mdadm detail enrichment (device models, UUIDs, bitmap, rebuild speed in
  bytes) - a possible follow-up once an elevated path is justified.

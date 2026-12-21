# Alerting Engine (`GET /api/alerts`)

The alerting engine evaluates the host state Air Traffic Control has **already
cached** and reports conditions that deserve an operator's attention. Evaluation
is strictly read-only: it never probes a host, opens SSH, runs a command or
mutates host state. Alerts are served over HTTP and, when a webhook is
configured, changed alert sets are also pushed out by the background notifier
described below.

## Where the data comes from

Rules read only state the daemon has already cached. Most read
`host_section_cache` rows through `hostcache.GetAllHosts` and
`hostcache.GetHostSection`; the CPU temperature rule reads the
`host_telemetry_cache` row instead:

| Rule kind      | Cached section | Fields used                                                                 |
| -------------- | -------------- | --------------------------------------------------------------------------- |
| `disk_usage`   | `storage`      | `findmnt` command output: per-mount `target`/`source`, `size`, `used`, `use%` |
| `pool_usage`   | `storage`      | `zpoolList` command output: per-pool `SIZE` and `ALLOC` columns             |
| `ups_on_battery`, `ups_low_battery`, `ups_overloaded` | `ups` | per-device `name`, `onBattery`, `lowBattery`, `overloaded`, `status` words |
| `service_failed` | `service` | per-unit `unit`, `active`, `scope` |
| `certificate_expiry` | `ingress` | per-certificate `path`, `subjectCn`, `notAfter` |
| `zfs_pool_degraded`, `zfs_pool_failed` | `zfs` | `zpoolStatus` text: per-pool `pool:`, `state:` and `errors:` lines |
| `security_critical`, `security_warning` | `security` | per-host `summary` counts and `findings` titles |
| `sensor_critical`, `sensor_warning` | `sensors` | per-chip `name`, per-sensor `label`, `path`, `value`, `unit`, `status`, and the `summary` severity counts / `truncated` flag |
| `clock_unsynchronized` | `clock` | `ntpEnabled`, `ntpSynchronized`, `ntpClient` |
| `reboot_required`, `kernel_update_pending` | `kernel` | `rebootRequired`, `rebootPackages`, `kernelUpdatePending`, `release`, `newestInstalledKernel` (top-level or `summary`) |
| `cpu_temperature` | `host_telemetry_cache` | the cached telemetry blob's `cpuTempC` (only while the row is fresh) |
| `memory_usage` | `host_telemetry_cache` | the cached telemetry blob's `memoryUsedGiB` / `memoryTotalGiB` (only while the row is fresh) |

The `disks` section (written by `GET /api/nodes/:id/disks` and `disk/smart`)
carries device identity and mount metadata only - no used/free capacity - so it
cannot back a usage rule today. Mount usage is read from the `storage` section's
`findmnt` output instead, which the frontend already parses for capacity
(`src/utils/zfsParser.ts`, `src/utils/datacenterSummary.ts`). The `ups` section
is the one written by the `system/ups` plugin (see [ups.md](ups.md)). The
`ingress` section is written by the `network/ingress` plugin's read (and
refreshed by the background section sweep; see [ingress.md](ingress.md)). The
`service` section is written by the `system/service` plugin's read, so it only
exists for a host after an operator has opened the service plugin page for it
(a background collector is a follow-up); its units are decoded tolerantly, the
same way the `ups` section is. The `zfs` section is written by the `storage/zfs`
plugin's read (and refreshed by the background section sweep; see
[zfs.md](zfs.md)). The `sensors` section is written by the `system/sensors`
plugin's read (and refreshed by the background section sweep; see
[sensors.md](sensors.md)).
`cpu_temperature` and `memory_usage` are the only rules that do not read a
`host_section_cache` row: they read the telemetry blob written on every
telemetry read, and only while that row is fresh (see [CPU
temperature](#cpu-temperature) and [Memory usage](#memory-usage)).

A host with no cached section is skipped silently. Nothing is ever fabricated:
if a section is absent, no alert is produced for it.

## Rule kinds and thresholds

| Kind              | Condition                                         | Severity   |
| ----------------- | ------------------------------------------------- | ---------- |
| `disk_usage`      | mount used / size >= 90%                          | `warning`  |
| `disk_usage`      | mount used / size >= 95%                          | `critical` |
| `pool_usage`      | pool allocated / size >= 90%                      | `warning`  |
| `pool_usage`      | pool allocated / size >= 95%                      | `critical` |
| `ups_on_battery`  | UPS is on battery (`onBattery` or `OB`)            | `warning`  |
| `ups_low_battery` | UPS reports a low battery (`lowBattery` or `LB`)   | `critical` |
| `ups_overloaded`  | UPS is overloaded (`overloaded` or `OVER`)        | `critical` |
| `service_failed`  | a service unit's active state is `failed`          | `critical` |
| `certificate_expiry` | certificate expires in at most 21 days           | `warning`  |
| `certificate_expiry` | certificate expires in at most 7 days, or is expired | `critical` |
| `zfs_pool_degraded` | pool state is `DEGRADED`, `OFFLINE` or unknown  | `warning`  |
| `zfs_pool_failed` | pool state is `FAULTED`, `UNAVAIL`, `REMOVED` or `SUSPENDED`, or the pool reports data errors | `critical` |
| `security_critical` | `summary.critical` > 0 | `critical` |
| `security_warning` | `summary.warning` > 0 | `warning` |
| `sensor_critical` | a sensor's `status` is `critical` | `critical` |
| `sensor_warning` | a sensor's `status` is `warning` | `warning` |
| `clock_unsynchronized` | NTP is enabled but the clock is not synchronized | `warning` |
| `reboot_required` | a reboot is pending (`rebootRequired`)       | `warning`  |
| `kernel_update_pending` | a newer kernel is installed than the running release (`kernelUpdatePending`) | `warning` |
| `cpu_temperature` | CPU temperature >= 85°C (default)                  | `warning`  |
| `cpu_temperature` | CPU temperature >= 95°C (default)                  | `critical` |
| `memory_usage`    | memory used / total >= 90% (fixed)                 | `warning`  |
| `memory_usage`    | memory used / total >= 95% (fixed)                 | `critical` |

Thresholds are inclusive: exactly 90% is a warning and exactly 95% is critical.
Percentages are rounded to two decimals before comparison so a value at the
threshold is not decided by floating point noise. CPU temperature thresholds are
inclusive too: exactly 85°C is a warning and exactly 95°C is critical.

The 90%/95% and 85°C/95°C values above are the **defaults** for the disk, pool
and CPU temperature rules. They can be overridden per request (see
[Threshold overrides](#threshold-overrides)); the UPS and service rules have no
thresholds, and the memory usage thresholds are **fixed** at 90% warning / 95%
critical with no setting or per-host override.
Each warning threshold must be strictly below its critical threshold, disk and
pool values must be finite numbers in `(0, 100]`, CPU temperatures finite
numbers in `(0, 150]`, and an invalid set is rejected with `400`.

## Threshold overrides

`GET /api/alerts` accepts six optional query parameters, each overriding one
default:

| Parameter   | Overrides                     |
| ----------- | ----------------------------- |
| `disk_warn` | disk warning threshold        |
| `disk_crit` | disk critical threshold       |
| `pool_warn` | pool warning threshold        |
| `pool_crit` | pool critical threshold       |
| `cpu_warn`  | CPU temperature warning threshold |
| `cpu_crit`  | CPU temperature critical threshold |

An absent parameter keeps its default, so `?disk_warn=80` only changes the disk
warning threshold and leaves the others at 90/95 (85/95 for the CPU
temperature). Values are parsed as numbers; a non-numeric value, `NaN`/`Inf`, a
value outside the rule's range (`(0, 100]` for disk and pool, `(0, 150]` for CPU
temperature), or a warning at or above its critical threshold returns `400` with
the usual `{"success": false, "error": "..."}` envelope. The query is validated
before the host cache is read. The background webhook notifier is not affected
by query parameters; it uses the persisted thresholds below.

## Persisted threshold settings

`GET /api/alerts/settings` returns the global threshold set and `PUT` updates
it. Both answer
`{"success": true, "thresholds": {"disk_warn": 90, "disk_crit": 95, "pool_warn": 90, "pool_crit": 95, "cpu_warn": 85, "cpu_crit": 95}, "defaults": {...}, "hostThresholds": {...}}`.

The values live in the daemon's SQLite settings store (`global_settings`, page
`alerts`) through `SettingsStore`, so they survive restarts and are shared by
every browser. `GET` merges them over the defaults; a missing, malformed or
invalid stored set falls back to the defaults (only a store error is a `500`).
`PUT` takes a partial body (`disk_warn`, `disk_crit`, `pool_warn`, `pool_crit`,
`cpu_warn`, `cpu_crit`), merges it over the stored values, validates the result
with the query-parameter rules and saves the complete set; an invalid or
malformed body is a `400` and persists nothing. Without a settings store, `GET`
serves the defaults and `PUT` returns `503`.

`hostThresholds` maps a host ID to a **partial** threshold set (`disk_warn`,
`disk_crit`, `pool_warn`, `pool_crit`, `cpu_warn`, `cpu_crit`); `GET` returns
`{}` when no override is stored, never `null`. `PUT` accepts it optionally:
absent keeps the stored map, present **replaces the whole map** (`{}` clears
every override). Host IDs are trimmed, non-empty and at most 128 characters,
unique after trimming, with at most 200 hosts; an entry may carry only those six
keys, each value must be in the global range, and merged with the global set
each warning must stay below its critical value. A violation is the usual `400`
with `success: false` and an error naming the problem. A host override applies
to that host's evaluation only; per-request query parameters still win over it.
A daemon that does not return `hostThresholds` at all is treated as not
supporting them, and the Alerts view never sends the field back to it, so its
stored map cannot be cleared by an empty body.

The persisted set is the default for every evaluation, not just the HTTP view:
the background webhook notifier and anything else calling `Snapshot` read it
too, so a threshold saved from the Alerts view changes what is actually
delivered. Per-request query parameters still override it for
`GET /api/alerts`, and with nothing stored (or a malformed or invalid stored
set) evaluation uses the built-in defaults. The Alerts view applies the
persisted set to its requests as well.

### Per-host threshold overrides

One host can override any subset of the same six parameters. The overrides live
on the same `alerts` settings page, in the `host_thresholds` field, as an object
mapping the canonical host ID (the `hostId` the snapshot already puts on each
alert) onto a partial threshold object:

```json
{"host_thresholds": {"host-1": {"disk_warn": 80, "cpu_crit": 90}}}
```

The HTTP payload uses `hostThresholds` for the same map. Only keys that differ
from the global set are stored. `GET /api/alerts/settings` always includes it -
`{}` when no host has an override, never `null`. `PUT /api/alerts/settings`
accepts it optionally: an absent field keeps the stored map, a present one
replaces the whole map (`{}` clears every override), while the global fields
keep their partial-merge semantics.

A request is validated before anything is persisted; a violation is a `400`
with the usual `{"success": false, "error": "..."}` envelope and stores nothing:

- host IDs are trimmed and must be non-empty after trimming, at most 128
  characters, and unique after trimming;
- at most 200 hosts;
- only the six parameter names above, each a finite number in that field's
  global range (`(0, 100]` for disk and pool, `(0, 150]` for CPU temperature);
- every host's merged set (the global set after this request's global update,
  then the host partial) must pass the same warning-before-critical validation,
  and the error names the host and field.

Evaluation precedence is **query > host > global > default**: for each host the
stored global set is overlaid by that host's partial overrides and then by the
`GET /api/alerts` query parameters. Hosts without an entry use the global set
exactly as before, and the webhook/email notifier (`Snapshot`) sees the same
per-host values without going through the HTTP route. The query always wins: if
a host's stored overrides conflict with it (the merged set would have a warning
at or above its critical value, for example stored disk 99/100 with
`?disk_crit=50`), that host resolves to the global+query set for the request and
its stored overrides are dropped rather than evaluated as an inverted pair.

Loading is tolerant: a malformed stored `host_thresholds` (wrong container
type, non-numeric values, unknown keys, an invalid merged set, more than 200
hosts) never fails a snapshot or a `GET`. Only the bad entries are dropped -
good hosts and good keys survive - and each distinct reason is logged once.
Numeric values stored as `float64`, `json.Number` or numeric strings decode
like the global values; anything else is an issue. A host entry whose merged set
is invalid is dropped, so that host falls back to the global set.

## Silences

A **silence** mutes one rule for one host, or for every host, until a deadline:
the operator tool for planned maintenance and known noisy conditions. It is
strictly read-only with respect to hosts - a silence never probes one, opens SSH
or runs a command; it only changes how the already cached snapshot is marked and
what the webhook notifier delivers.

A silence is one JSON object:

```json
{
  "id": "3f2a9c1b7d40",
  "kind": "disk_usage",
  "hostId": "host-1",
  "until": "2026-01-02T05:04:05Z",
  "created": "2026-01-02T03:04:05Z",
  "reason": "planned maintenance"
}
```

- `kind` is one of the rule kinds the engine can emit: `disk_usage`,
  `pool_usage`, `ups_on_battery`, `ups_low_battery`, `ups_overloaded`,
  `cpu_temperature`, `memory_usage`, `smart_health`, `service_failed`,
  `mdraid_degraded`, `mdraid_failed`, `certificate_expiry`, `zfs_pool_degraded`,
  `zfs_pool_failed`, `security_critical`, `security_warning`, `sensor_critical`,
  `sensor_warning`, `clock_unsynchronized`, `reboot_required`,
  `kernel_update_pending`.
- `hostId` is optional. Empty means every host; otherwise only alerts of that
  host are muted.
- `until` is the deadline (RFC 3339, UTC on the wire), `created` when the
  silence was made, and `reason` an optional free-text note.
- A silence **matches** an alert when its `kind` equals the alert's kind, its
  `hostId` is empty or equals the alert's host, and `until` is after the
  reference time. A matching alert is marked `"silenced": true` in the
  `GET /api/alerts` payload (the field is omitted when false); totals and every
  other field are unchanged.

### Endpoints

| Request | Behavior |
| ------- | -------- |
| `GET /api/alerts/silences` | `{"success":true,"silences":[...],"count":n}`, expired silences pruned, ordered by `until` ascending then `id`. |
| `POST /api/alerts/silences` | Creates one silence, `200` with `{"success":true,"silence":{...}}`. |
| `DELETE /api/alerts/silences?id=<id>` | Removes one silence, `200` when it existed. |

The POST body is
`{"kind":"disk_usage","hostId":"host-1","durationMinutes":60,"until":"2026-01-02T05:04:05Z","reason":"..."}`:

- `durationMinutes` and `until` are mutually exclusive (`400` when both are
  set). Neither means the default one hour, and `durationMinutes` must be
  between 1 and 10080 (seven days).
- `kind` is required and must be a known rule kind; `hostId`, when present, must
  not be blank; `until` must be in the future and at most seven days away;
  `reason` is capped at 200 characters. Any violation, or malformed JSON, is a
  `400` naming the offending field. Unknown body fields are ignored.
- Ids are deterministic: the first 12 hex characters of
  `sha256(kind|hostId|until RFC3339Nano|reason)`. Re-creating an identical
  silence returns the existing one instead of adding a duplicate.
- At most 100 active silences are stored; creating one more is a `400`.

`DELETE` answers `404` for an unknown id and `400` for a missing one. Without a
settings store, `GET` answers an empty list and `POST`/`DELETE` answer `503`.
Every other method is a `405`.

### Persistence and limits

Silences live next to the threshold overrides in the daemon's SQLite settings
store (`global_settings`, page `alerts`, field `silences`) as a JSON array, so
they survive restarts. Loading is tolerant: a missing field is an empty list, a
malformed or wrongly typed stored value is logged once and read as an empty
list, and an individual invalid entry is dropped instead of failing the whole
list. Writes are read-modify-write of the page and only rewrite what they own,
so a silence write keeps the stored thresholds and a threshold `PUT` keeps the
stored silences; the HTTP API serializes those writes with one mutex.

### Silences and the webhook notifier

The notifier (`Snapshot` path) sees the same `silenced` flag. A silenced alert
still counts as current, so it is **never reported as resolved**, but it
produces no transition: a pending delivery for it is dropped and nothing new is
queued. When the silence expires an unchanged alert is **not re-sent** until it
changes (or a reminder fires, when reminders are enabled). A silence that starts
after an alert was already delivered still lets its eventual disappearance be
reported as resolved.

### Silences in the Alerts view

The Alerts view (`src/components/AlertsView.tsx`) renders an **Alert silences**
panel between the active alerts and the history. It lists the active silences
(kind, host or `all hosts`, the deadline, the reason) and lets an operator
create one - kind, optional host, a duration preset or an explicit `until`, an
optional reason - and delete any row. The form mirrors the daemon validation
above and refuses an invalid input before sending it; the daemon still
validates every request and its error text is shown in the panel. A silence
failure is shown inside the panel and never blanks the alert list.

## Acknowledgments

An **acknowledgment** mutes one alert instance - one rule on one host,
optionally one source - until a deadline while keeping it visible and active:
the operator tool for "I have seen this, stop notifying me until it clears".
Unlike a silence it always names a host (a silence may mute every host), and
like a silence it is strictly read-only with respect to hosts.

An acknowledgment is one JSON object:

```json
{
  "id": "9c1b7d403f2a",
  "kind": "disk_usage",
  "hostId": "host-1",
  "source": "/data",
  "until": "2026-01-02T07:04:05Z",
  "created": "2026-01-02T03:04:05Z",
  "reason": "operator is on it"
}
```

- `kind` is one of the rule kinds (the same list as a silence), `hostId` is
  required, and `source` is optional: empty matches every source of that kind
  on the host, a set value must equal the alert's source exactly.
- `until` is the deadline (RFC 3339, UTC on the wire), `created` when the
  acknowledgment was made, and `reason` an optional free-text note.
- An acknowledgment **matches** an alert when it is active, its `kind` equals
  the alert's kind, its `hostId` equals the alert's host and its `source` is
  empty or equals the alert's source. A matching alert is marked
  `"acknowledged": true` in the `GET /api/alerts` payload (the field is omitted
  when false) and is still listed and counted; an alert matching both a
  silence and an acknowledgment carries both flags.

### Endpoints

| Request | Behavior |
| ------- | -------- |
| `GET /api/alerts/acknowledgments` | `{"success":true,"acknowledgments":[...],"count":n}`, expired acknowledgments pruned, ordered by `until` ascending then `id`. |
| `POST /api/alerts/acknowledgments` | Creates one acknowledgment, `200` with `{"success":true,"acknowledgment":{...}}`. |
| `DELETE /api/alerts/acknowledgments?id=<id>` | Removes one acknowledgment, `200` when it existed. |

The POST body is
`{"kind":"disk_usage","hostId":"host-1","source":"/data","durationMinutes":240,"until":"2026-01-02T07:04:05Z","reason":"..."}`:

- `durationMinutes` and `until` are mutually exclusive (`400` when both are
  set). Neither means the default four hours, and `durationMinutes` must be
  between 1 and 10080 (seven days).
- `kind` is required and must be a known rule kind; `hostId` is required and
  must not be blank; `until` must be in the future and at most seven days away;
  `reason` is capped at 200 characters. Any violation, or malformed JSON, is a
  `400` naming the offending field. Unknown body fields are ignored.
- Ids are deterministic: the first 12 hex characters of a sha256 over the
  length-prefixed `kind`, `hostId`, `source`, `until` (RFC3339Nano, UTC) and
  `reason`, so re-creating an identical acknowledgment returns the existing one
  instead of adding a duplicate.
- At most 100 active acknowledgments are stored (the cap is enforced after
  expired ones are pruned); creating one more is a `400`.

`DELETE` answers `404` for an unknown id and `400` for a missing one. Without a
settings store, `GET` answers an empty list and `POST`/`DELETE` answer `503`.
Every other method is a `405`.

### Persistence and the webhook notifier

Acknowledgments share the alerts settings page with the thresholds and
silences, under the `acknowledgments` field, and use the same tolerant decode:
a malformed stored value is logged once and read as an empty list, individual
invalid entries are dropped, and a broken settings store never fails a
snapshot.

The notifier treats an acknowledged alert exactly like a silenced one: it
counts as current (it is never reported resolved while muted), queues no
transition, sends no reminder and records nothing in the history. A resolution
is only announced when the consumer saw the active alert before the
acknowledgment, and an acknowledgment that expires with an unchanged alert does
not re-send it until it changes or a reminder fires.

### Acknowledgments in the Alerts view

The Alerts view renders an **Alert acknowledgments** panel next to the
silences. It lists the active acknowledgments (kind, host, source or every
source, deadline, reason) with a delete action, and lets an operator create one
- kind, required host, optional source, a duration preset or an explicit
`until`, an optional reason. The form mirrors the daemon validation above and
the daemon's error text is shown in the panel; a failure never blanks the alert
list.

The active alerts list itself also carries the mute state: a row the daemon
reported as `acknowledged` or `silenced` shows that badge instead of an action,
and an unmuted row with a known kind and host has an **Acknowledge** button.
That button creates a four-hour acknowledgment for the row and reloads the
snapshot and the panel; the full duration/source/reason form stays in the panel
below, and a failed request shows the daemon's error above the list.

## Certificate expiry

The `certificate_expiry` rule reads the cached `ingress` section (the
`network/ingress` Snapshot) and emits at most one alert per certificate
identity: `subjectCn` when it is set, else the certificate path. A certificate
at most **21 days** from `notAfter` is a `warning`, at most **7 days** or
already expired is a `critical`, and anything further out produces nothing.
Days are whole days (`int(notAfter.Sub(now).Hours()/24)`): exactly one day
reads `1 day`, and a positive remainder under a day reads `less than a day`.
The message appends the path in parentheses when it differs from the identity.

Renewal history repeats the same identity (Let's Encrypt keeps old copies under
`archive/`), so only the newest `notAfter` per identity is evaluated: an
archived copy can never keep or escalate a stale alert. An entry without a
`notAfter` is skipped with a warning, and a malformed payload becomes a per-host
warning, never an alert. Like every rule it is read-only: it reports an
expiring certificate, it does not renew one.

## ZFS pool health

The `zfs_pool_degraded` and `zfs_pool_failed` rules read the cached `zfs`
section (the `storage/zfs` plugin's Read payload) and judge its `zpoolStatus`
text, line by line: a `pool:` line starts a pool, the following `state:` line is
its state, and `errors:` lines belong to the current pool. The vdev config tree
is not parsed in this increment.

Each pool produces at most one alert, with the pool name as `source`:

| Condition | Kind | Severity | Message |
| --------- | ---- | -------- | ------- |
| state `FAULTED`, `UNAVAIL`, `REMOVED` or `SUSPENDED` | `zfs_pool_failed` | `critical` | `ZFS pool <pool> is <STATE>` |
| any errors line other than `No known data errors` | `zfs_pool_failed` | `critical` | `ZFS pool <pool> is <STATE>: <errors>` |
| state `DEGRADED`, `OFFLINE` or unknown | `zfs_pool_degraded` | `warning` | `ZFS pool <pool> is <STATE>` |

A pool that is `ONLINE` with no data errors produces nothing. The payload is
decoded tolerantly: `NO_ZPOOL` (an unprivileged host where `zpool status` needs
root), an empty or missing `zpoolStatus`, a wrong type, `null` and malformed
JSON are each one per-host warning and never a fake alert. Unknown state words
still warn, naming the pool and the raw state, rather than being assumed
healthy.

## Security posture

The `security_critical` and `security_warning` rules read the cached `security`
section (the `system/security` plugin's Read payload, refreshed by the
background section sweep) and turn its severity-ranked findings into at most two
alerts per host, with source `posture`:

| Condition | Kind | Severity |
| --------- | ---- | -------- |
| `summary.critical > 0` | `security_critical` | `critical` |
| `summary.warning > 0` | `security_warning` | `warning` |

The message shape is
`<n> <critical|warning> security finding[s]: <t1>; <t2>; <t3>[; and <m> more][ (list truncated)]`:

- The counts come from `summary.critical` / `summary.warning` only, never from
  the rows: the summary covers every finding before the plugin's 256-row cap.
- The titles are the distinct, non-empty `findings[].title` values whose
  severity matches, in payload order, at most three. `m` is the count minus the
  number of shown titles and the `; and <m> more` suffix is omitted when it is
  not positive.
- A count with no matching rows drops the colon and the titles:
  `1 critical security finding`. The noun is singular for one and plural
  otherwise.
- ` (list truncated)` is appended only when the payload's `truncated` flag is
  set.

Info findings never alert, zero counts never alert, an absent section produces
nothing, and the plugin's own `warnings` list is not turned into alerts. The
payload is decoded tolerantly: invalid JSON or anything that is not a JSON
object is one per-host warning, `security: cannot decode cached payload`, and
never an alert.

## Hardware sensors

The `sensor_critical` and `sensor_warning` rules read the cached `sensors`
section (the `system/sensors` plugin's Read payload, refreshed by the background
section sweep) and turn the plugin's per-sensor status into at most two alerts
per host, with source `hwmon`:

| Condition | Kind | Severity |
| --------- | ---- | -------- |
| a sensor's `status` is `critical` | `sensor_critical` | `critical` |
| a sensor's `status` is `warning` | `sensor_warning` | `warning` |

The severity comes from the hwmon chip's own published thresholds (`crit`,
`max`, `alarm`), applied by the plugin - not from engine thresholds - so these
rules take no threshold and have no override. `status` is matched
case-insensitively; `ok`, an empty status and anything unrecognized never alert,
and an `ok`-only or empty chip list is quiet.

The message shape is `<n> sensor[s] <critical|warning>: <name> <value> <unit>;
...; and <m> more[ (list truncated)]`:

- At most one alert per severity per host: one critical and one warning, no
  matter how many sensors tripped.
- The count comes from `summary.critical` / `summary.warning` when the summary
  is present, because it is counted over every sensor before the plugin's
  512-row cap; without a summary it is the number of matching listed rows.
- A name is `chip.name + " " + sensor.label` trimmed, falling back to the
  sensor's `path` and then to `sensor[<i>]`. The first three distinct names are
  shown with their value and unit, and `; and <m> more` appears when the count
  exceeds them.
- ` (list truncated)` is appended only when the payload's `summary.truncated`
  flag is set, so a capped list is never mistaken for the whole host.

The payload is decoded tolerantly, never as an error: an empty blob is one
warning, `null` is quiet, and anything that is not a JSON object is one warning
(`sensors section is not a JSON object`). A one-level `{"data":{...}}` envelope
is unwrapped; a non-list `chips`, a chip that is not an object, and a sensor
with a wrong-typed field are each skipped with a deterministic warning naming
the chip (and sensor) index, while the other sensors are still judged.

## Clock synchronization

The `clock_unsynchronized` rule reads the cached `clock` section (the
`system/clock` plugin's Read payload, refreshed by the background section
sweep) and emits at most one `warning` per host, with source `clock`:

| Condition | Alert |
| --------- | ----- |
| `ntpEnabled` is `true` and `ntpSynchronized` is `false` | `Clock not synchronized (NTP enabled[, client <ntpClient>])` |
| `ntpSynchronized` is `true` | none |
| `ntpEnabled` is `false` | none (NTP is intentionally off: there is no reference to judge drift against) |

The message names the detected NTP client in parentheses only when
`ntpClient` is non-empty: `Clock not synchronized (NTP enabled, client
chrony)`. An absent, `null` or empty section is quiet. The payload is decoded
tolerantly: the direct object and one-level `{"clock":{...}}` / `{"data":{...}}`
envelopes are accepted, unknown fields are ignored, and a wrong-typed field or
an undecodable section is one per-host warning (`clock: undecodable section`)
with no alert.

## Kernel reboot and update

The `reboot_required` and `kernel_update_pending` rules read the cached
`kernel` section (the `system/kernel` plugin's Read payload, refreshed by the
background section sweep) and emit at most one `warning` per rule per host, with
source `kernel`:

| Condition | Kind | Message |
| --------- | ---- | ------- |
| `rebootRequired` is `true` | `reboot_required` | `Reboot required` |
| `rebootRequired` is `true` with `rebootPackages` | `reboot_required` | `Reboot required (packages: a, b, c) (+N more)` |
| `kernelUpdatePending` is `true` | `kernel_update_pending` | `Kernel update pending: running <release>, newest installed <newestInstalledKernel>` |

The two flags are read from the top-level field or its `summary` counterpart
(whichever is `true`), and they are independent: a host with both pending gets
both alerts, never more than one of a kind. The package list names at most three
packages and counts the rest as `(+N more)`. The update message drops the
`, newest installed ...` part when `newestInstalledKernel` is empty, and becomes
just `Kernel update pending` when `release` is empty too.

An absent, `null` or empty section is quiet. The payload is decoded tolerantly:
the direct object and one-level `{"kernel":{...}}` / `{"data":{...}}` envelopes
are accepted, unknown fields are ignored, and a wrong-typed `rebootRequired`,
`kernelUpdatePending`, `rebootPackages`, `release` or `newestInstalledKernel`
is one warning for that field (treated as false/empty) while the other fields
are still judged. An undecodable section is one per-host warning
(`kernel: undecodable section`) and never an alert.

## CPU temperature

The `cpu_temperature` rule reads `cpuTempC` from the cached telemetry blob in
`host_telemetry_cache` (written on every telemetry read; Glances fills it from
its `temperature_core`/`temperature_sensor` values). It is evaluated read-only,
like every other rule, and produces at most one alert per host with source
`cpu`:

| Condition            | Severity   | Message                                                                 |
| -------------------- | ---------- | ----------------------------------------------------------------------- |
| `cpuTempC >= 95`     | `critical` | `CPU temperature 96.0°C is at or above the critical threshold (95°C)`   |
| `85 <= cpuTempC < 95`| `warning`  | `CPU temperature 85.0°C is at or above the warning threshold (85°C)`    |

The 95°C/85°C values above are the defaults. Like the disk and pool thresholds,
they are configurable through the alert settings store (`cpu_warn`/`cpu_crit`
via `PUT /api/alerts/settings`) and per request (`GET /api/alerts?cpu_warn=...&cpu_crit=...`);
the message always names the threshold that fired.
`cpuTempC` accepts a JSON number or a numeric string; any other type is a
per-host warning and never an alert. A reading of zero or below is treated as
**unknown** and skipped: Glances leaves `cpuTempC` at `0` when it found no
temperature sensor, and an absent field is skipped silently too. A missing,
negative or zero reading therefore never alerts.

Telemetry is only evaluated while it is fresh: a row older than **five
minutes** is ignored silently. The default Glances poll is 45 seconds, so five
minutes tolerates a few missed polls, but a host that stopped reporting cannot
keep alerting from minutes-old data.

## Memory usage

The `memory_usage` rule reads `memoryUsedGiB` and `memoryTotalGiB` from the same
cached telemetry blob as the CPU temperature rule. Both come from `free -m`:
used is total minus free, buffers and cache, and total is the physical memory.
It produces at most one alert per host with source `memory`:

| Condition              | Severity   | Message                                                        |
| ---------------------- | ---------- | -------------------------------------------------------------- |
| `used / total >= 95%`  | `critical` | `memory usage is 95% (critical threshold 95%)`                  |
| `90% <= used/total < 95%` | `warning` | `memory usage is 93.5% (warning threshold 90%)`                |

The thresholds are **fixed** at 90% warning / 95% critical in this increment:
unlike the disk, pool and CPU temperature thresholds they are not in the
settings store and have no per-host override. Percentages are clamped to
`[0, 100]` and rounded to two decimals before comparison, like the disk and pool
rules. Both fields accept a JSON number or a numeric string; any other type is a
per-host warning (`telemetry section: memoryUsedGiB is not a number`) and never
an alert. A zero or negative used or total reading is treated as **not
measured** and skipped: zero is the default when the probe failed. An absent
field is skipped silently. The rule shares the five-minute freshness bound with
the CPU temperature rule, and the two run independently on the same blob: one
host can produce both alerts.

## Endpoint

`GET /api/alerts` returns `200` with:

```json
{
  "success": true,
  "alerts": [
    {
      "hostId": "host-1",
      "hostname": "pve-1",
      "datacenter": "dc-1",
      "severity": "critical",
      "kind": "pool_usage",
      "source": "tank",
      "message": "pool tank is 96.0% full (critical threshold 95%)"
    }
  ],
  "totals": { "critical": 1, "warning": 0, "hosts": 1 },
  "warnings": []
}
```

- `source` names the mount point, pool or UPS device an alert is about.
- `totals.critical` and `totals.warning` count alerts; `totals.hosts` counts the
  distinct hosts with at least one alert.
- `alerts` and `warnings` are always `[]`, never `null`.
- Ordering is deterministic: alerts by severity (critical first), then hostname,
  kind and source; warnings lexicographically.
- A malformed or partial section becomes a per-host warning (prefixed with the
  hostname) and never a 500 for the whole response. Unknown fields are ignored,
  and a mount or pool that simply has no capacity columns is skipped silently.
- A store failure is a JSON `500`. Every store call is preceded by a context
  check under the request's 5s timeout.

## Alerts view

The read-only Alerts view lives in Datacenter Settings under **System & Clock →
Alerts** (`#/datacenter/settings/system/alerts`, `src/components/AlertsView.tsx`).
It fetches `GET /api/alerts` once and shows summary cards for critical alerts,
warning alerts and hosts with alerts; the alerts themselves are grouped by host
(hostname and datacenter) with severity, kind, source and message, and can be
filtered by severity (all / critical / warning) or free text over hostname,
kind, source and message. When the API returns `warnings[]` they are shown in a
collapsible block.

The view is read-only for the alert snapshot itself: it does not configure
delivery and never probes a host. It is a thin renderer of the same daemon
snapshot described above; the only mutations it offers are the silence and
acknowledgment create/delete calls.

## Threshold overrides in the UI

Above the alert list, the Alerts view renders a collapsed **Threshold overrides**
panel (`src/components/AlertThresholdsPanel.tsx`) with six inputs: disk warning,
disk critical, pool warning, pool critical, CPU warning and CPU critical. It
enforces the same rules as the API - every value greater than 0, disk and pool
at most 100, CPU temperature at most 150 °C, each warning strictly below its
critical value - and shows violations inline instead of sending the request.

The defaults are 90% warning / 95% critical for both disk and pool and 85 °C
warning / 95 °C critical for the CPU temperature. The view loads the
daemon-persisted values on mount and sends them as query parameters only when
they differ from the defaults, in the fixed order `disk_warn`, `disk_crit`,
`pool_warn`, `pool_crit`, `cpu_warn`, `cpu_crit` (defaults request exactly
`/api/alerts`). Apply and Reset save all six values with
`PUT /api/alerts/settings`; `localStorage` (key `atc-alert-thresholds`) is only
the cache and offline fallback, so a failed save keeps the values in effect
locally and shows an inline error instead. **Reset to defaults** restores 90/95
for disk and pool and 85/95 for CPU, and saves that too.

Below the six global inputs the same panel has a **Per-host overrides**
sub-section, enabled only when the daemon's settings payload contained
`hostThresholds`. It lists each overridden host with its fields and a Remove
button, an `n of 200 hosts` count, and an add row: a host ID input suggested
from the host IDs of the current alerts (labeled by hostname) plus the same six
optional numeric inputs, where empty inherits the global value. Errors - empty
or duplicate host ID, unknown field, out-of-range value, or a warning at or
above its critical value once merged with the global set - render inline and
disable Apply. Apply sends the global set and the complete host map in one
`PUT /api/alerts/settings`; a rejected save keeps the local values and shows
the daemon error. When the daemon does not send `hostThresholds`, the
sub-section says so and stays disabled instead of silently saving an empty map.

## Webhook delivery

The daemon can push alert **transitions** to one webhook in the background, so
operators do not have to poll `GET /api/alerts`. Delivery is off unless
`ATC_ALERT_WEBHOOK_URL` is set; the transitions are still recorded in the alert
history (below) when that store exists. The notifier lives in
`backend-go/pkg/alertnotify` and reuses the same `Snapshot` evaluation as the
HTTP route, with the persisted threshold settings (defaults when none are
stored). It is read-only with respect to hosts: the side effects are the
outbound POST and the alert history write.

| Environment variable          | Default | Meaning                                              |
| ----------------------------- | ------- | ---------------------------------------------------- |
| `ATC_ALERT_WEBHOOK_URL`        | (empty) | Webhook target; empty disables delivery. Must be http(s). |
| `ATC_ALERT_WEBHOOK_INTERVAL`   | `1m`    | Snapshot cadence; values below `10s` fall back to `1m`. |
| `ATC_ALERT_WEBHOOK_COOLDOWN`   | `6h`    | Minimum gap between reminders, if reminders are enabled. |
| `ATC_ALERT_WEBHOOK_TIMEOUT`    | `10s`   | Timeout for one POST.                                 |

The first snapshot runs immediately, then one per interval. Alert identity is
`hostId + kind + source`: a new alert is delivered as active, a disappeared one
as resolved, and a severity change for the same identity is a new active
transition. Unchanged active alerts are **never re-sent** by default (the
`Reminders` option, off in the daemon, could re-send them at most once per
cooldown).

The POST body is JSON with a Slack-friendly `text`, a Block Kit `blocks`
rendering, structured lists and the current totals:

```json
{
  "text": "ATC alerts: 1 active, 0 resolved (critical 1, warning 0, hosts 1)\nACTIVE [critical] pve-1 pool_usage tank: pool tank is 96.0% full",
  "blocks": [
    { "type": "header", "text": { "type": "plain_text", "text": "ATC alerts: 1 active, 0 resolved" } },
    { "type": "context", "elements": [ { "type": "mrkdwn", "text": "critical 1 · warning 0 · hosts 1" } ] },
    { "type": "section", "text": { "type": "mrkdwn", "text": "*ACTIVE* [CRITICAL] pve-1\npool_usage · tank\npool tank is 96.0% full" } }
  ],
  "active": [ { "hostId": "host-1", "hostname": "pve-1", "...": "..." } ],
  "resolved": [],
  "totals": { "critical": 1, "warning": 0, "hosts": 1 }
}
```

- `blocks` is the Slack Block Kit rendering of the same batch: a header
  (`ATC alerts: N active, M resolved`), a context line with the totals, one
  section per alert (`*ACTIVE*`/`*RESOLVED*`, uppercase severity, host, kind,
  source and message) and, when the 50-block cap drops alerts, a final
  `…and K more in text` context line. `&`, `<` and `>` in mrkdwn text are
  escaped as `&amp;`, `&lt;` and `&gt;`, so an alert message cannot inject a
  link or mention. Slack incoming webhooks render it natively; every other
  consumer can ignore it and keep using `text`. It is omitted when a batch has
  no alerts, and a section text is capped at 3000 characters.
- At most 20 alert entries go into one payload and `text` is truncated to 2000
  characters; the rest stays pending for the next tick.
- A failed snapshot, a non-2xx response or a network error is logged
  (rate-limited) and retried on the next tick. The pending transition is kept
  until a delivery succeeds, and only one delivery is in flight at a time.
- The URL is validated at startup and its query string is never logged, so a
  token embedded in it does not end up in the log. Transport errors are
  stripped of the request URL before they are logged.

## Alert history

Every alert transition the notifier sees is persisted in the shared
`hosts-cache.sqlite` file, in its own `alert_history` table (the host cache
schema and `global_settings` are untouched), and served read-only:

`GET /api/alerts/history[?filters]` returns `200` with:

```json
{
  "success": true,
  "entries": [
    {
      "id": 42,
      "recordedAt": "2026-01-02T03:04:05Z",
      "transition": "fired",
      "hostId": "host-1",
      "hostname": "pve-1",
      "datacenter": "dc-1",
      "severity": "critical",
      "kind": "pool_usage",
      "source": "tank",
      "message": "pool tank is 96.0% full (critical threshold 95%)"
    }
  ]
}
```

- Entries are newest first (`id` descending). `entries` is always `[]`, never
  `null`.
- `transition` is `fired` (a new alert or a severity change, carrying the
  current severity) or `resolved` (the alert disappeared, carrying the last
  known severity and message). Reminder re-sends are not transitions and are
  not recorded.
- `recordedAt` is the notifier clock in UTC, RFC 3339.
- Without a history store the route answers `503`
  `{"success": false, "error": "history store unavailable"}`; a store failure
  is a `500`. Only `GET` is allowed (`405` otherwise).
- At most 5000 transitions are kept: each write prunes the oldest rows beyond
  that cap, so the file cannot grow without bound.

Both history endpoints accept the same optional filter parameters:

| Parameter | Meaning |
| --------- | ------- |
| `limit` | Read: defaults to 50, clamped to 1..500. Export: defaults to the retention window (5000), clamped to 1..5000. A non-integer or a value below 1 is a `400`. |
| `host_id` | Exact host match. |
| `kind` | Exact rule-kind match. |
| `severity` | Exact severity match (`critical` or `warning`). |
| `transition` | Exact transition match (`fired` or `resolved`). |
| `since` | Inclusive lower bound on `recordedAt`. |
| `until` | Inclusive upper bound on `recordedAt`. |

Filter values are trimmed and an empty value means "no filter". The
host/kind/severity/transition sets are open: any value is accepted and an
unknown one simply matches nothing (it is not a `400`). `since` and `until` are
RFC 3339 timestamps only - the same format `recordedAt` uses, UTC on the wire -
and are converted to UTC before the lexicographic comparison; a malformed
timestamp, or a `since` after `until`, is a `400` naming the parameter.

### CSV export

`GET /api/alerts/history/export[?filters]` serves the same filtered rows as a
CSV attachment for offline analysis:

- `Content-Type: text/csv; charset=utf-8` and
  `Content-Disposition: attachment; filename="alert-history.csv"`.
- The header is
  `id,recordedAt,transition,hostId,hostname,datacenter,severity,kind,source,message`
  and each entry follows as one row, newest first, quoted by `encoding/csv`
  (RFC 4180) when a field contains a comma, a quote or a newline.
- The limit is bounded by the retention window instead of the read endpoint's
  500: absent means 5000, values above are clamped, so an export can cover
  every kept transition.
- A non-`GET` method is a `405` with `Allow: GET`; an invalid filter is a
  `400`, a missing store a `503` and a store failure a `500`. Once the CSV
  headers are sent a write error can only stop the stream, not change the
  status.

The notifier records each transition once, before delivery, so a webhook that
fails and is retried on a later tick does not duplicate the entry. A history
write error is logged (rate-limited) and never stops webhook delivery. When
`ATC_ALERT_WEBHOOK_URL` is empty but the history store exists, the daemon runs
in **history-only mode**: transitions are recorded, nothing is POSTed and no
undeliverable retries accumulate.

### Alert history in the Alerts view

Below the active alerts, the Alerts view renders a read-only **Alert history**
panel (`src/components/AlertHistoryPanel.tsx`) fed by
`GET /api/alerts/history?limit=N`. Entries are shown newest first with the
recorded time (UTC, raw RFC3339 string in the `title`), a `fired`/`resolved`
badge, severity, hostname (datacenter muted), kind/source and message. A small
selector requests 20, 50 or 100 entries; the daemon defaults to 50 and caps a
response at 500. Transition and severity chips plus a free-text filter over
host, datacenter, kind, source and message narrow the loaded rows client-side
(without a refetch); a count line shows the filtered rows out of the loaded
ones and a distinct state appears when nothing matches. The CSV button
downloads the server export for the applied filters (every matching row, up to
the retention window) while the JSON button downloads the loaded,
client-filtered rows and stays disabled when nothing is loaded; the panel never
acknowledges, silences or deletes anything. A history failure (for example the
`503` when the store is unavailable) is shown inside the panel and never blanks
or breaks the active alerts above it.

A second filter row narrows the read on the daemon instead of the loaded page:
the host select (one option per host seen in the loaded rows, plus the applied
host), the rule kind and `since`/`until` bounds. The date inputs are **UTC** (a
datetime-local value is sent as UTC RFC3339), and Apply only sends a parseable,
ordered range - an invalid or inverted bound is shown inline instead. Severity
and transition chips are sent too when they are not `all`; the free-text filter
stays client-side. Applying refetches with the same 20/50/100 limit, and Clear
resets both the draft and the applied filters.

## What it does not do

This increment does not deliver email or Slack-native block formatting (the
generic webhook above is the only delivery path), and the history panel only
reads and exports (no delete). It adds no rule whose data
source is not already cached by the daemon. The Alerts view displays the
snapshot and the persisted history and creates or deletes silences and
acknowledgments; it adds no other mutation.

## Follow-ups

- Email delivery, Slack block formatting and a datacenter settings page for
  delivery (the generic webhook exists).
- Disk usage from a dedicated source: the `disks` section would need usage
  columns (or a filesystem-usage section) before a rule can read it.
- Rules over live host state (for example systemd unit state) once that state is
  cached.

# Alerting Engine (`GET /api/alerts`)

The alerting engine evaluates the host state Air Traffic Control has **already
cached** and reports conditions that deserve an operator's attention. This first
increment is strictly read-only: it evaluates rules, returns them over HTTP, and
does nothing else. It never probes a host, opens SSH, runs a command, mutates
host state or delivers a notification.

## Where the data comes from

Rules read only `host_section_cache` rows through `hostcache.GetAllHosts` and
`hostcache.GetHostSection`:

| Rule kind      | Cached section | Fields used                                                                 |
| -------------- | -------------- | --------------------------------------------------------------------------- |
| `disk_usage`   | `storage`      | `findmnt` command output: per-mount `target`/`source`, `size`, `used`, `use%` |
| `pool_usage`   | `storage`      | `zpoolList` command output: per-pool `SIZE` and `ALLOC` columns             |
| `ups_on_battery`, `ups_low_battery`, `ups_overloaded` | `ups` | per-device `name`, `onBattery`, `lowBattery`, `overloaded`, `status` words |

The `disks` section (written by `GET /api/nodes/:id/disks` and `disk/smart`)
carries device identity and mount metadata only - no used/free capacity - so it
cannot back a usage rule today. Mount usage is read from the `storage` section's
`findmnt` output instead, which the frontend already parses for capacity
(`src/utils/zfsParser.ts`, `src/utils/datacenterSummary.ts`). The `ups` section
is the one written by the `system/ups` plugin (see [ups.md](ups.md)).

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

Thresholds are inclusive: exactly 90% is a warning and exactly 95% is critical.
Percentages are rounded to two decimals before comparison so a value at the
threshold is not decided by floating point noise.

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

The view is strictly read-only: it does not acknowledge or silence alerts, does
not configure delivery, and never probes a host. It is a thin renderer of the
same daemon snapshot described above.

## What it does not do

This increment does not deliver alerts anywhere (Slack, email, webhook), does
not persist history, does not acknowledge or silence alerts, and has no
settings or configurable thresholds. It adds no rule whose data source is not a
cached section. The Alerts view only displays the snapshot; it adds no
mutation.

## Follow-ups

- Alert delivery (Slack/email/webhook) and a datacenter settings page for it.
- Alert history and acknowledge/silence state (the Alerts view is read-only).
- Configurable thresholds instead of the fixed 90%/95%.
- Disk usage from a dedicated source: the `disks` section would need usage
  columns (or a filesystem-usage section) before a rule can read it.
- Rules over live host state (for example systemd unit state) once that state is
  cached.

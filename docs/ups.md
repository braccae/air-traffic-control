# UPS & Power Monitoring (`system/ups`)

The `system/ups` plugin reports the state of UPS devices that a host monitors through
[NUT (Network UPS Tools)](https://networkupstools.org/). It is a read-only host plugin:
it inspects power state and never changes it.

## Where the data comes from

NUT splits into a driver that talks to the UPS (USB or serial), a server (`upsd`) that
exposes device state, and clients such as `upsc` that query the server. ATC runs the
`upsc` client over the host connection:

- `upsc -l` lists the UPS names known to the local (or configured remote) `upsd`.
- `upsc <name>` prints that device's variables as `key: value` lines.

The client comes from the NUT client package (`nut-client` on apt/dnf, `nut` on apk).
The plugin needs no controller-side Ansible collections.

## What the plugin reads

For each device (at most 8, sorted by name for deterministic output) it parses:

- identity: `device.mfr`, `device.model`, `device.serial`
- `ups.status` words, mapped onto `onBattery` (`OB`), `lowBattery` (`LB`) and
  `overloaded` (`OVER`)
- `battery.charge` (%), `battery.runtime` (seconds), `ups.load` (%)
- `input.voltage`, `output.voltage`, `battery.voltage`, `ups.temperature`

Unknown variables are ignored, and a malformed numeric value is skipped with a warning
naming the device and variable instead of failing the whole collection. Device names are
validated against `^[A-Za-z0-9._-]+$` before they are used in a command, because the
runner executes a command string. If `upsc -l` reports nothing but plain `upsc` works,
the default device name `ups` is used. Command failures become warnings; only context
cancellation or deadline expiry is returned as an error.

## Read-only by design

There is no `Actor`, no actions, no context menu, no settings page in the plugin
itself and no mutation path. It never stops a service, switches a UPS outlet, or shuts
a host down. There is no Ansible playbook in this plugin.

## Cross-host aggregation API (`GET /api/ups`)

The daemon mounts a read-only aggregation route next to the other read-only APIs
(IPAM, topology). It gathers input only from state it already has: the cached `ups`
section of every host. That section is written by the daemon when a UPS read succeeds
through the node plugin API (`GET /api/nodes/:id/plugins/system/ups`) - for example
when an operator opens the UPS plugin page for a host. The aggregation and alerting
APIs only read that cache. They never probe a host, open SSH, run a command or mutate
anything.

A host therefore appears in the overview only after its UPS plugin page has been read
at least once; after that the background cache manager re-reads it when the cached
section is older than the configured refresh interval (five minutes by default), so it
stays current without another page visit. `ATC_SECTION_REFRESH_INTERVAL` tunes that
interval or disables it with `0`, and `ATC_SECTION_REFRESH_DISABLE` can include `ups`
to opt the section out of background refresh; an explicit plugin-page read still
refreshes it. See [plugin-system.md §5.1](plugin-system.md#51-background-section-refresh).

Response:

```json
{
  "success": true,
  "hosts": [
    {
      "hostId": "host-1",
      "hostname": "pve-1",
      "datacenter": "dc-1",
      "devices": [ { "name": "ups", "status": ["OL"], "batteryCharge": 100, "batteryRuntime": 3600, "load": 12, "onBattery": false, "lowBattery": false, "overloaded": false } ],
      "warnings": []
    }
  ],
  "totals": { "hosts": 1, "hostsWithDevices": 1, "devices": 1, "onBattery": 0, "lowBattery": 0, "overloaded": 0 },
  "warnings": []
}
```

- `totals.onBattery`, `lowBattery` and `overloaded` count **devices**, not hosts.
- A host without a cached section is skipped silently. Malformed or partial section
  JSON becomes a per-host warning (flattened into the top-level `warnings` list) and
  never a 500 for the whole response; unknown fields are ignored and numeric strings
  are accepted. A store failure is a JSON 500.
- Output is deterministic: hosts sort by hostname then host id, devices by name.

## Datacenter view

Datacenter Settings → System & Clock → **UPS & Power**
(`#/datacenter/settings/system/ups`) renders the aggregation API:

- summary cards for hosts reporting, devices, on battery, low battery and overloaded;
- one card per host listing each device with its status badges (`OL`, `OB`, `LB`,
  `CHRG`, `OVER`, …), battery charge and runtime, load, and voltages/temperature when
  reported;
- a free-text filter and an "on battery only" toggle;
- distinct loading, error, empty and no-match states.

The view is strictly read-only, like the API behind it. It shows what the hosts last
reported; a host that has never cached UPS state simply does not appear.

## Planned follow-ups

- Per-host NUT server settings (host/port/credentials for a remote `upsd`).
- Graceful shutdown wiring on low battery. That is destructive, so it needs an
  explicit approval gate and a separate increment.
- Any UPS action or context-menu command (outlet switching, self-test, …).

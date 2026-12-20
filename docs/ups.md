# UPS & Power Monitoring (`system/ups`)

The `system/ups` plugin reports the state of UPS devices that a host monitors through
[NUT (Network UPS Tools)](https://networkupstools.org/). It is a read-only host plugin:
it inspects power state and never changes it.

## Where the data comes from

NUT splits into a driver that talks to the UPS (USB or serial), a server (`upsd`) that
exposes device state, and clients such as `upsc` that query the server. ATC runs the
`upsc` client over the host connection:

- `upsc -l [hostname[:port]]` lists the UPS names known to the local (or configured
  remote) `upsd`.
- `upsc <name>[@hostname[:port]]` prints that device's variables as `key: value` lines.

The server is addressed positionally, and `hostname` defaults to `localhost` while
`port` defaults to `3493`. `upsc` has no option for choosing the server: `-h` prints
its help text, not a host. Read-only NUT access needs no credentials (`upsc` accepts
none); a protected server is configured with `nutauth.conf`, passed with `-A`.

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
runner executes a command string. If `upsc -l` reports nothing but `upsc ups` works,
the default device name `ups` is used. Command failures become warnings; only context
cancellation or deadline expiry is returned as an error.

After a device's `upsc` query succeeds, the plugin also inventories its instant commands
with `upscmd -l <name>[@hostname[:port]]`, addressed positionally exactly like `upsc`.
Each `name - description` line (or a bare `name` when the description query fails) is
kept, with the name validated against `^[A-Za-z0-9._-]+$`, deduplicated, sorted and
capped at 32 per device. This is listing only: no `upscmd` form without `-l` is ever run
and no credentials are passed. A failed listing is a warning, not a device failure.

## Per-host NUT server settings

By default `upsc` talks to the local `upsd`. When the UPS is attached to another
machine, set the NUT server for the host in the node edit modal (**Edit Node &
Connection Settings → Connection & Authentication Options → UPS / NUT server**).
The values are stored as `pluginOverrides` keys on the node:

- `nut_host` - hostname or IP of the remote `upsd`; empty (the default) means the
  local server.
- `nut_port` - its TCP port, default `3493`.

Every `upsc` call in a UPS collection addresses that server positionally:
`upsc -l <host>[:<port>]` to list devices and `upsc <name>@<host>[:<port>]` to query
one, including the `ups ups` fallback when listing returns nothing. With no override
the commands stay local (`upsc -l`, `upsc <name>`). A port without a host targets
`localhost:<port>`, matching `upsc`'s default host. The host must match
`^[A-Za-z0-9._:-]+$` (hostnames, IPv4 and bare IPv6; no zone IDs or shell
metacharacters) and the port must be an integer in `1..65535`. A configured value
that fails validation is ignored with a warning in the collection result, and
collection continues against the local default. An IPv6 host with a port is
written as the host alone: `host:port` would be ambiguous and `upsc` documents no
bracket syntax, so the port is dropped with a warning. These are not credentials:
read-only `upsc` needs none, and a protected `upsd` is handled through
`nutauth.conf` (`-A`) instead, which is not wired up yet.

## Read-only by design

There is no `Actor`, no actions, no context menu, no settings page in the plugin
itself and no mutation path. It honors the per-host `nut_host` / `nut_port`
overrides above, but never stops a service, switches a UPS outlet, or shuts a host
down. There is no Ansible playbook in this plugin.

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

- NUT server authentication for a protected remote `upsd` via `nutauth.conf`
  (`upsc -A`).
- Graceful shutdown wiring on low battery. That is destructive, so it needs an
  explicit approval gate and a separate increment.
- Any UPS action or context-menu command (outlet switching, self-test, …).

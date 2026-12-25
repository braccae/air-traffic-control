# UPS & Power Monitoring (`system/ups`)

The `system/ups` plugin reports the state of UPS devices that a host monitors through
[NUT (Network UPS Tools)](https://networkupstools.org/) and provides staging-only
graceful shutdown actions compiled for the Ansible mutation queue. All collection
probes and reads remain strictly read-only, and nothing in the plugin executes
shutdown or configuration commands directly.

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

## Graceful shutdown actions (staging-only)

`system/ups` implements `plugin.Actor` and `newapi.ManagementPlugin` to expose two
staging-only mutations compiled into declarative Ansible `TaskSpec`s for the
mutation queue. The plugin never executes commands directly and never compiles
`ansible.builtin.shell` steps. Validation rejects unknown actions, unknown option
keys, missing required keys, wrong types (including non-integral floats, booleans,
strings-as-integers, `NaN`, and `Inf`), out-of-range numbers, and invalid strings
with non-echoing errors that never embed raw untrusted input.

### `configure_shutdown`

Writes deterministic `key=value\n` policy settings to `/etc/nut/atc-shutdown.conf`
and reloads `nut-monitor`. Allowed option keys only:

| Option | Type | Bounds / Enum | Required |
| --- | --- | --- | --- |
| `upsName` | string | `^[A-Za-z0-9._-]+$`, length `1..64` | yes |
| `minChargePct` | integer (`int`, `int64`, or integral JSON `float64`) | `5..95` | yes |
| `minRuntimeSec` | integer (`int`, `int64`, or integral JSON `float64`) | `60..7200` | yes |
| `shutdownDelaySec` | integer (`int`, `int64`, or integral JSON `float64`) | `0..300` | yes |
| `mode` | select string | `poweroff` or `halt` | yes |

Compiled Ansible steps:

1. `ansible.builtin.copy` to `/etc/nut/atc-shutdown.conf` (`mode: "0640"`,
   `owner: "root"`, `group: "nut"`) with deterministic sorted `key=value\n`
   content:
   ```text
   MIN_CHARGE_PCT=<minChargePct>
   MIN_RUNTIME_SEC=<minRuntimeSec>
   SHUTDOWN_DELAY_SEC=<shutdownDelaySec>
   SHUTDOWN_MODE=<mode>
   UPS_NAME=<upsName>
   ```
2. `ansible.builtin.systemd` with `name: "nut-monitor"`, `state: "reloaded"`, and
   `ignore_errors: false` so a reload failure halts the mutation queue.

### `graceful_shutdown`

Stages a single fixed-argv `ansible.builtin.command` step (no shell and no
interpolated user input). Marked `Dangerous: true` with an explicit confirmation
prompt. Allowed option keys only:

| Option | Type | Bounds / Enum | Required |
| --- | --- | --- | --- |
| `delay` | select string | `now`, `1m`, or `5m` | yes |
| `upsName` | string | `^[A-Za-z0-9._-]+$`, length `1..64` (rejected if empty/invalid when present) | no |

Fixed argv table:

| `delay` | Compiled `ansible.builtin.command` `argv` |
| --- | --- |
| `now` | `["systemctl", "poweroff"]` |
| `1m` | `["shutdown", "-h", "+1", "ATC UPS graceful shutdown"]` |
| `5m` | `["shutdown", "-h", "+5", "ATC UPS graceful shutdown"]` |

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
      "warnings": [],
      "shutdownCapable": true,
      "shutdownActions": ["configure_shutdown", "graceful_shutdown"]
    }
  ],
  "totals": { "hosts": 1, "hostsWithDevices": 1, "devices": 1, "onBattery": 0, "lowBattery": 0, "overloaded": 0 },
  "warnings": []
}
```

- `shutdownCapable` is `true` when the host reports at least one UPS device
  (`len(devices) > 0`), and `false` otherwise.
- `shutdownActions` lists `["configure_shutdown", "graceful_shutdown"]` in
  deterministic order when `shutdownCapable` is `true`, and is omitted when
  `shutdownCapable` is `false`.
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

The view shows what the hosts last reported; a host that has never cached UPS state
simply does not appear.

### Staging controls

When a host reports `shutdownCapable: true` (with `shutdownActions`), its card shows
staging-only controls wired to the Ansible mutation queue:

- **configure_shutdown** - UPS name, min charge % (`5..95`), min runtime s (`60..7200`),
  shutdown delay s (`0..300`) and mode (`poweroff` | `halt`) with a
  **Stage shutdown config** button.
- **graceful_shutdown** - delay (`now` | `1m` | `5m`), optional UPS name, and a
  visually distinct **Stage graceful shutdown** button that opens an inline
  confirmation panel before anything is staged.
- Each action compiles through the daemon and posts to `POST /api/queue/task`;
  nothing calls `/api/queue/execute` or runs a command directly. Staged tasks wait
  for confirmation and execution in Global Tasks, and per-host success or error
  feedback is shown on the card.
- `/api/nodes` resolves each host id to its node record. If the node list fails to load
  or a host is missing, the inventory still renders and staging buttons stay disabled
  with a tooltip explaining why.

## Planned follow-ups

- NUT server authentication for a protected remote `upsd` via `nutauth.conf`
  (`upsc -A`).
- Any UPS instant command action (outlet switching, self-test, …).

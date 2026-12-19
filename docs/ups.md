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

Increment 1 has no `Actor`, no actions, no context menu, no settings page and no
frontend. It never stops a service, switches a UPS outlet, or shuts a host down. There
is no Ansible playbook and no mutation path in this plugin.

## Planned follow-ups

- API aggregation (`GET /api/ups`) across hosts.
- A frontend view under Datacenter Settings.
- Per-host NUT server settings (host/port/credentials for a remote `upsd`).
- Graceful shutdown wiring on low battery. That is destructive, so it needs an
  explicit approval gate and a separate increment.

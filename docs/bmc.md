# BMC / out-of-band inventory (`system/bmc`)

`system/bmc` is a Go plugin that inventories the baseboard management
controller (BMC) of a physical server through `ipmitool` running on the managed
Linux host (or Redfish), and compiles one gated power-control action.

| Piece | Location |
| --- | --- |
| Plugin | `backend-go/plugins/system/bmc/bmc.go` |
| Registered as | `system/bmc` (`plugin.KindSystem`) |
| Tests | `backend-go/plugins/system/bmc/bmc_test.go`, `backend-go/plugins/system/bmc/redfish_test.go`, `backend-go/plugins/system/bmc/bmc_actions_test.go` |

The plugin is blank-imported in `backend-go/plugins/all/all.go`.

---

## 1. What it reads

One `Read` runs a single batched shell invocation with fixed sentinel
separators, then parses each section independently:

| Section | Command | Fields |
| --- | --- | --- |
| Chassis power | `ipmitool power status` | `on`, `off` or `unknown`, with the raw line |
| Controller identity | `ipmitool mc info` | firmware revision, manufacturer (name or ID), product (name or ID), IPMI version, device ID/revision |
| Sensors | `ipmitool sensor list` | name, reading, unit, status; numeric readings also expose a `value` |
| FRU summary | `ipmitool fru print` | chassis type, product manufacturer/name/part number/serial, board manufacturer/product/serial |

The payload is a JSON-serializable `ReadPayload`:

```json
{
  "tool": "ipmitool",
  "power": { "state": "on", "raw": "Chassis Power is on" },
  "controller": {
    "firmwareRevision": "4.10",
    "manufacturer": "Super Micro Computer Inc.",
    "product": "X12 AST2600 BMC",
    "ipmiVersion": "2.0"
  },
  "sensors": [
    { "name": "CPU Temp", "reading": "38.000", "unit": "degrees C", "status": "ok", "available": true, "value": 38 },
    { "name": "FAN1", "reading": "na", "status": "na", "available": false }
  ],
  "fru": { "productName": "SYS-1029P-WTR", "productSerial": "S123456" },
  "collectedAt": "2026-12-19T12:00:00Z",
  "readOnly": true
}
```

`na` and `disabled` sensor rows are kept with `available: false`; malformed
rows are skipped. A section that fails is listed in `warnings` with its real
error text. If no section yields data at all, `Read` returns an error instead of
an empty "healthy" payload.

---

## 2. Prerequisites

- A Linux host that can reach the BMC (local `/dev/ipmi*`, or an in-band
  interface such as `ipmi_si`).
- `ipmitool` on the host (`apt install ipmitool`, `dnf install ipmitool`).
- Permission to read the IPMI device (usually root or the `ipmi` group).

`Requirements()` declares `ipmitool` for `apt` and `dnf` and no Ansible Galaxy
collection, because the power action uses the builtin
`ansible.builtin.command` module.

---

## 3. Detection

Without a Redfish override, `Probe`:

1. Returns `OFFLINE` when the runner is nil (it never panics).
2. Runs `command -v ipmitool`; if the tool is missing it reports `UNAVAILABLE`.
3. Runs `ipmitool mc info` with the caller's context (no extra timeout is
   added here). A successful answer reports `ONLINE` with the firmware
   revision and manufacturer summary; an unreachable BMC reports
   `UNAVAILABLE` with the short reason.

When `redfish_url` is configured, `Probe` tries Redfish first and falls back to
this ipmitool probe; if both fail the reason names both. See §6.

Nothing is fabricated: there are no synthetic sensors, temperatures or
firmware strings.

---

## 4. Actions (power control)

Reads stay read-only. The plugin declares exactly one management action through
`newapi.ManagementPlugin`: `power` (**Power Control**), in the `lifecycle`
category, non-idempotent and marked dangerous, invalidating `KindSystem`.

| Option | Type | Required | Enum |
| --- | --- | --- | --- |
| `state` | `select` | yes | `on`, `off`, `soft`, `reset`, `cycle` |

Validation (`ValidateAction`) is strict:

- The action name must be exactly `power`; anything else fails with
  `unsupported bmc action: <name>`.
- Only the `state` key is accepted; any other key fails with
  `unknown option "<key>" for action "power"`.
- `state` must be a Go `string`. A missing, `nil` or non-string value is
  rejected before any enum check, naming the option and Go type.
- `state` must be exactly one of `on`, `off`, `soft`, `reset`, `cycle`
  (case-sensitive, no trimming). The error names the option and the allowed
  values and never echoes the rejected value, so shell syntax such as
  `off; rm -rf /`, `$(id)`, backticks, `--all` or newlines never reach a task.

`Compile` validates first and, for an accepted state, produces exactly one
declarative step:

```yaml
- name: ipmitool power <state>
  ansible.builtin.command:
    argv: [ipmitool, power, <state>]
```

The argv is fixed to `ipmitool power <state>`; no shell is used, no `become`
is set, and no other option is interpolated. The `TaskSpec` is named
`BMC power <state>`. The plugin compiles the task only and executes nothing
itself.

Gating flow: the plugin compiles the `TaskSpec` -> the operator stages it via
`POST /api/queue/task` -> the operator confirms it in the Global Tasks drawer
-> `POST /api/queue/execute` runs it through the mutation queue. Both staging
and execution are recorded in the queue and the API audit log. A failed step
halts the queue per the checkpoint rule. The confirmation prompt reads:
"Change this server's power state? off, reset and cycle interrupt everything
running on it immediately."

The Redfish transport is still read-only (GET only); the `power` action runs
`ipmitool` on the managed host. The BMC page (`BmcView`) exposes staging-only
power buttons (`on`, `soft`, `reset`, `cycle`, `off`) that compile this action
through the daemon and stage the resulting task in Global Tasks (`POST /api/queue/task`);
they never call `/api/queue/execute` directly.

## 5. Reaching the BMC in later increments

The local read path uses the host's IPMI device; the Redfish transport is
covered in §6 and stays read-only. Later increments can add the
`ipmitool -I lanplus` network transport (with vault-resolved credentials)
behind the same plugin ID. Boot-device selection, SEL clearing and user
management remain out of scope.

---

## 6. Redfish transport (read-only)

When a node's plugin overrides configure a Redfish endpoint, `system/bmc` reads
the same inventory over HTTPS (or HTTP) using GET requests only. Without
`redfish_url` nothing changes: the ipmitool path runs exactly as before.

| Override key | Meaning |
| --- | --- |
| `redfish_url` | Base URL, e.g. `https://10.8.10.50`. Empty or unset disables Redfish. |
| `redfish_user` | Username for HTTP basic auth. |
| `redfish_password_env` | Name of the environment variable holding the password (the `password_env` convention). The value is read with `os.Getenv`, never logged and never placed in a URL or argv. |
| `redfish_insecure` | `true` or `1` skips TLS certificate verification. Anything else (the default) verifies the certificate. |

The node modal exposes these four fields in its BMC / Redfish block and writes them onto the node's `pluginOverrides` (accepting only the *name* of the password environment variable, never the password); the table above stays the source of truth for their meaning.

The URL is validated before any request: it must be trimmed, use `http` or
`https`, have a host, and contain no userinfo or fragment. An invalid URL is
reported as "Redfish unavailable" with an honest reason; it is never used to
build a request, and no password is echoed.

Basic auth is sent only when `redfish_user` is set. The password comes from the
environment variable named by `redfish_password_env`; it never appears in the
payload, a warning or an error string. `redfish_insecure` is a deliberate
opt-in for the self-signed certificates BMCs usually ship.

Fallback order:

- `Probe`: Redfish first when configured; if it fails, the ipmitool probe runs.
  If both fail the reason names both (`redfish: ...; ipmitool: ...`).
- `Read`: Redfish first when `/redfish/v1` answers; its sub-read failures stay
  as warnings inside one Redfish payload. If the whole Redfish read fails, the
  ipmitool read runs and, when it succeeds, one `redfish unavailable: ...`
  warning is appended. If both fail the error names both.
- One payload never mixes transports.

The payload shape is unchanged; only `tool` differs:

```json
{
  "tool": "redfish",
  "power": { "state": "on", "raw": "On" },
  "controller": { "firmwareRevision": "01.73.12", "manufacturer": "Supermicro", "product": "AST2600" },
  "sensors": [
    { "name": "CPU Temp", "reading": "38.5", "unit": "degrees C", "status": "Enabled", "available": true, "value": 38.5 }
  ],
  "fru": { "productManufacturer": "Supermicro", "productName": "SYS-1029P-WTR", "productPartNumber": "SKU-1", "productSerial": "S123456" },
  "collectedAt": "2026-12-21T12:00:00Z",
  "readOnly": true
}
```

Redfish reads remain GET-only. Power control does not use Redfish: it uses the
local `ipmitool` path described in §4 "Actions (power control)".

---

## 7. Tests

Offline only, with a fake runner (no host, no BMC, no `ipmitool`):

```bash
cd backend-go && go test -race -count=1 -cover ./plugins/system/bmc/
```

The tests cover the nil runner, missing `ipmitool`, unreachable BMC,
power on/off/unknown parsing, `mc info` parsing with fallbacks, sensor
parsing including `na`/`disabled` and malformed rows, FRU parsing, partial
section warnings and the fully unreadable case. The Redfish tests are offline
too, using `httptest` servers plus the fake runner and an injected `getenv`:
no Redfish request, no real credential and no BMC is needed.

`bmc_actions_test.go` covers the `power` action offline as well: the single
`ManagementActions()` entry, the `Actions()` projection, every accepted state,
the rejected action / option / state values (including shell metacharacters and
wrong Go types), the compiled `ansible.builtin.command` step and fixed
`ipmitool power <state>` argv, the zero `TaskSpec` on errors, the absence of
`ansible.builtin.shell`, and the `newapi.ManagementPlugin` implementation. The
existing read tests in `bmc_test.go` remain unchanged.

---

## 8. Cross-host inventory API (`GET /api/bmc`)

`backend-go/pkg/bmcapi` aggregates every host's cached `bmc` section behind one
read-only endpoint. **No host is probed; this is cached data only** - the
handler reads `hosts-cache.sqlite`, never runs `ipmitool`, opens SSH or mutates
anything, so it answers even when a BMC or its host is offline.

| Piece | Location |
| --- | --- |
| API | `backend-go/pkg/bmcapi/api.go` |
| Endpoint | `GET /api/bmc` (mounted in `backend-go/main.go`) |
| Source data | cached `bmc` host sections written by `system/bmc` |

Response:

```json
{
  "success": true,
  "hosts": [
    {
      "hostId": "node-1",
      "hostname": "server-1",
      "datacenter": "dc-1",
      "power": { "state": "on", "raw": "Chassis Power is on" },
      "controller": { "firmwareRevision": "4.10", "manufacturer": "Super Micro Computer Inc.", "product": "X12 AST2600 BMC" },
      "sensors": [
        { "name": "CPU Temp", "reading": "38.000", "unit": "degrees C", "status": "ok", "available": true, "value": 38 }
      ],
      "fru": { "productName": "SYS-1029P-WTR", "productSerial": "S123456" },
      "warnings": []
    }
  ],
  "totals": { "hosts": 1, "hostsWithSensors": 1, "sensors": 1, "sensorsAvailable": 1, "powerOn": 1, "powerOff": 0, "powerUnknown": 0 },
  "warnings": []
}
```

- `hosts[]`: one entry per host with a cached section: `hostId`, `hostname`
  (name, else short name, else id), `datacenter`, `power` (normalized
  `on|off|unknown` plus the original `raw` line), `controller`, `sensors`
  (sorted by name), optional `fru` and `warnings`.
- `totals`: `hosts`, `hostsWithSensors`, `sensors`, `sensorsAvailable`, and the
  host-counted `powerOn` / `powerOff` / `powerUnknown`.
- `warnings`: every per-host warning flattened in host order as
  `hostname: warning`.

Tolerance rules:

- A host without a cached `bmc` section is skipped silently.
- A malformed section never fails the request: it becomes a per-host warning
  while that host still appears and the other hosts are served normally.
- `sensors` entries that are not objects, have no name or carry a non-numeric
  `value` are skipped individually with one warning; a `null` value is absent.
- A `power` state outside `on|off|unknown` is normalized to `unknown` with a
  warning naming the original value; `controller`/`fru` blocks that are not
  objects are dropped with a warning.
- Envelopes (`{"bmc":{...}}` / `{"data":{...}}`) are unwrapped one level and
  unknown fields are ignored, so older and newer writers keep working.

---

## 9. Frontend view

The **BMC & Out-of-Band** page (`src/components/BmcView.tsx`) renders the
`GET /api/bmc` snapshot under Datacenter Settings → System → BMC & Out-of-Band
(`#/datacenter/settings/system/bmc`). It shows a summary row (hosts, power
on/off/unknown, sensors available/total), top-level warnings and one card per
host with the chassis power badge, controller firmware/manufacturer/product,
a sensors table (name, reading + unit, status; unavailable rows dimmed), FRU
identity when present and the host's own warnings.

Inventory reads remain strictly **read-only over the cached API**: the page
fetches `GET /api/bmc` once, never runs `ipmitool` or opens a host connection
itself, and its `parseBmcResponse` tolerates missing or malformed fields while
keeping totals host-consistent.

Each host card also renders five **staging-only power control buttons**
(`Power on`, `Soft shutdown`, `Hard reset`, `Power cycle`, `Power off`),
visually distinguishing interruptive actions (`off`, `reset`, `cycle`). The
view fetches `/api/nodes` alongside `/api/bmc` so each host card can resolve
its node record by exact trimmed `hostId`; when a host's node record is absent
(or `/api/nodes` fails), the inventory still renders and the five buttons stay
disabled with a tooltip hint. Clicking an enabled button compiles `system/bmc`
`power` with `{ state }` via the daemon (`compileDaemonPluginMutation`) and
stages the task in the Ansible mutation queue (`POST /api/queue/task`). The
view **never** calls `/api/queue/execute` or any direct execution endpoint —
execution always requires operator confirmation in the Global Tasks drawer.



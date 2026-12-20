# BMC / out-of-band inventory (`system/bmc`)

`system/bmc` is a read-only Go plugin that inventories the baseboard
management controller (BMC) of a physical server through `ipmitool` running on
the managed Linux host.

| Piece | Location |
| --- | --- |
| Plugin | `backend-go/plugins/system/bmc/bmc.go` |
| Registered as | `system/bmc` (`plugin.KindSystem`) |
| Tests | `backend-go/plugins/system/bmc/bmc_test.go` |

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
collection, because this increment compiles no Ansible task.

---

## 3. Detection

`Probe`:

1. Returns `OFFLINE` when the runner is nil (it never panics).
2. Runs `command -v ipmitool`; if the tool is missing it reports `UNAVAILABLE`.
3. Runs `ipmitool mc info` with the caller's context (no extra timeout is
   added here). A successful answer reports `ONLINE` with the firmware
   revision and manufacturer summary; an unreachable BMC reports
   `UNAVAILABLE` with the short reason.

Nothing is fabricated: there are no synthetic sensors, temperatures or
firmware strings.

---

## 4. Read-only scope

This increment declares **no actions and no Ansible task modules**. Chassis
power control (`ipmitool power on/off/cycle`), boot-device selection, SEL
clearing and user management are deliberately out of scope. The plugin only
implements `plugin.Plugin` and `plugin.Reader`.

## 5. Reaching the BMC in later increments

The current read path uses the host's local IPMI device. Later increments can
add a connection-level BMC transport (for example `ipmitool -I lanplus -H
<bmc> -U <user>` with vault-resolved credentials, or Redfish over HTTPS) behind
the same plugin ID, plus the corresponding mutation actions once a write
design with audit and confirmation is agreed. Those transports and actions are
not part of this PR.

---

## 6. Tests

Offline only, with a fake runner (no host, no BMC, no `ipmitool`):

```bash
cd backend-go && go test -race -count=1 -cover ./plugins/system/bmc/
```

The tests cover the nil runner, missing `ipmitool`, unreachable BMC,
power on/off/unknown parsing, `mc info` parsing with fallbacks, sensor
parsing including `na`/`disabled` and malformed rows, FRU parsing, partial
section warnings and the fully unreadable case.

---

## 7. Cross-host inventory API (`GET /api/bmc`)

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

## 8. Frontend view

The **BMC & Out-of-Band** page (`src/components/BmcView.tsx`) renders the
`GET /api/bmc` snapshot under Datacenter Settings → System → BMC & Out-of-Band
(`#/datacenter/settings/system/bmc`). It shows a summary row (hosts, power
on/off/unknown, sensors available/total), top-level warnings and one card per
host with the chassis power badge, controller firmware/manufacturer/product,
a sensors table (name, reading + unit, status; unavailable rows dimmed), FRU
identity when present and the host's own warnings.

The page is strictly **read-only over the cached API**: it fetches once, has no
mutating controls and never runs `ipmitool` or opens a host connection itself.
Its `parseBmcResponse` tolerates missing or malformed fields (it never throws),
and the totals are made host-consistent even when the daemon omits them.



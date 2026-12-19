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

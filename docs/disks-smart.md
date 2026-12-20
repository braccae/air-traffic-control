# Disks & SMART

`disk/smart` collects the block devices and drive health of a node. The same
payload is served by the Go daemon plugin (`backend-go/plugins/disk/smart`) and
by the legacy `GET /api/nodes/:id/disks` route port
(`backend-go/pkg/readonlyapi/disks.go`).

## Health values

Every top-level disk carries a `smartStatus` string. There are exactly three
honest values:

| Value     | Meaning                                                                 |
| --------- | ----------------------------------------------------------------------- |
| `PASSED`  | `smartctl -H` explicitly reported the drive as healthy.                  |
| `FAILED`  | `smartctl -H` explicitly reported the drive as failing.                   |
| `UNKNOWN` | No trustworthy verdict: no smartctl, unparsable output, error or timeout. |

When `smartctl` is not installed the status stays at the historical
`Kernel sysfs: Live` marker and a `smartWarning` explains that health comes from
the kernel only. The Disks & SMART view renders a missing status as `Unknown`
and never defaults to `PASSED`.

## What is queried, and when

1. `lsblk -J -b` lists the block devices.
2. `smartctl --scan` decides whether SMART is available at all.
3. Only when SMART is available, each top-level device with `type == "disk"`
   gets one `smartctl -H /dev/<name>` call (`rom` and `loop` devices are
   skipped). The command is a fixed argv built from an allowlisted name, never
   a shell string.
4. The human-readable output is parsed case-insensitively:
   - `SMART overall-health self-assessment test result: PASSED` -> `PASSED`
   - `SMART overall-health self-assessment test result: FAILED` -> `FAILED`
   - `SMART Health Status: OK` (NVMe/SCSI) -> `PASSED`
   - `SMART Health Status: FAILED!` (NVMe/SCSI) -> `FAILED`

Any other output, a non-zero exit code, or a timeout is `UNKNOWN` for that
device only; it never fails the whole disks section.

## Guardrails

- **Allowlist:** a device name must match `^[a-z0-9]+$` before it is used. A
  name like `sda;rm` is never executed and keeps `UNKNOWN`.
- **Timeout:** each `-H` call has its own 5 second context. A slow or hung
  drive cannot stall the section.
- **Cap:** at most 32 devices are queried per pass. Devices past the cap are
  `UNKNOWN` and one warning line is added to `smartWarning`.
- **Read-only:** only `smartctl -H` (health read) runs. No self-tests, no
  writes, and no probing beyond the allowlisted devices.

## Payload

The disks section is additive; existing fields keep their shape:

```json
{
  "disks": [
    { "name": "sda", "type": "disk", "smartStatus": "PASSED" },
    { "name": "sdb", "type": "disk", "smartStatus": "UNKNOWN" }
  ],
  "smartAvailable": true,
  "smartHealth": { "passed": 1, "failed": 0, "unknown": 1 }
}
```

`smartHealth` counts top-level disk devices by verdict. Without smartctl every
disk counts as `unknown`, because no SMART verdict exists.

## Failing drives are only ever reported from real output

`FAILED` is only shown when smartctl actually reports it. There is no heuristic
downgrade: a drive that cannot be queried is `UNKNOWN`, not `FAILED`, and a
drive that answers `PASSED` is not silently overridden.

## Follow-up

A SMART-failing alert rule (for example, alert when `smartHealth.failed > 0`)
is a follow-up. The alerting engine can now consume this payload, but no SMART
rule ships with this change.

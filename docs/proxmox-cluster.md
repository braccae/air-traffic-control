# Proxmox Cluster Overview (increment 1)

Read-only cluster-level picture for the `vm/proxmox` plugin. The existing
Proxmox view is scoped to one PVE node; this increment adds an additive
`cluster` object to the same plugin read so the operator can see quorum,
per-node health, HA resource state and recent migrations without opening the
Proxmox web UI.

This is visibility only. There are no HA actions, no migrations and no
failover.

## Data sources

| Source | PVE endpoint | Used for |
| ------ | ------------ | -------- |
| Cluster status | `GET /cluster/status` | quorum (`quorate` on the `cluster` row), member online state |
| Node status | `GET /nodes/{node}/status` | CPU usage/cores, memory used/total, load average, uptime, PVE version |
| HA configuration | `GET /cluster/ha/resources` | HA resource `sid`, type, requested node, configured state |
| HA runtime | `GET /cluster/ha/status/current` | active node, runtime state, status text, per-node HA state |
| Task history | `GET /cluster/tasks` | recent migration tasks (`qmigrate`, `vzmigrate`) |

All calls are plain `GET`s through the existing Proxmox REST client
(`backend-go/plugins/vm/proxmox/client.go`) with token or password auth, the
bounded HTTP client timeout and the read `context.Context`.

## Caps

The overview is deliberately bounded so one read cannot balloon:

- per-node status calls: **8 nodes** (sorted by name, first 8);
- cluster tasks: **50**;
- HA resources and HA status rows: **500** each.

## Payload

`cluster` is added next to the existing fields (`endpoint`, `version`,
`release`, `node`, `nodes`, `vms`, `containers`, `summary`, `errors`) and does
not replace any of them:

```json
"cluster": {
  "quorate": true,
  "quorumKnown": true,
  "nodes": [
    { "name": "pve1", "online": true, "haState": "online", "cpuUsage": 0.25,
      "cpuCores": 8, "memUsed": 4294967296, "memTotal": 17179869184,
      "loadAvg": [1.5, 1.0, 0.5], "uptime": 90061,
      "pveVersion": "pve-manager/8.2.4", "level": "ok" }
  ],
  "haResources": [
    { "id": "vm:100", "type": "vm", "state": "started", "activeNode": "pve1",
      "requestedNode": "pve1", "statusText": "started", "error": false }
  ],
  "migrations": [
    { "taskId": "UPID:pve1:...", "type": "qmigrate", "sourceNode": "pve1",
      "targetNode": "pve2", "vmid": 100, "vmName": "web01",
      "user": "root@pam", "startTime": 1700000000, "endTime": 1700000100,
      "running": false, "failed": false, "ok": true, "status": "OK" }
  ],
  "warnings": []
}
```

`quorumKnown` is false when `/cluster/status` has no usable `quorate` field;
the UI then shows *Quorum unknown* instead of claiming quorum was lost.

## What the states mean

- **Node `level`**: `offline` when PVE reports the member offline,
  `error` when its HA state is a failure state, `warning` when memory or CPU is
  at/above 90% or load exceeds the core count, otherwise `ok`.
- **HA state**: PVE CRM states such as `started`, `stopped`, `disabled`,
  `ignored`, `queued`, `migrate`, `recovery`, `error` and `fence`.
  `error`/`fence`/`failed` mark the resource as errored; in-flight states are
  warnings; administrative states are neutral.
- **Active vs requested node**: `requestedNode` is the HA configuration
  preference; `activeNode` is where the resource actually runs right now.
- **Migration**: `running` while the task has no end time, `ok` when it
  finished with status `OK`, `failed` when it finished with any other status.
  Newest first, with the task UPID as a stable tiebreak. The migration target
  is shown only when PVE reports it.

## Read-only security model

- Only `GET` endpoints are called. There are no `POST`/`PUT`/`DELETE` calls to
  HA, migration or lifecycle endpoints in this increment.
- Credentials keep the existing handling: token/password values are only sent
  in request headers and never appear in returned data.
- HA endpoints may legitimately fail when HA is disabled (`404`) or the token
  lacks permission (`403`). Those failures, and task-history failures, are
  recorded in the existing `errors` list as warnings and the read still
  returns partial data.
- Primary failures (unreachable host, bad credentials) still fail the read
  loudly; nothing is fabricated.

## What increment 1 does not do

- No HA actions: no migrate, failover, resource enable/disable, fencing or
  configuration changes.
- No manual guest migration or backup job management.
- No cross-host aggregation API: the section is part of each node's existing
  plugin read.
- No confirmation/audit flow for mutations; that is a product decision for a
  later increment.

## Follow-ups

- HA actions (migrate, failover, resource configuration) with confirmation
  and audit.
- Cross-host aggregation endpoint for a datacenter-wide view.
- Proxmox backup job management.
- Migration target enrichment from task logs when PVE exposes it.

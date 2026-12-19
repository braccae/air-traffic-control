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

## Aggregation API (`GET /api/proxmox`, increment 2)

`backend-go/pkg/proxmoxapi` exposes a read-only, cross-host view of every
Proxmox cluster ATC already watches. It is mounted next to the other read-only
APIs in `backend-go/main.go`.

### Source: cached state only

The API reads only `host_section_cache` section `proxmox` (the payload
described above, written by the `vm/proxmox` plugin) through
`hostcache.GetAllHosts` and `hostcache.GetHostSection`. It never contacts a PVE
endpoint, opens SSH, runs a command or changes a host or cluster. A host with
no cached section is skipped silently. Sections are decoded into local tolerant
structs (the plugin package is not imported), accepting the plain cached
object, a `{"data":{...}}` envelope and a `{"success":true,"data":{...}}`
envelope; unknown fields are ignored and absent numeric fields are zero. A
malformed or partial section becomes a per-host warning, never a 500 for the
whole response.

### Merge rule: one entry per `endpoint`

Several ATC hosts can watch the same PVE cluster, so contributions are merged
by `endpoint` (trailing slash trimmed):

- `hostIds` / `hostnames`: union, sorted and deduplicated.
- `nodes`: by node name. The richer row wins (more non-zero fields, then
  online state, then the most recently updated section) and the other row only
  fills fields the winner lacks; a member is online when any host reports it
  online.
- `guests`: by `type+vmid`, so the same VM or container is counted once.
- HA resources: by `id`; migrations: by `taskId`. The newest section wins for
  conflicting values, the older one fills empty fields, and an HA error
  reported by either section is kept.
- `quorate` / `quorumKnown`: from the most recently updated section that
  actually knows quorum. This was chosen over "true wins" so a stale
  `quorate: true` cannot hide a real quorum loss reported by a newer read.

Every merged host warning is prefixed with the reporting hostname.

### Response

```json
{
  "success": true,
  "generatedAt": "2026-12-19T10:00:00Z",
  "readOnly": true,
  "summary": { "clusters": 1, "hosts": 2, "nodes": 3, "nodesOnline": 2,
               "guests": 12, "guestsRunning": 9, "haResources": 4,
               "migrations": 2, "warnings": 0 },
  "clusters": [
    { "endpoint": "https://pve.example:8006", "version": "8.2.4", "release": "8.2",
      "hostIds": ["node-a", "node-b"], "hostnames": ["pve1-atc", "pve2-atc"],
      "quorate": true, "quorumKnown": true,
      "nodes": [ { "name": "pve1", "online": true, "level": "ok",
                   "haState": "online", "cpuCores": 8, "memUsed": 1024,
                   "memTotal": 2048, "pveVersion": "pve-manager/8.2.4" } ],
      "guests": { "vms": 10, "containers": 2, "running": 9 },
      "haResources": [ { "id": "vm:100", "type": "vm", "state": "started",
                         "activeNode": "pve1", "statusText": "started",
                         "error": false } ],
      "migrations": [ { "taskId": "UPID:pve1:...", "type": "qmigrate",
                        "vmid": 100, "vmName": "web01", "sourceNode": "pve1",
                        "targetNode": "pve2", "running": false,
                        "failed": false, "ok": true } ],
      "warnings": [] }
  ],
  "warnings": []
}
```

`summary.warnings` equals the number of entries in the top-level `warnings`
list. Lists are always `[]` rather than `null`.

### Caps and determinism

The response is bounded: 64 contributing hosts, 8 clusters, 64 nodes per
cluster, 1000 HA resources and 500 migrations. When a cap is hit the omitted
count is reported as a warning. Clusters are sorted by endpoint, nodes by name,
HA resources by id, and migrations newest first with the task id as tiebreak,
so repeated requests over the same cache return identical JSON (only
`generatedAt` moves). Only `GET` is served; any other method returns `405`, and
a store error returns `500` with a JSON error body.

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
- No cross-host aggregation API in increment 1: the section is part of each
  node's existing plugin read. Increment 2 adds the read-only
  `GET /api/proxmox` aggregation described above.
- No confirmation/audit flow for mutations; that is a product decision for a
  later increment.

## Follow-ups

- HA actions (migrate, failover, resource configuration) with confirmation
  and audit.
- Proxmox backup job management.
- Migration target enrichment from task logs when PVE exposes it.

## UI: cross-host cluster overview (increment 3)

`src/components/ProxmoxClustersView.tsx` is the read-only frontend for
`GET /api/proxmox`. It is reachable from **Datacenter Settings → System & Clock
→ Proxmox Clusters** (`#/datacenter/settings/system/proxmox`).

- Fetch: one `safeFetchJson('/api/proxmox', { timeoutMs: 15000 })` on mount
  with a cancelled flag in the effect cleanup, plus a **Refresh** button and a
  **Retry** action in the error state. Loading, error and empty states are
  explicit.
- Summary cards: clusters, hosts, nodes online/total, guests running/total, HA
  resources, migrations and warnings, all from `summary` (recomputed from the
  clusters when an older daemon omits it).
- One card per cluster: endpoint as title, version/release, host chips from
  `hostnames`, and a quorum badge that only claims **Quorate** or **Quorum
  lost** when `quorumKnown` is true and otherwise shows **Quorum unknown**.
- Nodes table: name, online dot, level badge (`ok` / `warning` / `error` /
  `offline`, unknown text shown as-is), HA state, CPU cores, memory used/total
  with a clamped bar, and the PVE version.
- HA resources: id, type, state, active node and an error badge; past 8 rows
  the list collapses behind a *Show all* toggle.
- Migrations: running/failed/ok badge, type, vmid/vmName and
  `source -> target`, kept in API order (newest first).
- Warnings: one collapsible block per cluster plus a global block.
- One free-text filter narrows clusters by endpoint, node name or HA resource
  id.

The parser (`parseProxmoxResponse`) accepts both the `{ success: true, ... }`
envelope and a bare payload, treats every non-identifying field as optional,
defaults lists to `[]`, clamps numbers to finite non-negative values and never
throws on malformed input. The view is read-only: it renders no actions and
keeps no optimistic state, and it touches no browser API while rendering (all
DOM access stays in the fetch effect), so it renders under `react-dom/server`
in the test suite.

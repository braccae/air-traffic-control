# OS Update Orchestration

ATC's OS update orchestration turns the cached per-host package state into one
cross-host plan: what to drain, update, reboot and verify. This document covers
**increment 1**, which is deliberately read-only: it produces a plan and never
executes a command, stages an Ansible task, reboots a host or changes any state.

## Where the data comes from

`GET /api/updates/plan` reads only the local `data/hosts-cache.sqlite` store:

| Input | Source | Used for |
|---|---|---|
| Host inventory | `hostcache.Store.GetAllHosts` | host ID and display name |
| Package payload | `hostcache.Store.GetHostSection(hostID, "packages")`, falling back to the legacy `"package"` section | manager, pending updates, immutable flag, reboot-required |
| Container cache | `hostcache.Store.GetHostContainers` | running workloads that need a drain |

Workload counts are conservative: every cached container or pod entry counts,
so a host is drained rather than missed when a status field is absent.

The package payload is written by the package check path
(`POST /api/nodes/:id/packages/check`) and the TypeScript coordinator. Its
shared shape is:

```json
{
  "manager": "apt",
  "isImmutable": false,
  "updates": [
    { "name": "curl", "currentVersion": "8.5.0", "newVersion": "8.9.1", "security": true }
  ],
  "updatesCount": 1,
  "rebootRequired": false
}
```

Immutable managers add their own fields: `bootc` reports staged/booted image
references, and `rpm-ostree` reports `pendingDeployment`, `stagedOrigin` and
`stagedVersion`. A pending `rpm-ostree` deployment is normalized into one update
with reboot-required set.

Decoding is defensive per host. A missing section, malformed JSON, a wrong
`updates` type or a payload with no recognizable field becomes a **per-host
blocker** ("no cached package data for this host"), never a 500 for the whole
plan. Missing or unknown manager names become warnings. Field-by-field decoding
means older or partial payloads still contribute what they do have.

Every request bounds its cache reads with a `context.Context` timeout
(`DefaultTimeout`, 10s). Only an unreadable host inventory or an expired read
deadline fails the request, with a JSON 500.

## The plan

```json
{
  "hosts": [
    {
      "hostId": "node-1",
      "hostname": "alpha",
      "manager": "apt",
      "risk": "high",
      "steps": [
        { "kind": "drain", "title": "Drain running workloads", "detail": "Stop or migrate 3 running workloads before touching this host." },
        { "kind": "update", "title": "Apply 2 package updates", "detail": "Apply pending updates with apt: 2 packages (1 security)." },
        { "kind": "reboot", "title": "Reboot the host", "detail": "Reboot to finish kernel or system updates, then confirm the host is back online." },
        { "kind": "verify", "title": "Verify updates applied", "detail": "Expect 0 pending updates, reboot-required cleared and the host reachable." }
      ],
      "blockers": [],
      "warnings": []
    }
  ],
  "totals": {
    "hosts": 1,
    "updates": 2,
    "securityUpdates": 1,
    "reboots": 1,
    "drains": 1,
    "blockedHosts": 0,
    "highRiskHosts": 1,
    "mediumRiskHosts": 0,
    "lowRiskHosts": 0
  },
  "overallRisk": "high",
  "generatedAt": "2026-01-02T03:04:05Z"
}
```

`GET /api/updates/plan?drain=false` turns off drain steps for that request;
draining is enabled by default. An empty inventory returns HTTP 200 with
`"hosts": []`, zero totals and `"overallRisk": "low"`.

## Planner rules

`BuildHostPlan` is a pure function; the same state always produces the same
plan.

| Condition | Result |
|---|---|
| No cached data (`HasData == false`) | One blocker, no steps, risk `low` |
| No pending updates and no reboot required | A single `verify` step: the host is already current |
| Pending updates | `update` step |
| Manager is immutable (`bootc`, `rpm-ostree`) or reboot required | `reboot` step |
| Anything happened or is still needed | `verify` step describing post-conditions: 0 pending updates, reboot-required cleared, host reachable |
| Running workloads > 0 and draining enabled | `drain` step before the disruptive steps |
| Unknown manager | Warning only; generic update steps are still planned |

Updates are trimmed, empty entries dropped and sorted by name and version, so
host order and step order are stable. `BuildPlan` orders hosts by risk
(descending), then hostname, then host ID, and aggregates fixed totals. There
are no maps in the output, so equal input marshals to byte-identical JSON.

## Risk rules

- `high`: a security update, or any plan that needs a reboot (kernel update,
  reboot-required flag, or an immutable image deployment).
- `medium`: pending updates without security or reboot.
- `low`: nothing pending, or no usable data (the blocker carries the problem).

`overallRisk` is the highest host risk.

## Explicitly not in increment 1

- Any execution: no drain, update, reboot or verify command is run, and the
  endpoint creates no tasks.
- Ansible task compilation for update workflows.
- A frontend updates page.
- Approval gates before a plan can be executed.

Those are follow-up increments; this one only plans.

## The OS Updates page

The plan is rendered in the frontend at **Datacenter → System & Clock → OS
Updates** (`#/datacenter/settings/system/os-updates`). The page is read-only:
it calls `GET /api/updates/plan` and shows a fleet summary (hosts in the plan,
total ordered steps, pending and security updates, reboots, drains, blocked
hosts and the count of hosts per risk level), then one card per host with its
manager, risk badge, blockers, warnings and the planner's ordered steps (drain,
update, reboot, verify). Hosts are rendered in the daemon's deterministic order,
and a host with no steps shows an explicit "no changes needed" line.

The page is defensive: every payload field is optional and malformed entries
fall back to defaults (or are dropped) instead of blanking the page, an unknown
risk value renders as the default `low` badge, and a non-JSON body becomes the
empty state. Refreshing re-runs the request with a generation guard, so a late
response cannot overwrite a newer one. Executing the plan, the queued workflow
and approval gates are later increments - this page only displays the plan.

## Approval panel

Below the plan the page shows the operator approval panel
(`src/components/OsUpdatesQueuePanel.tsx`). It lists the plan's hosts, lets the
operator check up to 10 unblocked ones, requires the exact phrase
`queue os updates`, and stages the approved host list through
`POST /api/updates/queue`. Blocked hosts are listed disabled with their first
blocker. The panel also shows the staged OS update queue from
`GET /api/updates/queue` (running badge, per-status counts, short task id, host,
status, created time and error) with a refresh action.

Staging only writes Ansible queue tasks: nothing runs until the queue is
executed, which stays the separate, explicit human action in the global task
console. The daemon's error message is shown verbatim on refusal, and when a
partial staging failure returns already-queued ids, their count is appended so
the operator can see the partial state. The panel never calls
`/api/queue/execute`.


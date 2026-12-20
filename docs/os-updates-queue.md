# OS Update Approval Queue

`POST /api/updates/queue` is the approval gate between the read-only OS update
plan and the shared Ansible mutation queue. An operator reviews the plan (or
the exported playbook), then approves an **explicit host list** with an exact
confirmation phrase. The endpoint compiles one staged queue task per approved
host and stores it in `ansible_queue_tasks`; it executes nothing.

`GET /api/updates/queue` lists the OS update tasks currently staged or running
in that queue.

## The approval contract

A request body is:

```json
{
  "confirm": "queue os updates",
  "hosts": ["alpha", "bravo"]
}
```

- **Exact confirmation.** `confirm` must equal `queue os updates`
  (`QueueConfirmPhrase`) byte for byte. There is no trimming, no case folding
  and no default: anything else is refused with `ErrApprovalRequired`.
- **Explicit host list.** `hosts` names must match `HostPlan.hostname` exactly.
  There is deliberately no "all hosts", glob, group or tag form. Duplicates
  collapse to one host.
- **Host cap.** One approval stages at most `DefaultMaxHosts` (10) distinct
  hosts. A larger request is refused.
- **Fail closed.** Every host is validated before any task is compiled. One bad
  host refuses the whole request and nothing is returned.

| Refusal | Sentinel | Cause |
|---|---|---|
| Missing or wrong phrase | `ErrApprovalRequired` | `confirm != "queue os updates"` |
| No host selected | `ErrNoHosts` | `hosts` empty or only duplicates of nothing |
| Over the cap | `ErrTooManyHosts` | more than `QueueOptions.MaxHosts` distinct hosts |
| Unknown host | `ErrUnknownHost` | a name is not a `HostPlan.Hostname` |
| Blocked host | `ErrBlockedHost` | the host has plan blockers (for example no cached package data) |
| Unsafe hostname | `ErrUnsafeHostname` | the name fails `^[A-Za-z0-9][A-Za-z0-9._-]*$` |

Every error wraps its sentinel with `%w`, so callers can use `errors.Is`. An
unsafe name is refused, never sanitized into a different host.

The HTTP endpoint maps those sentinels to stable operator messages and never
echoes raw host payloads back.

## Endpoints

### `POST /api/updates/queue`

Builds the current plan from the same cached host data as
`GET /api/updates/plan` (the `drain` query parameter is honored), validates the
approval, then enqueues the compiled tasks **in plan order**.

```bash
curl -fsS -X POST http://<atc-host>:<port>/api/updates/queue \
  -H 'Content-Type: application/json' \
  -d '{"confirm":"queue os updates","hosts":["alpha","bravo"]}'
```

```json
{
  "success": true,
  "queued": ["b3f1c2d4-1a2b-4c5d-8e9f-0123456789ab", "c4e2d3f5-2b3c-4d6e-9f00-123456789abc"],
  "hosts": ["bravo", "alpha"]
}
```

`queued` holds the store-assigned task IDs; `hosts` is in plan order (risk
first), not request order. Responses:

| Status | Meaning |
|---|---|
| 200 | tasks staged |
| 400 | malformed JSON, body over 64 KiB, or an approval refusal |
| 500 | the host inventory could not be read, or the store failed mid-way |
| 503 | no queue store is wired |

A mid-way store failure is not rolled back: the 500 body carries the IDs and
hosts already queued so the operator can see the partial state.

### `GET /api/updates/queue`

Filters the queue snapshot to `category == "os-update"` and trims each task to
`id`, `title`, `targetNodeName`, `status`, `createdAt`, `executedAt` and
`error`.

```json
{
  "success": true,
  "tasks": [
    {
      "id": "b3f1c2d4-1a2b-4c5d-8e9f-0123456789ab",
      "title": "OS update: alpha",
      "targetNodeName": "alpha",
      "status": "staged",
      "createdAt": 1767225600000,
      "executedAt": 0,
      "error": ""
    }
  ],
  "isRunning": false
}
```

Other methods answer `405` with `Allow: GET, POST`.

## What a queued task contains

Each approved host becomes one `ansqueue.Task`:

| Field | Value |
|---|---|
| `title` | `OS update: <hostname>` |
| `category` | `os-update` |
| `targetNodeId` | `HostPlan.hostId` |
| `targetNodeName`, `targetHostRoute` | the validated hostname |
| `primaryModule` | the first compiled step's module |
| `status` | `staged` |
| `become` | the same rule the playbook uses (true when update, reboot or verify tasks exist) |
| `id`, `createdAt` | left empty: the queue store assigns them |

`steps` is the same mapping the playbook export uses, produced by shared
helpers so the two formats cannot drift:

- **drain** stays a manual `ansible.builtin.debug` reminder: ATC never stops
  workloads. It is queued only when draining is enabled.
- **update** selects a fixed row per normalized manager: native package modules
  for `apt`/`dnf`/`yum`, or a constant argv for `apk`, `bootc` and
  `rpm-ostree`/`ostree`.
- **reboot** is `ansible.builtin.reboot` with fixed timeouts, and only when the
  plan planned a reboot.
- **verify** keeps the read-only check and its assertion.

No cached string (package name, version, manager spelling) enters a command,
module or parameter. Tasks carry no `secretsMasked` and no `extra` fields.

## Deliberately not done

- **No execution.** Nothing runs here, and `/api/queue/execute` is untouched:
  running the queue remains a separate, explicit human action.
- **No drain automation.** Draining is a reminder; ATC does not stop workloads.
- **No auto-approve.** The exact phrase and host list are always required, and
  there is no "approve everything" shortcut.
- **No per-user audit** beyond the daemon owner recorded by the auth layer: the
  queue row stores no separate approver identity.

## Safety rules

- Fixed argv and module tables only; cached host strings are data, never code.
- Inventory names must pass the same allowlist the playbook uses before they
  become a queue target.
- Validation is all-or-nothing, and errors are stable and non-echoing.
- The queue store is used through its exported API; this package never executes
  or mutates a queued task.

## Verify step metadata (`register` / `changed_when` / `failed_when`)

Queued verify commands carry the same three Ansible task keywords the playbook
export has always emitted: `register: atc_verify`, `changed_when: false` and
`failed_when: false`. The command is read-only, its drift never fails the task,
and the follow-up assertion (or debug message) reads `atc_verify` instead.
`ansqueue.Step` now models them as optional `register`, `changedWhen` and
`failedWhen` fields, and both the Go and TS playbook compilers render them in a
fixed order (register, changed_when, failed_when, then the module): a bool stays
a bare YAML scalar and an expression is one JSON-quoted scalar. An old
`task_json` without the fields decodes to the old behavior, and approval still
only stages tasks: nothing executes without `/api/queue/execute`.

## Follow-ups

- A frontend approval panel that stages a reviewed plan.
- Drain automation (or a per-runtime drain plugin) so draining is not manual.
- An execution audit trail tying each queue run to its approver and result.

# Queue execution history

`GET /api/queue/history` serves the durable audit trail of every Ansible task
the mutation queue actually executed. The runner writes it itself
(`ansqueue.Store.RecordExecution`), so queue, `ansibleapi` and
`nodeapi`/scheduler callers are all covered, and the record survives removing
or re-staging the task.

## Storage

The `ansible_queue_history` table lives in `data/hosts-cache.sqlite` and is
owned by `pkg/ansqueue`: `ansqueue.initialize` applies its DDL on every boot
(both `Open` and `New`), and it is deliberately not part of hostcache's schema.

| column | meaning |
| --- | --- |
| `id` | autoincrement row id |
| `task_id`, `title` | the queued task identity |
| `target_node`, `target_host` | node name (falling back to the route) and the route |
| `category` | task category |
| `actor`, `actor_role` | authenticated principal, empty when auth is not configured |
| `success`, `changed`, `failed` | outcome flags |
| `error` | redacted error text |
| `duration_ms` | playbook duration |
| `started_at`, `finished_at` | unix milliseconds |

The index `idx_ansible_queue_history_finished` serves the newest-first reads.

## Retention

Every insert prunes the table to the newest `MaxExecutionHistory` (1000) rows.
A history write is best effort: an insert or prune error never changes the
outcome of the task that already ran and is never logged at error level.

## API

`GET /api/queue/history?limit=N`

- `limit` absent: 50; above 500: clamped to 500; non-integer or below 1: 400.
- Success: `200 {"success":true,"entries":[...]}` newest first, `entries`
  always an array.
- Store failure: `500 {"success":false,"error":"..."}`.
- Any other method: `405 {"success":false,"error":"Method not allowed"}`.

Each entry uses camelCase JSON (`taskId`, `targetNode`, `actorRole`,
`durationMs`, `startedAt`, `finishedAt`, ...). `actorRole` and `error` are
omitted when empty.

`GET /api/queue/history/export?limit=N` downloads the same history as a CSV
attachment (same `limit` rules and newest-first order). The Queue History panel
header has an **Export CSV** control that requests the currently selected
limit.

## Attribution

`handleExecute` reads `auth.PrincipalFromContext` and copies the username and
role into `Options.Actor`/`Options.ActorRole` before running the task. Without
a principal (auth not configured) both stay empty. This is the only place
`pkg/ansqueue` imports `pkg/auth`; the dependency stays one-way.

## UI

The console drawer has a read-only **Queue History** tab next to Vault Audit
(`src/components/QueueHistoryPanel.tsx`):

- `QueueHistoryTab` loads `GET /api/queue/history` on mount and when the limit
  changes, and polls every 5 seconds by default (`pollIntervalMs=0` disables
  polling). A generation counter drops late responses after unmount or a limit
  change.
- The limit selector offers 25/50/100/250/500 entries (default 50), already
  inside the daemon's accepted range.
- Outcome chips (All, Succeeded, Changed, Failed) and a free-text filter narrow
  the rows locally. A row shows the finished time, outcome badge, title, target
  host (falling back to the target node), category, actor and role (`system`
  when the actor is empty), duration and the redacted error text.
- The tab never executes, re-runs, deletes or approves anything; it only reads
  the durable audit trail.


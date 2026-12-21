# Maintenance windows and drain mode

A maintenance window marks one host as planned-under-maintenance for a bounded
period. While a window covers a host, the host is **drained**: later increments
skip it in the orchestration loop, suppress its alerts, hold its queued Ansible
mutations and show it as drained in the UI. Persisted windows, the HTTP API,
alert suppression and the Ansible queue hold are documented here; the operator
UI is described in [In the UI](#in-the-ui) and the orchestration-loop skip comes
later. Nothing probes a host, opens SSH, runs a command or mutates host state.

The pure helper `maintenance.Active(windows, hostID, at)` is the single drain
predicate every consumer shares: it is true when any window targets the host,
has already started (`StartsAt <= at`) and has not ended (`EndsAt > at`).
`maintenance.ActiveHosts(windows, at)` returns the distinct drained host IDs
sorted, and `maintenance.LoadWindows(settings)` is the one stored read used by
both the HTTP API and its consumers: nil settings is an empty list, a store
error is returned unchanged and a malformed stored value decodes to no windows.

## Alert suppression

The alerts snapshot loads the windows once, at one clock instant, and marks
every alert of a drained host `maintained: true`:

- `Alert.Muted()` is true for a silenced, acknowledged **or** maintained alert.
  The notifier delivers only unmuted alerts, so a maintained alert is not
  sent; nothing else in `pkg/alertnotify` changed.
- Maintained alerts stay visible and counted in `totals`, exactly like
  silenced ones.
- `GET /api/alerts` (and the snapshot `Result`) carries `drained`: the sorted
  host IDs under maintenance, always `[]` rather than null.
- A nil maintenance store suppresses nothing and still reports `drained: []`.
  A store load error is logged once and degrades to no windows; it never fails
  the snapshot.

## In the UI

The Alerts view is the operator surface for windows; every value comes from the
daemon and nothing is simulated:

- The active-alerts overview renders a **drained notice** above the list when
  `GET /api/alerts` reports `drained`: the host count and one chip per host ID.
  It never changes the totals or hides an alert - a drained host's alerts stay
  visible and counted, only muted (see above).
- The **Maintenance windows** panel lists the unexpired windows from
  `GET /api/maintenance`: host, local range (`12/21 11:00 -> 12/21 15:00`),
  optional reason and an `Active` / `Scheduled` / `Expired` badge from the same
  start-inclusive, end-exclusive predicate. Delete calls
  `DELETE /api/maintenance/<id>`; the id always comes from the daemon.
- The create form posts a host ID, one of the duration presets (1h, 4h, 1d) and
  an optional reason to `POST /api/maintenance`. It mirrors the daemon's
  validation locally (blank host, reason length, timestamp parsing and order,
  duration range) and still lets the daemon be authoritative: its error text is
  shown verbatim.
- The list reloads on mount and after every successful create or delete. A load
  failure is shown inside the panel as the daemon's message, and a rejected
  mutation keeps the last good list; no window is ever fabricated.

The client module is `src/utils/maintenance.ts` (`MAINTENANCE_ENDPOINT`, the
duration presets, tolerant parsers for `Window` and the `{now, windows}`
envelope, `isWindowActive`, `activeMaintenanceHosts`, `validateWindowInput`,
`formatWindowRange` and the three requests over `safeFetchJson` with an 8s
deadline).

## Ansible queue

The automatic mutation queue holds a staged task whose target host is drained:
`ExecuteNextTask` with no explicit task ID loads the windows once and skips
tasks attributable to a drained host. A held task stays staged, so it is still
counted and listed by `GET /api/queue`; other hosts' tasks keep running, and an
empty result when every task is held looks exactly like an empty queue. An
explicit task execution (`POST /api/queue/execute` with a `taskId`) is the
manual override and runs the named task even while its host is drained. A
maintenance settings read error degrades to no hold, never to a failed queue
run. Multi-host / global tasks (`targetHostRoute: "all"`) are not gated yet.

## Storage

Windows live on the shared settings store (`global_settings`) under the page
`maintenance`, field `windows`, as a JSON array. `pkg/maintenance` defines its
own `Settings` interface (`Load`/`Save`) and does not import `pkg/plugin`; the
daemon passes `*plugin.SettingsStore` in from `main.go` and tests pass a fake.
Reads are tolerant: a malformed or wrongly typed stored value is an empty list
and individual invalid entries are dropped. Each stored ID is re-derived on
read, so a stored typo cannot break deletion or idempotency.

One stored window:

| field | meaning |
| --- | --- |
| `id` | deterministic ID, see below |
| `hostId` | the drained host |
| `startsAt` | RFC3339 start |
| `endsAt` | RFC3339 end, exclusive |
| `reason` | optional free text, omitted when empty |
| `created` | RFC3339 creation time |

`id` is the first 12 hex characters of
`sha256(hostId + "|" + endsAt.UTC().Format(RFC3339Nano) + "|" + reason)`, so the
same window posted twice is idempotent instead of a duplicate.

## Limits

| constant | value | meaning |
| --- | --- | --- |
| `DefaultDuration` | 1 hour | window length when neither `durationMinutes` nor `endsAt` is given |
| `MinDuration` | 1 minute | shortest accepted `durationMinutes` |
| `MaxDuration` | 30 days | longest accepted window / furthest accepted `endsAt` |
| `MaxWindows` | 100 | most unexpired windows stored |
| `MaxReason` | 200 | longest reason, in runes |

## API

### `GET /api/maintenance`

Lists the unexpired windows (`EndsAt` after now), sorted by `EndsAt`, then
`HostID`, then `ID`. The optional `?host=<id>` filter keeps one host's windows
(trimmed; empty means every host). Expired windows are dropped from the
response but are **not** persisted by this route.

```json
{"success":true,"now":"2026-01-02T03:04:05Z","windows":[]}
```

Without a settings store the list is empty; a load error is `500`.

### `POST /api/maintenance`

Creates one window. The body is capped at 4 KiB.

| field | rules |
| --- | --- |
| `hostId` | required, trimmed, must not be blank |
| `reason` | optional, at most 200 runes |
| `durationMinutes` | integer 1..43200, measured from `startsAt`; XOR `endsAt`; 60 when neither is given |
| `endsAt` | RFC3339, after now and at most 30 days away |
| `startsAt` | optional RFC3339, default now, must be before `endsAt` |

Invalid input is `400` with an error naming the field and never echoing the
payload; more than 100 unexpired windows after pruning the expired ones is also
`400`; a missing store is `503` and a save error `500`. Success is `201` with
`{"success":true,"window":{...}}`. Posting an identical window returns the
existing one, so retries do not duplicate it.

### `DELETE /api/maintenance/<id>`

Removes one unexpired window: `204` when removed, `404` for an unknown id,
`400` for an empty id or extra path segments. Any other method on the item path
is `405` with `Allow: DELETE`; any other method on the collection is `405` with
`Allow: GET, POST`.

## Failure behavior

The API fails loudly and accurately: store errors surface as `500`, writes
without a store as `503`, and no synthetic window or drained state is ever
fabricated. The package is covered by offline Go tests with a fake in-memory
store (validation matrix, ID determinism, idempotency, sorting, pruning, host
filter, cap, store faults, method/path handling, body cap, `Active`,
`ActiveHosts` and `LoadWindows`), and the alert suppression is covered by
offline tests in `pkg/alertsapi` (maintained muting, window boundaries, drained
distinctness and sorting, load-error and malformed-value degradation, nil
store and the `GET /api/alerts` payload), and the queue hold is covered by
offline tests in `pkg/ansqueue` (drained and non-drained hosts, head skipping,
expired/future windows, explicit override, nil store, load-error and
malformed-value degradation, route-only attribution, multi-host windows and
the `taskDrained` predicate).

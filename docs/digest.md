# Weekly digest

The digest summarizes a fleet over one time window: what changed, what is
aging and what needs attention. It is available as a read-only preview
endpoint and UI view, and can optionally be delivered by email on a cron
schedule (see [Delivery](#delivery)).

The package lives in `backend-go/pkg/digest`:

- `digest.go` - the pure builder (`Build`): no I/O, no clock reads.
- `render.go` - the deterministic Markdown renderer (`Markdown`).
- `api.go` - the read-only `GET /api/digest` preview handler.
- `deliver.go` - the email sender (`Sender`) that builds and mails one digest.
- `schedule.go` - the cron loop (`Scheduler`) that drives the sender.

## Data sources

The handler reads only state the daemon already has:

| Data | Source | Cap per digest |
| --- | --- | --- |
| Hosts | `hostcache.Store.GetAllHosts()` | all hosts |
| Alert transitions | `alertsapi.HistoryQuery.List(limit)` (the `alert_history` table) | 500 newest |
| Queue tasks | `hostcache.Store.GetAllTasks(limit)` (the `tasks` table) | 500 newest by `updated_at` |

A nil history (the history store could not be opened) means "no alert
events", not an error. A store error returns `500`. The handler never writes,
probes a host, runs a command or contacts the network.

## Report sections

`Build` returns a `Report` whose slices are always non-nil and whose counts are
always present.

### `alerts`

- `fired`, `resolved` - transitions inside the window `[since, now]`
  (inclusive), with case-normalized transitions (`fired`/`resolved`, anything
  else `unknown`).
- `firing` - currently firing alerts, reconstructed from the whole supplied
  history: events are grouped by `(hostId, kind, source)`, the latest event per
  group wins (ties: higher ID) and a group counts when that latest transition
  is `fired`. A later `resolved` clears the group.
  **Caveat:** this is only as complete as the caller's history window. The
  handler fetches 500 transitions, so an alert whose `fired` event fell out of
  that window cannot be reconstructed.
- `bySeverity` - window events per normalized severity; the map always has
  `critical`, `warning`, `info` and `unknown`.
- `top` - up to `maxItems` window events, newest first (ties: higher ID), as
  `recordedAt`, `hostname`, `severity`, `kind`, `transition`, `source`,
  `message`.

Events whose `recordedAt` is not RFC3339 are counted in `skippedAlerts` and
otherwise ignored.

### `hosts`

- `total`, `online`, `notOnline` - `online` is the exact host-cache status
  `online`; every other status counts as not online.
- `stale` - up to `maxItems` hosts whose cache `updatedAt` is **strictly**
  older than 7 days before now, oldest first (ties: ID), each with
  `id`/`name`/`status`/`updatedAt` (RFC3339, UTC).

### `tasks`

- `running` - tasks whose status normalizes to `running`.
- `failed` - all supplied failed tasks, any age.
- `failedInWindow` - failed tasks whose `updatedAt` is inside the window.
- `stuck` - up to `maxItems` active tasks (`queued`/`pending`/`running`) whose
  `startTime`, parsed as a local wall clock (`2006-01-02 15:04:05`), is
  **strictly** older than 24 hours before now, oldest first (ties: ID), each
  with `id`/`description`/`nodeTarget`/`status`/`startedAt` (RFC3339, UTC).

Statuses are normalized to `queued`/`pending`/`running`/`completed`/`failed`,
anything else `unknown`. An active task whose `startTime` cannot be parsed is
not stuck; it is counted in the top-level `skippedTasks` (next to
`skippedAlerts`).

### `attention`

One ordered list of things a human should look at, capped at `maxItems` with
the omitted count in `hiddenAttention`:

1. non-online hosts (`warning`), one per host, sorted by name then ID;
2. currently firing alerts with severity `critical`, then `warning`, each
   sorted by hostname, kind, source, host ID;
3. stuck tasks (`warning`), oldest first;
4. failed tasks whose `updatedAt` is in the window (`warning`), newest first.

Each entry is `{kind, severity, host, message, ref}`. `kind` is `host`,
`alert`, `stuck` or `failed`; `ref` is the host ID, `<alertKind>:<hostId>:<source>`
or the task ID, so it is stable between builds.

### Ordering

Every list has an explicit key plus a tiebreak (IDs are unique per source), so
the same inputs in any order produce a deep-equal `Report`.

## Markdown

`Markdown(report)` renders the same data with a fixed section order: header and
window, `## What changed`, `## What is aging`, `## What needs attention`,
`## Fleet`. Severities are emitted in the fixed `critical, warning, info,
unknown` order. An empty section prints one fixed sentence (`Nothing changed.`,
`Nothing is aging.`, `Nothing needs attention.`), never an empty bullet or a
`0 items` list. `(+N more not shown)` follows the attention list when
`hiddenAttention > 0`.

## HTTP API

### `GET /api/digest`

Read-only. Any other method returns `405` with
`{"success":false,"error":"Method not allowed"}`.

| Parameter | Required | Meaning |
| --- | --- | --- |
| `since` | no | Window start, RFC3339 or a Go duration meaning "now minus this". Default `168h` (7 days). Negative or unparsable values and a future timestamp are `400`. |
| `limit` | no | `maxItems`, 1..100. Default 20. Out of range or non-integer is `400`. |

Success is `200` with `{"success":true,"digest":<Report>}`. Bad parameters are
`400` and a store or history failure is `500`, always with the
`{"success":false,"error":"..."}` envelope.

## UI

The Alerts view has a read-only weekly digest preview below the alert history.
It calls `GET /api/digest` with the selected window and item limit:

- window selector: `168h` (7 days) or `720h` (30 days);
- item-limit selector: `20`, `50` or `100`;
- a Refresh button that re-requests the same parameters.

It renders the summary counts (window, fired/resolved/firing, hosts
online/not online, tasks running/failed/stuck), the severity counts in the
fixed `critical, warning, info, unknown` order, `What changed` from
`alerts.top`, `What is aging` from `hosts.stale` and `tasks.stuck`, and
`What needs attention` from `attention` with `(+N more not shown)` when
`hiddenAttention > 0`. Empty sections print the same fixed sentences as the
Markdown renderer. A failed request shows the daemon's error inside the panel
and leaves the alert list above it untouched. The preview only reads:
scheduling and sending are not part of it.

## Caps

- History and tasks: 500 rows each per digest.
- `maxItems`: 20 by default, 100 maximum; it caps `top`, `stale`, `stuck` and
  `attention` (with `hiddenAttention` for the rest of attention).

## Delivery

Email delivery is opt-in through one daemon environment variable:

| Variable | Meaning |
| --- | --- |
| `ATC_DIGEST_CRON` | 5-field cron expression or `@macro` (`@weekly`, `@daily`, ...). Unset or blank means no delivery: nothing is scheduled and nothing is sent. |

The digest is mailed through the alert SMTP mailbox: the same
`ATC_ALERT_SMTP_*` configuration and recipients the alert notifier uses
(`ATC_ALERT_SMTP_HOST`, `ATC_ALERT_SMTP_PORT`, `ATC_ALERT_SMTP_FROM`,
`ATC_ALERT_SMTP_TO`, `ATC_ALERT_SMTP_USERNAME`, `ATC_ALERT_SMTP_PASSWORD`,
`ATC_ALERT_SMTP_TLS`, `ATC_ALERT_SMTP_TIMEOUT`). There is no second SMTP
configuration for the digest. If the mailbox is not configured or invalid,
delivery is disabled with one log line and the daemon keeps running.

Each run builds the digest over the default window of 7 days (`168h`) with 20
items per list, renders it as Markdown and mails it with the subject
`ATC weekly digest - YYYY-MM-DD` (the local date of the run).

The scheduler checks every 30 seconds whether the next occurrence is due. A
send is bounded to 60 seconds and an in-flight send is cancelled on shutdown.
Occurrences missed while the daemon was down are skipped, never replayed: a
restart waits for the next occurrence. A failed send is logged and retried
only at the next occurrence, never in between.

## Not built yet

These are follow-ups on item 313:

- a per-digest recipient list (the digest always uses the alert mailbox);
- a UI schedule editor (the schedule is set only by `ATC_DIGEST_CRON`).

The delivery layer consumes `Build`/`Markdown` rather than duplicating the
aggregation; the UI preview consumes the JSON report from `GET /api/digest`.

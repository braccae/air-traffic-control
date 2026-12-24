# Incident timeline and notification feed API

`backend-go/pkg/incidentapi` correlates already-persisted local stores into deterministic incident timelines and a unified notification feed.

## Read-only guarantee

Every endpoint is strictly read-only over persisted SQLite stores:

- **Zero host probing** — no SSH, Tailscale, WinRM, agent, or HTTP calls to targets.
- **Zero subprocess execution** — `pkg/incidentapi` never imports `os/exec`, `net`, or `pkg/ssh` (enforced by an AST import-guard test).
- **Zero mutations** — non-`GET` methods return `405 Method Not Allowed`.
- **Bounded requests** — handlers enforce a 5-second timeout (`504 Gateway Timeout` on timeout or cancellation).
- **Graceful source degradation** — all five stores (`hosts`, `alerts`, `executions`, `audits`, `maintenance`) are optional; one store error appends `"<source>: <err>"` to `warnings` while returning the remaining sources.

## Endpoints

### `GET /api/incidents`

Returns correlated alert episodes sorted newest-first (`lastEventAt DESC`, `openedAt DESC`, `id ASC`).

| Parameter | Default | Values / Rules |
| --- | --- | --- |
| `since` | `168h` | RFC3339 timestamp (not in the future) or non-negative Go duration (`24h`, `168h`). |
| `hostId` | *(all)* | Exact host ID match. |
| `status` | *(all)* | `open` or `resolved`. |
| `severity` | *(all)* | `critical`, `warning`, or `info`. |
| `limit` | `50` | Integer `1..200`. |

Response (`200`):

```json
{
  "success": true,
  "generatedAt": "2026-04-15T12:00:00Z",
  "since": "2026-04-08T12:00:00Z",
  "incidents": [
    {
      "id": "a1b2c3d4e5f6",
      "status": "open",
      "severity": "critical",
      "hostId": "node-1",
      "hostname": "proxmox-01",
      "datacenter": "rack-a",
      "alertKind": "zfs_degraded",
      "source": "tank",
      "summary": "Pool tank DEGRADED",
      "openedAt": "2026-04-15T11:30:00Z",
      "lastEventAt": "2026-04-15T11:36:00Z",
      "durationSeconds": 1800,
      "eventCount": 3,
      "timeline": []
    }
  ],
  "totals": { "total": 1, "open": 1, "resolved": 0, "critical": 1, "warning": 0 },
  "warnings": []
}
```

### `GET /api/incidents/{id}`

Returns one correlated incident by its 12-hex-char deterministic ID (`since` optional, default `168h`). Multi-segment paths (`/api/incidents/a/b`) and unknown IDs return `404` (`{"success":false,"error":"incident not found"}`).

Response (`200`): `{"success":true,"incident":{...},"warnings":[]}`.

### `GET /api/notifications`

Merges alerts, queue executions, audit entries, and maintenance start/end events inside `[since, now]`, sorted newest-first (`timestamp DESC`, `id DESC`).

| Parameter | Default | Values / Rules |
| --- | --- | --- |
| `since` | `168h` | RFC3339 timestamp (not in the future) or non-negative Go duration. |
| `hostId` | *(all)* | Exact host ID match. |
| `kind` | *(all)* | `alert`, `execution`, `audit`, or `maintenance`. |
| `severity` | *(all)* | `critical`, `warning`, or `info`. |
| `limit` | `50` | Integer `1..200`. |

Response (`200`):

```json
{
  "success": true,
  "generatedAt": "2026-04-15T12:00:00Z",
  "since": "2026-04-08T12:00:00Z",
  "notifications": [
    {
      "id": "alert:1",
      "timestamp": "2026-04-15T11:30:00Z",
      "kind": "alert",
      "severity": "critical",
      "hostId": "node-1",
      "hostname": "proxmox-01",
      "title": "Pool tank DEGRADED",
      "detail": "zfs_degraded",
      "source": "tank",
      "status": "fired"
    }
  ],
  "totals": { "total": 3, "critical": 1, "warning": 0, "info": 2, "openIncidents": 1 },
  "warnings": []
}
```

## Correlation rules

1. **Episode grouping:** Alert transitions with valid RFC3339 timestamps are sorted ascending by `(timestamp, id)` and grouped by `(hostId, kind, source)`. `fired` opens or appends to an open episode; `resolved` closes the open episode (or creates a standalone resolved episode when no prior `fired` is in retention). Incident IDs are deterministic 12-hex-char SHA-256 hashes over length-prefixed `hostId`, `kind`, `source`, and `openedAt` (UTC RFC3339).
2. **Retention:** Episodes are kept when still `open` or when their latest alert timestamp is `>= since`.
3. **±15m correlation window:** Surrounding events inside `[openedAt - 15m, min(endAt + 15m, now)]` (`endAt` is `resolvedAt` when resolved, else `now`) are attached:
   - **Executions:** matched when `targetNode` equals host `ID`/`Name`/`ShortName` or `targetHost` equals `IP`/`TailscaleIP`/`TailscaleHost`/`Name` (case-insensitive trimmed). Uses `finishedAt` (fallback `startedAt`); failed or unsuccessful runs have severity `warning`, else `info`.
   - **Maintenance:** matched when `window.HostID == incident.HostID`, emitting `maint:<id>:start` and `maint:<id>:end` (`<= now`, severity `info`).
   - **Audit:** matched when `path` contains `/nodes/<hostId>` as an exact path segment (so `/nodes/h10` never matches `h1`) or starts with `/api/alerts/silences`, `/api/alerts/acknowledgments`, `/api/maintenance`, or `/api/queue/execute`. Status `>= 400` has severity `warning`, else `info`.
4. **Timeline & totals:** Timeline entries are deduplicated by `id` and sorted ascending by `(timestamp, id)`. Incident `severity` is the highest severity across its timeline. `totals` on both `/api/incidents` and `/api/notifications` are computed across **all** matched items before `limit` truncation, and every JSON slice is always `[]` (never `null`).

## Incidents & Notifications UI

The read-only **Incidents & Notifications** view (`src/components/IncidentsView.tsx`, with pure parsers and helpers in `src/utils/incidents.ts`) is registered under **Datacenter Settings → System** at `#/datacenter/settings/system/incidents` (`id: 'incidents'`, `slug: 'incidents'`).

### Navigation, window & summary header

- **Route:** `#/datacenter/settings/system/incidents`, listed right after **Alerts** in the System category.
- **Window selector:** Lets operators switch the `since` query parameter between `24h`, `7d` (`168h`, default), and `30d` (`720h`), alongside a manual **Refresh** trigger.
- **Summary cards:** Displays aggregate counters for `Open incidents`, `Resolved`, `Critical`, `Warning`, and total `Notifications`, paired with a `"Read-only"` badge.
- **Source warnings banner:** Deduplicates and renders any store degradation warnings returned by either `/api/incidents` or `/api/notifications`.

### Tabs & client-side filtering

- **Incidents tab:** Lists newest-first correlated incident cards with status (`open` / `resolved`), severity (`critical` / `warning` / `info`), host and datacenter, alert kind and source, summary, opened/resolved timestamps, duration, and event count.
  - Client-side filters narrow the list by free-text search, status (`All` / `Open` / `Resolved`), and severity (`All` / `Critical` / `Warning` / `Info`).
  - Expanding any card reveals its chronological timeline (`data-testid="incident-timeline"`) across all four event kinds (`alert`, `execution`, `audit`, `maintenance`) with timestamp, kind and severity badges, title, detail, actor, and status.
- **Notifications tab:** Lists the unified newest-first notification stream across all four persisted stores with free-text search, kind (`All` / `Alert` / `Execution` / `Audit` / `Maintenance`), and severity filters.

### Read-only, partial-failure & SSR guarantees

- **Strictly read-only:** Issues only `GET /api/incidents?since=<window>` and `GET /api/notifications?since=<window>` in parallel — zero mutations, zero host probing, and zero live shell calls.
- **Partial-failure degradation:** If one endpoint fails while the other succeeds, the surviving tab remains populated and the failure is appended to the warnings banner (`incidents: <err>` or `notifications: <err>`). The full error state renders only when both endpoints fail.
- **Tolerant decoding:** Normalizers in `src/utils/incidents.ts` handle `null`, HTML responses, malformed arrays, missing fields, and inconsistent totals without throwing or rendering `undefined` or `NaN`.
- **SSR safety:** `IncidentsView` keeps all network requests inside `useEffect` with clean cancellation on unmount or window change, never touching `window` or `document` during render, so `react-dom/server` renders the loading shell cleanly.

# API mutation audit log

Every state-changing HTTP request under `/api/` is recorded in the shared
`data/hosts-cache.sqlite` database, so an operator can answer "who changed
what, and did it succeed". `GET /api/audit` serves the trail read-only.

## Storage

`audit_log` is owned by `pkg/auditapi`: `OpenAuditStore` creates it (and its
index) on every boot next to the other stores that share the file.

| column | meaning |
| --- | --- |
| `id` | autoincrement row id |
| `ts` | RFC3339 UTC timestamp taken after the handler returned |
| `actor` | authenticated username, or `unknown` when no principal is in the context |
| `role` | authenticated role (`admin`, `operator`, `viewer`), empty without a principal |
| `method` | HTTP method (`POST`, `PUT`, `PATCH`, `DELETE`) |
| `path` | request path only |
| `status` | response status code |

The index `audit_log_ts` serves the newest-first reads.

## Recorded requests

`auditapi.Middleware` wraps the mux inside the auth middleware (so the
principal is already in the request context) and records only:

- methods `POST`, `PUT`, `PATCH` and `DELETE`, and
- paths starting with `/api/`.

`GET`, `HEAD`, `OPTIONS`, the `/ws` websocket and every non-`/api` path are
never recorded. The entry is written after the handler returns (a `defer`), so
it carries the final status; a handler that never calls `WriteHeader` is
recorded as `200`, and only the first `WriteHeader` wins. The middleware keeps
`http.Flusher` available when the wrapped writer implements it.

## What is NOT recorded

Only method, path, status, actor, role and time are stored. Request bodies,
query strings, headers, cookies, client IP addresses and the response body are
never read or written to the table.

## Retention and failure behavior

Every insert prunes the table to the newest 5000 rows (`Retention`), so the
file cannot grow without bound.

Recording is best effort: a store error is logged once and never changes the
response the client already received. When the store cannot be opened at
startup, the daemon still starts with a nil store: recording becomes a no-op
and the read route answers `503`.

## API

`GET /api/audit?limit=N&actor=<exact>&method=<exact>`

- `limit` absent: 50; above 500: clamped to 500; non-integer or below 1: 400.
- `actor` and `method` are optional exact-match filters.
- Success: `200 {"entries":[...],"count":N}`, newest first; `entries` is
  always an array and `count` is its length.
- Nil store: `503 {"success":false,"error":"audit store unavailable"}`.
- Store failure: `500 {"success":false,"error":"..."}`.
- Any other method: `405 {"success":false,"error":"Method not allowed"}`.

Each entry uses `id`, `ts`, `actor`, `role`, `method`, `path` and `status`.

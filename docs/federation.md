# Multi-Instance Federation

Item 312 implements multi-instance federation across `backend-go/pkg/federation`
(SQLite peer registry, hardened read-only outbound peer client, overview
aggregator, HTTP API), `backend-go/main.go` daemon wiring (sharing `resolvedDB`
with its own `federation_peers` table, `AllowInsecureHTTP: false` by default,
failing closed with `503` when the store is unavailable, and clean `Close()` in
`closeStore`), `backend-go/pkg/auth/policy.go` (admin-only RBAC for all
`/api/federation` routes), and the Datacenter settings UI.

## Peer storage (`store.go`)

`OpenStore(path, StoreOptions)` keeps peers in a `modernc.org/sqlite` database
with:

- WAL journal mode, `synchronous=NORMAL`, and a 5 second `busy_timeout`.
- `0600` file permissions (the file is created/chmodded on open).
- An injectable clock (`StoreOptions.Now`) for deterministic timestamps.
- A single pooled connection, so reads and writes are serialized safely.
- `StoreOptions.AllowInsecureHTTP` (default `false`).

Each peer has `id`, `name`, `baseURL`, `authToken`, `enabled`, `tags`,
`createdAt` and `updatedAt`. `List` is ordered by `name` then `id` (binary
ordering). `Create` defaults `enabled` to `true`.

### Write-only tokens

`authToken` is stored in SQLite and returned only to the in-process outbound
client through `GetCredentials` / `ListEnabledCredentials`. The HTTP-facing
`PeerView` carries only `hasToken: bool`; `PeerCredentials.AuthToken` is tagged
`json:"-"` and `PeerCredentials.String()` never prints it. Neither validation
errors nor peer client errors echo the token.

`Update` semantics:

- Omitted/nil `authToken` preserves the existing token.
- An explicit empty string `authToken: ""` clears the token.
- `name`, `baseURL`, `enabled` and `tags` are only changed when present.

### baseURL validation

`ValidateBaseURL` (and peer create/update through it):

- Requires `https://` by default.
- Allows `http://` only for loopback hosts (`localhost`, `127.0.0.1`, `::1`)
  or when `StoreOptions.AllowInsecureHTTP` is enabled.
- Rejects embedded userinfo (`user:pass@`), query strings, fragments, empty
  hosts, spaces, control characters, and overlong URLs. Validation errors are
  non-echoing: the supplied URL is never repeated back.
- Normalizes by trimming trailing slashes.

## Outbound client (`client.go`)

`NewClient(store, ClientOptions)` issues read-only requests ("`GET /api/health`",
"`GET /api/nodes`", "`GET /api/alerts`") per enabled peer, attaching
`Authorization: Bearer <token>` only when a token exists.

Hardening invariants:

- **Explicit timeout:** 5 seconds by default (`DefaultTimeout`); the context is
  propagated on every request and per-peer work is bounded.
- **No redirects:** `CheckRedirect` always returns `http.ErrUseLastResponse`.
  Redirects are never followed, so the `Authorization` header is never forwarded
  to a redirect target; a 3xx response is reported as an error.
- **Response cap:** bodies are read through `io.LimitReader` with a 2 MiB limit
  (`MaxResponseBytes`); a larger response is a peer error.
- **Error sanitization:** `sanitizeURLError` strips `*url.Error` request URLs so
  request URLs and secrets never leak into returned errors or logs.
- **Bounded concurrency:** `Overview(ctx)` uses a semaphore of at most 4 peers
  (`MaxConcurrency`). Disabled peers are never queried.
- **Partial outage tolerance:** a peer is `online` when health, nodes and alerts
  succeed; `degraded` when health succeeds but nodes/alerts fail; and `offline`
  when health fails. Each peer reports `nodeCount`, `onlineNodeCount`,
  `openAlertCount`, `latencyMs`, and a sanitized `error`. Results are sorted by
  peer `name` then `id`, and the overview summary aggregates totals across all
  enabled peers.

Parsing accepts the shapes emitted by ATC: `/api/nodes` returns `[...]`;
`/api/alerts` may return `[...]`, `{"alerts":[...]}`, or
`{"totals":{"critical":N,"warning":M}}`.

## HTTP API (`api.go`)

`API.Register(mux)` mounts (Go 1.22 method patterns):

| Method | Path | Description |
| --- | --- | --- |
| `GET` | `/api/federation/peers` | List peers: `{"peers":[...],"count":N}` |
| `POST` | `/api/federation/peers` | Create a peer (`201`) |
| `GET` | `/api/federation/peers/{id}` | Get one peer |
| `PUT` | `/api/federation/peers/{id}` | Update a peer |
| `DELETE` | `/api/federation/peers/{id}` | Delete a peer (`204`) |
| `GET` | `/api/federation/overview` | Aggregated peer overview |

Request validation:

- Bodies are capped at 16 KiB with `http.MaxBytesReader` (oversized requests get
  `413`).
- `DisallowUnknownFields()` is enabled, and trailing JSON values are rejected.
- Validation failures return `400` with non-echoing messages; unknown peers are
  `404`; duplicate name/baseURL is `409`; method mismatches are `405`; and a nil
  store (or nil client) fails closed with `503`.
- Every JSON response sets `Cache-Control: no-store`. Peer responses never include
  `authToken`, only `hasToken`.

## UI (Datacenter settings)

Increment 2 adds the **Federation** Datacenter settings page under
**Connection & Mesh** (`#/datacenter/settings/connection/federation`):

- **Source files:** `src/utils/federation.ts` (parsers, validation, API callers)
  and `src/components/FederationPage.tsx` (SSR-safe page wired in
  `DatacenterSettingsView.tsx`).
- **Aggregated overview dashboard:** Calls `GET /api/federation/overview` via
  the **Refresh overview** button, shows `checkedAt`, 7 summary cards (`Total
  Peers`, `Online`, `Degraded`, `Offline`, `Total Nodes`, `Online Nodes`, `Open
  Alerts`), and a per-peer status table (name, base URL, tags, status badge,
  online/total nodes, open alerts, latency, and sanitized error message).
- **Peer registry & CRUD:** Lists peers with enabled/disabled and `Token set` /
  `No token` badges derived strictly from `hasToken`. Supports create, edit, and
  inline-confirmed delete via `/api/federation/peers*`, refreshing both peers
  and overview after mutations.
- **Write-only token behavior:** The auth token field is always
  `type="password"` with `autoComplete="new-password"` and is cleared whenever
  the edit form opens. Leaving it blank preserves the stored token (`authToken`
  omitted from `PUT`); checking **Clear stored token** (mutually exclusive with
  typing a new token, shown only when `hasToken` is true) sends `authToken: ""`
  to remove it. Validation errors never echo supplied URLs or tokens.
- **Graceful unavailable state:** If the federation store cannot be opened or
  no host store is configured, `503` responses surface cleanly as inline error
  banners with retry actions.

## Follow-ups

- Add periodic overview refresh and cross-instance alert/node drill-down.
- Add optional config flags for a custom federation store path or allowing
  insecure HTTP peers if ever needed.

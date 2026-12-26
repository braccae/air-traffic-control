# IPMI Serial-over-LAN console (`pkg/solconsole`)

`backend-go/pkg/solconsole` is the hardened core of Item 311 (Serial and IP-KVM
console access), Increment 1. It manages IPMI Serial-over-LAN (SOL) sessions
and bridges them to browser WebSocket clients. The package is deliberately
isolated from `main.go` and the frontend so it can be tested completely
offline.

| Piece | Location |
| --- | --- |
| Session manager, validation, argv builder, `Starter` | `backend-go/pkg/solconsole/session.go` |
| HTTP / WebSocket API | `backend-go/pkg/solconsole/api.go` |
| Offline tests | `backend-go/pkg/solconsole/solconsole_test.go` |

---

## 1. Architecture

`Manager` owns the global set of active sessions and enforces:

- **Global cap:** `MaxSessions = 4` concurrent SOL sessions.
- **Per-target exclusivity:** at most one session per `host:port` (host
  comparison is case-insensitive). A collision returns `ErrConflict`.
- **Clean teardown:** `Close` and `Shutdown` close the transport and call
  `Starter.Deactivate` with a bounded timeout (`10s`). A session that was
  still starting when `Shutdown` was called is closed and deactivated instead of
  being installed.
- **Metadata-only views:** `SessionView` exposes only `id`, `host`, `port`,
  `username`, `startedBy` and `startedAt`. The BMC password is never part of a
  view, JSON response, log line or error message.

`Starter` is the transport seam:

```go
type Starter interface {
    Start(ctx context.Context, spec Target) (io.ReadWriteCloser, error)
    Deactivate(ctx context.Context, spec Target) error
}
```

Tests inject a fake `Starter` and never contact a BMC or spawn `ipmitool`.
Production wiring uses `ExecStarter`, which starts `ipmitool` attached to a PTY
via `github.com/creack/pty` and runs the deactivate command with `os/exec`.
No shell (`sh -c`) is involved anywhere.

### Target validation

`ValidateTarget` enforces strict, non-echoing validation:

| Field | Rule | Default |
| --- | --- | --- |
| `host` | `net/netip.ParseAddr` IP, or hostname `^[A-Za-z0-9][A-Za-z0-9.-]*$`; max 253 chars; never starts with `-` | required |
| `port` | `1..65535` | `623` |
| `username` | `^[A-Za-z0-9._-]{1,64}$`, never starts with `-` | required |
| `cipherSuite` | `3` or `17` | `17` |
| `password` | non-empty | required, never echoed |

### Fixed argv and credential channel

The activate argv is fixed and contains no password:

```
ipmitool -I lanplus -H <host> -p <port> -U <username> -C <cipherSuite> -E sol activate
```

`-E` tells `ipmitool` to read the password from the `IPMI_PASSWORD`
environment variable. `ExecStarter` replaces any inherited `IPMI_PASSWORD`
entry and appends only `IPMI_PASSWORD=<password>`. The password is never placed
in argv, a URL query string, a JSON response, an error string or a log line.
Unexpected credential echoes from an underlying error are masked as
`••••••••`.

## 2. HTTP and WebSocket API

`API.Register(mux)` mounts three routes. Every route requires an authenticated
`auth.Principal` from `auth.PrincipalFromContext` (`401` when absent) with at
least `auth.RoleAdmin` (`403` otherwise). If the manager or its starter is nil,
the routes fail closed with `503`.

| Method & path | Purpose |
| --- | --- |
| `GET /api/bmc/sol/sessions` | List active sessions (`{"success":true,"sessions":[...],"count":N,"limit":4}`) |
| `DELETE /api/bmc/sol/sessions/{id}` | Close a session (`200` on success, `404` when unknown, `500` on teardown failure) |
| `GET /ws/bmc/sol` | WebSocket console bridge (admin-only) |

### WebSocket protocol

Credentials are sent **only** in the initial JSON frame over the WebSocket body,
never in the URL query string, so they cannot leak into HTTP access logs.

Client connect frame:

```json
{
  "type": "connect",
  "host": "192.168.1.20",
  "port": 623,
  "username": "admin",
  "cipherSuite": 17,
  "password": "<secret>"
}
```

`type` may be `"connect"`, `"auth"` or omitted. The server validates the target,
starts the session and replies:

```json
{
  "type": "connected",
  "sessionId": "sol-1",
  "session": {
    "id": "sol-1",
    "host": "192.168.1.20",
    "port": 623,
    "username": "admin",
    "startedBy": "admin",
    "startedAt": "2026-12-25T12:00:00Z"
  }
}
```

After connection:

- Client -> server input: `{"type":"data","data":"..."}` (or `"type":"input"`).
- Server -> client output: `{"type":"data","data":"..."}`.
- Client close: `{"type":"close"}`.
- Errors: `{"type":"error","error":"<fixed non-echoing message>"}`.
- Stream EOF: `{"type":"exit","error":"console stream ended"}`.

Hardening:

- `SetReadLimit(64 << 10)` (64 KiB) on every upgraded connection.
- `10s` write deadline on every WebSocket write.
- Initial frame read deadline of `15s`; cleared once connected.
- Same-origin check by default: no `Origin` header (CLI/tests), same host, or
  loopback-to-loopback pass; arbitrary external origins are rejected. The
  check is injectable via `API.CheckOrigin` for tests or future configuration.
- On client disconnect, close frame, stream EOF or request context cancel, the
  bridge closes the transport, calls `Deactivate` and waits for the pump
  goroutine before returning, so no goroutines leak.

## 3. Out of scope / follow-ups

`solconsole.NewAPI(...)` (backed by `solconsole.ExecStarter`) is now wired into
`backend-go/main.go` with `Shutdown()` invoked during `stopBackground`, and
`pkg/auth` enforces admin-only access on both `/ws/bmc/sol` and `/api/bmc/sol`.

Remaining follow-up:

- Browser terminal UI in the frontend for selecting a host, collecting BMC
  credentials and rendering the SOL stream (including base64/reconnect as the
  UI requires).

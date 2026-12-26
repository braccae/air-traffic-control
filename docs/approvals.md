# Approval Workflow Core

`backend-go/pkg/approval` implements the SQLite-backed approval workflow for
high-risk changes, paired with the RBAC principals in `backend-go/pkg/auth`,
wired into `backend-go/main.go`, gated in `backend-go/pkg/ansqueue`, and
surfaced in the React `Approvals` console drawer tab.

## Storage (`Store`)

Open a store with `approval.OpenStore(dbPath, approval.StoreOptions{})`.
`OpenStore` creates parent directories (`0700`), creates the database file with
`0600` permissions, enables WAL mode (`PRAGMA journal_mode=WAL`),
`PRAGMA synchronous=NORMAL`, and `PRAGMA busy_timeout=5000`. `Store.Close()`
releases the database handle cleanly. Tests can inject a clock via
`StoreOptions.Now` (`func() time.Time`).

### `approval_requests`

| Column | Type | Meaning |
| --- | --- | --- |
| `id` | TEXT PK | Generated request ID, prefixed `apr_` |
| `kind` | TEXT | Request category, 1–64 runes |
| `title` | TEXT | Short summary, 1–200 runes |
| `target_host` | TEXT | Optional target host, at most 253 runes |
| `action` | TEXT | Requested action, 1–128 runes |
| `payload_json` | TEXT | Optional valid JSON payload, at most 8192 bytes |
| `risk_level` | TEXT | `low`, `medium`, `high`, or `critical` |
| `status` | TEXT | `pending`, `approved`, `rejected`, `cancelled`, or `expired` |
| `requested_by` | TEXT | Username of the requesting principal |
| `requested_role` | TEXT | Role of the requesting principal |
| `decided_by` | TEXT | Username of the deciding/cancelling principal |
| `decided_role` | TEXT | Role of the deciding/cancelling principal |
| `decision_note` | TEXT | Optional note, at most 500 runes |
| `created_at` | INTEGER | Creation time (Unix nanoseconds) |
| `expires_at` | INTEGER | Expiry time (Unix nanoseconds) |
| `decided_at` | INTEGER | Decision time (Unix nanoseconds), nullable |

Creating a request requires an operator or admin principal. Expired `pending`
requests are transitioned to `expired` on reads, lists, and decision attempts.
Once a request is no longer `pending`, further approve/reject/cancel attempts
return a conflict error. A request that is expired at decision time is marked
`expired` before returning an expiry conflict.

### `approval_policy`

A single row (`id = 1`) persists the workflow policy:

| JSON field | Type | Default | Bounds / validation |
| --- | --- | --- | --- |
| `requireApprovalForHighRisk` | bool | `true` | — |
| `requireSecondApprover` | bool | `true` | — |
| `defaultTTLSeconds` | int | `3600` | `60`–`604800` |
| `allowedApproverRoles` | []string | `["admin"]` | non-empty; each value must parse as `admin`, `operator`, or `viewer`; normalized to lowercase and de-duplicated |

`Policy.RequiresApproval(level)` returns true only when
`requireApprovalForHighRisk` is enabled and the level is `high` or `critical`.
`Policy.AllowsRole(role)` checks membership in `allowedApproverRoles`.

### Audit events

`StoreOptions.OnEvent func(ctx context.Context, ev approval.AuditEvent)` is
invoked synchronously on request creation, approval, rejection, cancellation,
and policy updates. `Event` is one of `created`, `approved`, `rejected`,
`cancelled`, or `policy_updated`. A nil callback is a no-op. The callback is
best-effort: the store does not persist events itself, and callers wiring it to
the audit log are responsible for handling errors.

### Audit log adapter

`backend-go/pkg/approval/audit_adapter.go` bridges `StoreOptions.OnEvent` to
`*auditapi.Store` without modifying `backend-go/main.go` or `pkg/auditapi`:

- `AuditRecorder` is the narrow interface (`Record(entry auditapi.Entry) error`),
  verified at compile time to be satisfied by `*auditapi.Store`.
- `AuditEntryFromEvent(ev AuditEvent) (auditapi.Entry, error)` converts each
  known event to the matching `/api/approvals` HTTP contract:
  - `created` -> `POST /api/approvals` (`201`)
  - `approved` -> `POST /api/approvals/<id>/approve` (`200`)
  - `rejected` -> `POST /api/approvals/<id>/reject` (`200`)
  - `cancelled` -> `POST /api/approvals/<id>/cancel` (`200`)
  - `policy_updated` -> `PUT /api/approvals/policy` (`200`)
- Unknown events fail with a static error (never echoing `ev.Event`) and are not
  written to `audit_log`.
- Timestamps are formatted as UTC `time.RFC3339Nano`, falling back to
  `time.Now().UTC()` when `ev.Timestamp` is zero.
- **Privacy invariant:** `ev.Note` and request payloads are never copied into
  `auditapi.Entry`.
- **Request ID sanitization:** for `approved`, `rejected`, and `cancelled`,
  `ev.RequestID` must match `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$` and must not
  contain `..`. Empty or invalid IDs are not interpolated into the path; they
  fall back to `/api/approvals` so the audit row is still recorded safely.
- `NewAuditEventHandler(recorder AuditRecorder, onError func(error))` returns a
  `StoreOptions.OnEvent` callback. A nil recorder returns a safe no-op handler,
  and conversion or recorder errors are forwarded to `onError` when non-nil.

### UI panel

The React frontend surface for the HTTP contract above is mounted as the
`Approvals` console drawer tab (`'approvals'` in `ConsoleDrawerTab`):

- `src/utils/approvals.ts`: constants, TypeScript wire types, tolerant parsers
  (`parseApprovalRequest`, `parseApprovalList`, `parseApprovalPolicy`),
  non-echoing validators/builders (`validateDecisionNote`,
  `buildCreateApprovalPayload`, `buildApprovalPolicyPayload`), RBAC helpers
  mirroring backend pairing rules (`canApproveRequest` including the
  `requireSecondApprover` self-approval block, `isSelfApprovalBlocked` scoped
  to allowed approver roles, `canRejectRequest`, `canCancelRequest`),
  `formatApprovalTime`, and injectable-fetcher API callers.
- `src/components/ApprovalsPanel.tsx`: SSR-safe presentational `ApprovalsPanel`
  and self-loading `ApprovalsTab` container (generation guards, filters,
  `404`/`503` unavailable banner, request creation form, row approve/reject/
  cancel controls with optional notes, and collapsible read-only/admin policy
  editor).
- `src/components/GlobalTasksExecutionLog.tsx`: mounts `ApprovalsTab` behind
  the `Approvals` tab button, deriving `actor` from `useAuth().session` and
  passing `isAdmin={can('admin')}`.
- `src/components/ApprovalsPanel.test.tsx`: offline `node:test` +
  `react-dom/server` unit and SSR test suite registered in `package.json`'s
  `npm test` script.

## Daemon wiring & RBAC

- `backend-go/main.go` opens `services.auditStore` before `services.approvalStore`
  and wires `approval.OpenStore` with `approval.NewAuditEventHandler` using a
  nil-guarded `approval.AuditRecorder` so a missing audit store never causes a
  typed-nil panic.
- `ansqueue.Options.ApprovalChecker` is always set to
  `approval.NewQueueGate(services.approvalStore)` so high-risk tasks and tasks
  carrying an `approvalId` fail closed (`409 Conflict`) when approval is
  missing or the approval store is unavailable.
- `approval.NewAPI(services.approvalStore).Register(mux)` is registered
  unconditionally, returning `503 Service Unavailable` instead of `404` when
  the store is unavailable.
- `daemonServices.closeStore` closes `approvalStore` before `auditStore` so no
  late event handler can touch a closed audit store.
- `backend-go/pkg/auth/policy.go` places `"/api/approvals/policy"` in
  `adminMutationPrefixes` (not `adminPrefixes`): reads stay available to
  viewers, policy mutations require `admin` (including canonicalized path
  variants), and per-action pairing rules remain enforced in `approval.Store`.

## RBAC pairing rules

All checks use `auth.PrincipalFromContext(r.Context())` at the HTTP layer and
the `auth.Principal` passed to the store methods:

- Missing or invalid principal (empty username or unknown role) on create,
  approve, reject, cancel, or policy update returns `401 Unauthorized`.
- Creating a request requires `operator` or higher; viewers get `403
  Forbidden`.
- Approve and reject require the principal's role to be present in
  `Policy.AllowedApproverRoles` (default `["admin"]`); otherwise `403`.
- When `Policy.RequireSecondApprover` is true, a user approving their own
  request (`actor.Username == request.RequestedBy`) gets `403`.
- Cancel requires the requester (`actor.Username == request.RequestedBy`) or an
  `admin`; otherwise `403`.
- Policy updates always require `admin`; otherwise `403`.
- State transitions are checked atomically in SQLite transactions: only
  `pending` requests can be decided, and double decisions return `409 Conflict`.

## HTTP API

`approval.NewAPI(store).Register(mux)` mounts these routes. A nil store fails
closed with `503 Service Unavailable` on every route. JSON bodies are capped at
16 KiB (`http.MaxBytesReader`), decoded with `DisallowUnknownFields`, and
trailing data after the JSON value is rejected. Errors use
`{"success":false,"error":"..."}` without echoing input values.

| Method & path | Auth | Behavior |
| --- | --- | --- |
| `GET /api/approvals` | read | List requests. Query filters: `status`, `requestedBy`, `targetHost`, `limit` (positive integer; default 50, capped at 500). Returns `{"requests":[...],"count":N}`. |
| `POST /api/approvals` | operator+ | Create a request. Returns `201` with the request. |
| `GET /api/approvals/{id}` | read | Fetch one request; `404` if unknown. |
| `POST /api/approvals/{id}/approve` | allowed approver role | Body is optional `{"note":"..."}`. Returns `200` with the updated request. |
| `POST /api/approvals/{id}/reject` | allowed approver role | Body is optional `{"note":"..."}`. Returns `200` with the updated request. |
| `POST /api/approvals/{id}/cancel` | requester or admin | Body is optional `{"note":"..."}`. Returns `200` with the updated request. |
| `GET /api/approvals/policy` | read | Return the current policy. |
| `PUT /api/approvals/policy` | admin | Validate and persist a full policy object; returns the normalized policy. |

Status codes: `400` validation or malformed JSON, `401` missing/invalid
principal, `403` RBAC denial, `404` unknown request or route, `405` wrong method
with an `Allow` header, `409` expired or already decided request, `413` body
over 16 KiB, and `503` when the store is unavailable.

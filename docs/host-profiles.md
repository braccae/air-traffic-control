# Host Profiles and Golden Config Core (Item 302, Increment 1)

This document describes the isolated host-profile core in `backend-go/pkg/profiles`:
the SQLite profile store, the read-only compliance evaluator, the declarative
Ansible step compiler, and the HTTP API.

## Scope and files

| File | Purpose |
| --- | --- |
| `backend-go/pkg/profiles/store.go` | SQLite WAL profile store, validation, CRUD, host assignments |
| `backend-go/pkg/profiles/evaluator.go` | Read-only compliance evaluation against cached host state |
| `backend-go/pkg/profiles/compiler.go` | Declarative native Ansible step compiler |
| `backend-go/pkg/profiles/api.go` | HTTP handlers registered by `API.Register(mux)` |
| `backend-go/pkg/profiles/profiles_test.go` | Offline tests, AST no-probe guard, HTTP matrix, race concurrency |

The API is wired into `backend-go/main.go` (see [Daemon wiring](#daemon-wiring)),
and the Datacenter settings UI is wired against it (see
[UI (Datacenter settings)](#ui-datacenter-settings)).

## SQLite schema

`OpenStore(dbPath string, now func() time.Time)` opens the database with
`database/sql` and the already-present `modernc.org/sqlite` driver. On disk it:

- sets the database file mode to `0600` when given a filesystem path;
- runs `PRAGMA journal_mode=WAL`, `PRAGMA synchronous=NORMAL`,
  `PRAGMA busy_timeout=5000`, and `PRAGMA foreign_keys=ON`;
- injects the clock through the `now` callback (defaults to `time.Now`);
- uses a single pooled connection and exposes `Close() error`.

### `host_profiles`

| Column | Type | Notes |
| --- | --- | --- |
| `id` | TEXT PRIMARY KEY | Generated as `prof_<32 hex chars>` |
| `name` | TEXT NOT NULL UNIQUE COLLATE NOCASE | Trimmed, 1–128 allowed characters |
| `description` | TEXT NOT NULL DEFAULT `''` | Trimmed, up to 1024 characters |
| `packages` | TEXT NOT NULL DEFAULT `'{}'` | JSON object `{"<package>":"present|absent"}` |
| `services` | TEXT NOT NULL DEFAULT `'{}'` | JSON object `{"<unit>":{"state":"active|inactive","enabled":true|false}}` |
| `mounts` | TEXT NOT NULL DEFAULT `'[]'` | JSON array `[{"target":"/path","fstype":"ext4"}]` |
| `sysctls` | TEXT NOT NULL DEFAULT `'{}'` | JSON object `{"key":"value"}` |
| `createdAt` | INTEGER NOT NULL | Unix nanoseconds (UTC) |
| `updatedAt` | INTEGER NOT NULL | Unix nanoseconds (UTC) |

### `host_profile_assignments`

| Column | Type | Notes |
| --- | --- | --- |
| `profileID` | TEXT NOT NULL | References `host_profiles(id)` with `ON DELETE CASCADE` |
| `hostID` | TEXT NOT NULL | Target host identifier |
| `assignedAt` | INTEGER NOT NULL | Unix nanoseconds (UTC) |

The primary key is `(profileID, hostID)`, so one host may carry multiple role
profiles and a duplicate assignment is a conflict. Deleting a profile removes
its assignments.

### Validation

Validation errors wrap `ErrValidation` and never echo rejected input.

Identifier allowlists all require an alphanumeric start (`[A-Za-z0-9]`), so
leading `-`, `@`, `.`, or `/` are rejected and option-like arguments can never
be passed to Ansible modules or sysctl.

- Profile name: required, trimmed, `^[A-Za-z0-9][A-Za-z0-9._+:@-]{0,127}$`.
- Description: optional, trimmed, at most 1024 characters, no control characters.
- Packages: names match `^[A-Za-z0-9][A-Za-z0-9._+:@-]{0,127}$` (no slash);
  desired state must be exactly `present` or `absent`.
- Services: unit names match `^[A-Za-z0-9][A-Za-z0-9._+:@-]{0,127}$` (no
  slash); desired state must be exactly `active` or `inactive`; optional
  `enabled` boolean is preserved.
- Mounts: target must be an absolute path, at most 4096 characters, without
  control characters or `..` traversal; target is cleaned with `path.Clean`;
  optional `fstype` is lowercased and matches
  `^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$`.
- Sysctls: keys match `^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$` (internal `.` and
  `/` are allowed after the alphanumeric start); value must be non-empty,
  trimmed, at most 128 characters, without control characters.
- Host IDs (assignment and compile) match
  `^[A-Za-z0-9][A-Za-z0-9._:@-]{0,127}$` (no slash).

`normalize` copies the `Mounts` slice and `Sysctls` map before normalizing them,
so `Create`, `Update`, and `Compile` never mutate caller-owned data and
concurrent `Compile` calls on one `Profile` are race-free.

Exported errors: `ErrValidation`, `ErrNotFound`, `ErrConflict`.

### Store operations

- `Create(ctx, Profile) (Profile, error)` — ignores caller-supplied ID/timestamps,
  generates the ID and timestamps, returns the persisted row.
- `Get(ctx, id) (Profile, error)` — returns `ErrNotFound` for blank or missing IDs.
- `List(ctx) ([]Profile, error)` — ordered by `name COLLATE NOCASE`, then `id`.
- `Update(ctx, id, Profile) (Profile, error)` — preserves `createdAt`, updates
  `updatedAt`, returns `ErrNotFound` when the ID does not exist.
- `Delete(ctx, id) error` — removes the profile and (via cascade) assignments;
  returns `ErrNotFound` when missing.
- `AssignHost(ctx, profileID, hostID) (Assignment, error)` — validates the host
  ID, returns `ErrNotFound` if the profile does not exist, `ErrConflict` for a
  duplicate `(profileID, hostID)` pair.
- `UnassignHost(ctx, profileID, hostID) error` — returns `ErrNotFound` when no
  assignment matched.
- `ListAssignments(ctx) ([]Assignment, error)` — ordered by `profileID`, then
  `hostID`.

## Read-only compliance evaluation

`CacheReader` is satisfied by `*hostcache.Store`:

```go
type CacheReader interface {
    GetAllHosts() ([]hostcache.NodeRecord, error)
    GetHostSection(hostID, section string) (hostcache.SectionEntry, bool, error)
}
```

`EvaluateCompliance(ctx, store, cache, now)` reads each host-profile assignment,
loads the cached sections, and evaluates them with the existing tolerant drift
decoders (`backend-go/pkg/drift`). It never opens a network or SSH connection.

### Cached section sources

| Rule kind | `host_section_cache.section` | Accepted shapes |
| --- | --- | --- |
| Packages | `packages` | Bare package array, or object with `installed`/`packages`, plus partial update fields. Bare array elements may be strings or `{name}`. |
| Services | `service` | Array of service objects (`unit`/`name`, `active`/`state`, `enabled`/`unitFileState`), or object with `services`. |
| Mounts | `disks` | Array of disk/mount objects (`target`, `mountPoint`/`mountPoints`, `fstype`, nested `children`), or object with `disks`/`blockdevices`/`mounts`. |
| Sysctls | `kernel` | Object with `sysctls` (object or entry list), object/array with `name`/`key` + `value`, or `tainted`. |

Each section may also arrive wrapped in an envelope keyed by its section name
(`{"packages": ...}`, `{"service": ...}`, `{"disks": ...}`,
`{"kernel": ...}`) or `{"data": ...}`; bare arrays and bare objects are
accepted as well.

### Status and summary semantics

- Item statuses are `compliant`, `drifted`, or `unknown`.
- Missing, empty, malformed, offline, or partial sections produce a per-host
  warning and mark the affected items `unknown`; they never fail the whole
  report.
- Host status is `drifted` if any item drifted, otherwise `unknown` if any item
  is unknown or the host has warnings, otherwise `compliant`.
- Each host entry includes `hostId`, `hostname` (from the cached host record's
  `Name`, then `ShortName`, then `ID`), `group` (from the cached record),
  `profileId`, `status`, items, and warnings. Only when no cached host record
  exists does evaluation fall back to `hostcache.NodeRecord{ID: hostID, Name:
  hostID}`.
- Results are sorted deterministically by hostname, host ID, then profile ID.
- `summary` contains `hosts`, `compliant`, `drifted`, and `unknown` totals.

### Zero host probing invariant

`backend-go/pkg/profiles` must never import `os/exec`, `net`,
`air-traffic-control/backend/pkg/ssh`, or `golang.org/x/crypto/ssh`.
`TestNeverProbesHosts` parses every non-test Go file in the package with
`go/parser` and fails if any forbidden import appears.

## Declarative Ansible step compiler

`Compile(profile Profile, hostID string) (plugin.TaskSpec, error)` normalizes a
private copy of the profile (copying `Mounts` and `Sysctls` before mutation),
validates the host ID, and emits only native Ansible modules. Steps are emitted
in deterministic order (sorted package names, sorted service names, mount order,
sorted sysctl keys).

| Profile rule | Ansible module | Parameters |
| --- | --- | --- |
| Package `name: present` | `ansible.builtin.package` | `name`, `state: present` |
| Package `name: absent` | `ansible.builtin.package` | `name`, `state: absent` |
| Service `name: active` | `ansible.builtin.service` | `name`, `state: started`, optional `enabled` |
| Service `name: inactive` | `ansible.builtin.service` | `name`, `state: stopped`, optional `enabled` |
| Mount `target` | `ansible.posix.mount` | `path`, `state: mounted`, `fstype` only when set |
| Sysctl `key: value` | `ansible.posix.sysctl` | `name`, `value`, `state: present`, `sysctl_set: true` |

The compiler never emits `ansible.builtin.shell`, `ansible.builtin.command`,
`raw`, `script`, or `sh -c`. Invalid profile contents or host IDs return an
`ErrValidation` error without echoing the input.

## HTTP API

`NewAPI(store *Store, cache CacheReader)` returns an `API` whose
`Register(mux *http.ServeMux)` mounts the routes below. Method-specific
`ServeMux` patterns (Go 1.22+) enforce `405 Method Not Allowed` with an `Allow`
header.

| Method and path | Behaviour | Success | Errors |
| --- | --- | --- | --- |
| `GET /api/profiles` | List profiles | `200` `{"profiles": [...], "count": N}` | `503` nil store |
| `POST /api/profiles` | Create profile | `201` profile | `400` invalid JSON/validation, `409` duplicate name, `413` body > 16 KiB, `503` nil store |
| `GET /api/profiles/{id}` | Get profile | `200` profile | `404` missing, `503` nil store |
| `PUT /api/profiles/{id}` | Update profile | `200` profile | `400`, `404`, `409`, `413`, `503` |
| `DELETE /api/profiles/{id}` | Delete profile and assignments | `200` `{"success":true}` | `404`, `503` |
| `POST /api/profiles/{id}/hosts/{hostId}` | Assign host | `201` assignment | `400` invalid host ID, `404` missing profile, `409` duplicate assignment, `503` |
| `DELETE /api/profiles/{id}/hosts/{hostId}` | Unassign host | `200` `{"success":true}` | `404` no assignment, `503` |
| `GET /api/profiles/compliance` | Evaluate all assignments | `200` compliance report | `503` nil store/cache |
| `POST /api/profiles/{id}/compile/{hostId}` | Compile profile for host | `200` `{"profileId":..., "hostId":..., "task": TaskSpec}` | `400` invalid host/profile rule, `404` missing profile, `503` |

Request decoding is strict:

- request bodies are capped at `16 KiB` via `http.MaxBytesReader` (`413` when exceeded);
- unknown JSON fields are rejected with `json.Decoder.DisallowUnknownFields()` (`400`);
- trailing JSON tokens after the first value are rejected (`400`);
- empty or malformed bodies return `400`;
- internal errors render as `500` with a generic message, never raw SQL/input.

## Testing

Run the package checks from `backend-go`:

```bash
gofmt -l pkg/profiles
go vet ./...
go build ./...
go test -race -count=1 -cover ./pkg/profiles/...
go test -race ./...
```

The offline suite covers store lifecycle and validation, identifier allowlists
(leading `-`/`@`/`.`/path-like rejection), assignments, corrupted and closed
store paths, compliance `compliant`/`drifted`/`unknown` outcomes, cached
hostname/group resolution plus missing-cache fallback, envelope/bare/malformed
sections, compiler module and parameter assertions, caller-profile immutability
and concurrent `Compile` under the race detector, the AST import guard, the HTTP
status matrix, and concurrent store/API access.

## Daemon wiring

`backend-go/main.go` mounts the profiles API inside the existing `store != nil`
block of `newServerMux`, using the shared resolved database path:

- `profiles.OpenStore(resolvedDB, nil)` opens the profile tables on the same
  SQLite file as the host cache (WAL). On failure it logs
  `host profiles API disabled: <error>` and the rest of the daemon keeps
  running.
- `profiles.NewAPI(profileStore, store).Register(mux)` mounts `/api/profiles*`
  with the daemon's `*hostcache.Store` as the `CacheReader`, so
  `GET /api/profiles/compliance` reads cached host sections.
- The store is held on `daemonServices.profiles` and closed during graceful
  shutdown by `closeStore` (`host profiles store` cleanup step).
- Auth/RBAC and audit middleware are unchanged; the routes inherit the global
  middleware like every other `/api` route.

## UI (Datacenter settings)

**Host Profiles** is a Datacenter settings page (`id`/`slug`: `host-profiles`,
category `automation`, route
`#/datacenter/settings/automation/host-profiles`) rendered by
`HostProfilesPage` (`src/components/HostProfilesPage.tsx`) and backed by
`src/utils/hostProfiles.ts`. It talks directly to the mounted `/api/profiles*`
endpoints and covers:

- **Profile list and CRUD:** shows each profile's name, ID, description, and
  resource counts (packages, services, mounts, sysctls). Create and edit forms
  use line-oriented textareas (blank lines and `#` comments are ignored):
  - **Packages:** `name: present|absent` (also accepts `name=present|absent`).
  - **Services:** `name: active|inactive [enabled=true|false]`.
  - **Mounts:** `/path [fstype]` (absolute path without `..`, cleaned with
    `path.Clean`, optional lowercased `fstype`).
  - **Sysctls:** `key=value` (trimmed non-empty key/value, no control chars).
  Client validation mirrors backend allowlists and length bounds (name 1–128
  chars, description max 1024 chars, sysctl values max 128 chars, mount targets
  max 4096 chars) and reports field-only errors without echoing rejected input.
  Delete uses an inline confirmation step; confirmation and form controls are
  disabled while a request is in flight, and deleting the profile open in the
  edit form closes that form.
- **Host assignments:** for the selected profile, enter a `hostId` and click
  **Assign host** (`POST /api/profiles/{id}/hosts/{hostId}`). Current
  assignments are derived from `GET /api/profiles/compliance` (the API has no
  separate list-assignments route) and rendered with status badges and an
  **Unassign** action (`DELETE /api/profiles/{id}/hosts/{hostId}`). Both
  mutations refresh the profile list and compliance report.
- **Compliance dashboard:** calls `GET /api/profiles/compliance` with summary
  cards (`hosts`, `compliant`, `drifted`, `unknown`) and per-host cards showing
  hostname, host ID, group, profile ID, overall status, item counts, an inline
  items table (`kind`, `name`, `desired`, `actual`, `status`, `detail`), and
  any evaluation warnings. API/503 errors surface inline with retry.
- **Compiled task preview:** enter a `hostId` and click **Preview compiled
  task** to call `POST /api/profiles/{id}/compile/{hostId}` and render the
  returned task name and steps (`module` and formatted `params` JSON in an
  escaped `<pre>` block).

**Preview-only invariant:** the UI never calls any execute or queue endpoint.
Compiled tasks are rendered strictly as read-only previews and are never
executed or staged from this page; applying host-profile changes still goes
through the Ansible mutation queue.

## Follow-ups

- **Queue integration:** staging compiled `TaskSpec` steps into the existing
  Ansible mutation queue can consume `Compile` directly in a later increment.

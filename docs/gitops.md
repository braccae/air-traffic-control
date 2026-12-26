# GitOps Desired-State Mode (Item 309, Increments 1, 3 & 4)

The `backend-go/pkg/gitops` package implements the desired-state core for Air Traffic Control:
strict YAML manifest parsing, a SQLite revision/run store, a read-only drift reconciler
with dry-run-by-default planning, a staging-only `ansqueue` adapter, and an HTTP API. It never
probes hosts and never executes Ansible; when `apply: true` is requested, generated declarative
steps are only **staged** into the shared mutation queue as `StatusStaged` tasks.

In `backend-go/main.go`, when the host cache store is available, the daemon opens
`gitops.OpenStore(resolvedDB, gitops.StoreOptions{})`, mounts `gitops.NewAPI` with
`gitops.NewAnsQueueStager(qStore)` under the global auth/audit middleware, and closes the
store in `daemonServices.closeStore`.

The Datacenter settings UI is registered at `#/datacenter/settings/automation/gitops`
(`src/components/GitOpsPage.tsx` and `src/utils/gitops.ts`). Operators can inspect current
status and the latest run, validate and save `atc.homelab/v1` manifest revisions (with a
256 KiB UTF-8 byte counter and non-echoing client validation), browse immutable revision
history and load any revision back into the editor without auto-saving, preview a read-only
plan, run dry-run reconciliation (default), or explicitly trigger staging-only apply
(`apply: true`) behind an inline confirmation dialog stating that it only stages
`StatusStaged` tasks and never executes Ansible.

## Manifest schema (`atc.homelab/v1`)

Manifests are strictly decoded with `gopkg.in/yaml.v3` (`KnownFields(true)`), capped at
**256 KiB** and **200 hosts** (and 200 groups). Both the top-level and every nested mapping
reject unknown fields. Validation errors are fixed, generic messages and never echo input
values or secrets. The revision digest is the lowercase hex SHA-256 of the raw manifest bytes.

Required envelope:

```yaml
apiVersion: atc.homelab/v1
kind: HomelabState
metadata:
  name: homelab
```

Optional scopes: `defaults`, `groups.<name>` and `hosts.<name>`. Rules are merged in the order
**`defaults < group < host`**:

- Packages are keyed by package name (`present` or `absent`). A list of names or
  `{name, state}` entries is also accepted.
- Services are keyed by unit name with `state: active|inactive` and optional `enabled: true|false`. Staged `ansible.builtin.service` actions translate `active` to `started` and `inactive` to `stopped`; enabled-only rules omit `state`.
- Mounts are a list of `{target: /absolute/path, fstype?: ext4}` entries (targets are cleaned
  and must not contain traversal; duplicate targets are rejected).
- Sysctls are a `key: value` map.
- `cronSchedules` is a list of `{name, schedule, command}` entries; all three fields are
  required, non-empty and free of control characters. Duplicate names are rejected.

Example covering every category:

```yaml
apiVersion: atc.homelab/v1
kind: HomelabState
metadata:
  name: homelab
defaults:
  packages:
    git: present
    telnet: absent
  services:
    sshd:
      state: active
      enabled: true
  mounts:
    - target: /var/log
      fstype: xfs
  sysctls:
    vm.swappiness: "10"
  cronSchedules:
    - name: nightly-backup
      schedule: "0 3 * * *"
      command: /usr/local/bin/backup.sh
groups:
  web:
    packages:
      nginx: present
    services:
      sshd:
        enabled: false
hosts:
  web-1:
    packages:
      vim: present
    sysctls:
      net.ipv4.ip_forward: "1"
```

Hosts are matched to `hosts` / `groups` by name, ID or short name and group name, with an
exact match preferred over case-insensitive matching.

## Drift reconciliation and staging-only apply

`gitops.CacheReader` is satisfied by `*hostcache.Store` and uses only cached data:

```go
type CacheReader interface {
    GetAllHosts() ([]hostcache.NodeRecord, error)
    GetHostSection(hostID, section string) (hostcache.SectionEntry, bool, error)
}
```

Declared state is compared against the cached `packages`, `service`, `disks` and `kernel`
sections, reusing `pkg/drift`'s tolerant decoding of bare arrays/objects and `{data: ...}` /
`{<section>: ...}` envelopes. Missing, malformed or inconsistent data becomes `unknown`, never
a fabricated match. Cron schedules have no host cache section yet, so each declared schedule is
reported as `actual: unknown`, `status: declared` with detail `no cron cache available`.

`BuildPlan` produces a deterministic `Plan` (`json` field names in parentheses):

- `generatedAt`, `revisionID`, `sha256`, `apply` (default `false`), `readOnly` (`true` for dry run)
- `summary` (`hosts`, `inSync`, `drifted`, `unknown`, `matchedItems`, `driftedItems`,
  `unknownItems`, `actions`)
- `hosts[]` with `hostId`, `hostname`, `group`, `status`, counts, sorted `items[]` and generated
  `actions[]`
- `warnings[]` (flattened per-host cache warnings)

Drifted items generate native declarative `plugin.TaskStep` actions only:

| Drift kind | Ansible module | Parameters |
| --- | --- | --- |
| package | `ansible.builtin.package` | `name`, `state: present\|absent` |
| service | `ansible.builtin.service` | `name`, `state: started|stopped` (mapped from `active|inactive`), optional `enabled` |
| mount | `ansible.posix.mount` | `path`, `state: mounted`, optional `fstype` |
| sysctl | `ansible.posix.sysctl` | `name`, `value`, `state: present`, `reload: true` |

No `shell` / `command` module and no `sh -c` is ever generated. Unknown items never produce an
action. The package imports no `os/exec`, `net`, or `pkg/ssh` (enforced by an AST import test).

`Reconciler.Reconcile(ctx, manifest, revisionID, apply)`:
- `apply == false` (default): computes the plan and returns `mode: "dry_run"`; the stager is not
  called.
- `apply == true`: requires a non-nil `QueueStager` (otherwise `ErrStagerUnavailable` / HTTP 503),
  calls `Stage(ctx, StageRequest{HostID, Hostname, RevisionID, Steps})` once per host that has
  generated actions, records the returned task ID on the host plan, and returns `mode: "staged"`.
  The stager contract is staging-only; gitops never executes the tasks.
  `gitops.NewAnsQueueStager(qStore)` adapts `*ansqueue.Store` by converting native
  `plugin.TaskStep` actions into `ansqueue.Step` entries and calling only `Enqueue` with a
  `StatusStaged` task (`Category: "gitops"`, `Become: true`, target host metadata, and
  revision-prefixed title). It rejects empty host/hostname/steps, control characters, and
  `shell`/`command`/`raw` modules without echoing input.

```go
type QueueStager interface {
    Stage(ctx context.Context, req StageRequest) (taskID string, err error)
}
```

## Persistence (`store.go`)

`OpenStore(path, StoreOptions{Now})` creates a SQLite database in WAL mode with `synchronous=NORMAL`,
`busy_timeout=5000`, directory mode `0700` and database file mode `0600`. `Close()` closes it and
an injected `Now func() time.Time` makes timestamps deterministic in tests.

- `gitops_revisions`: `id`, `sha256`, `raw_yaml`, `actor`, `created_at`
- `gitops_runs`: `id`, `revision_id`, `mode` (`dry_run|staged`), `drifted_hosts`, `staged_tasks`,
  `summary_json`, `created_at`

Go types: `Revision`, `Run`; methods `AddRevision`, `LatestRevision`,
`ListRevisions(ctx, limit)` (newest first; `limit <= 0` returns all), `AddRun`, `LatestRun`.
Missing rows return `ErrNotFound`; invalid input returns `ErrValidation`.

## HTTP API (`api.go`)

`NewAPI(APIOptions{Store, Cache, Stager, Now}).Register(mux)` mounts:

| Method & route | Behavior |
| --- | --- |
| `GET /api/gitops/manifest` | Latest stored revision plus parsed manifest and raw `yaml`; `404` if none. |
| `PUT /api/gitops/manifest` | Validates and stores a revision. Accepts raw YAML (`application/x-yaml`, `text/yaml`, `text/plain`, or no content type) or JSON `{"yaml": "...", "actor": "..."}` (or `manifest`). Actor also comes from `X-ATC-Actor` or `?actor=`, defaulting to `api`. Returns `revision` and `manifest`. |
| `GET /api/gitops/revisions` | Returns `revisions` newest first and `count`. |
| `POST /api/gitops/plan` | Builds a read-only dry-run plan from the latest stored revision; `404` if no manifest. |
| `POST /api/gitops/reconcile` | Runs reconciliation for the latest revision. Empty body or `{"apply": false}` is dry-run; `{"apply": true}` stages generated tasks. Records a `Run` and returns the plan, mode, counts and run. |
| `GET /api/gitops/status` | Returns `configured`, latest `revision` and parsed `manifest`, `latestRun`, and `revisionCount`. |

All bodies are bounded by `http.MaxBytesReader` at 256 KiB. Common status codes:
`200` success, `400` invalid manifest/JSON/actor/content type, `404` no manifest configured,
`405` wrong method (with `Allow` header), `413` body too large, `500` store/cache/internal error,
`503` fail-closed when the store, cache, or (for `apply: true`) stager is unavailable.
Error responses are `{"success": false, "error": "<fixed message>"}` and never echo rejected input.
All handlers set `Cache-Control: no-store`.

## Verification

Offline tests live in `backend-go/pkg/gitops/gitops_test.go`,
`backend-go/pkg/gitops/ansqueue_stager_test.go`, and `TestServerMux_GitOpsRoutesAreMounted` in
`backend-go/main_test.go`. They cover schema validation and caps, merge precedence, drift
planning across all categories, dry-run vs staged apply through the concrete `ansqueue` stager
(verifying `StatusStaged` and zero executions), the SQLite store, daemon mux wiring, the HTTP
status matrix, concurrency under `-race`, and the AST import guard.

```bash
cd backend-go
gofmt -l main.go main_test.go pkg/gitops
go vet ./...
go build ./...
go test -race -count=1 -cover ./pkg/gitops/...
go test -race -count=1 ./...
```

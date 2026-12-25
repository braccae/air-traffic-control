# Playbook Library Core

`backend-go/pkg/playbooklib` is the core of Item 303 ("Playbook library"): a
curated catalog of built-in Ansible jobs, strict parameter validation, a
deterministic playbook YAML renderer with a dry-run (`checkMode`) mode, a
staging-only queue seam, and the HTTP API.

**Wiring status:** the library is mounted in `backend-go/main.go` as
`playbooklib.NewAPI(playbooklib.NewAnsQueueStager(qStore)).Register(mux)` inside
the shared host-cache block, alongside the existing `ansqueue` API. The
concrete stager stages tasks into `pkg/ansqueue` only (`StatusStaged`); it
never executes tasks or invokes the runner. The Datacenter settings UI is
already merged (see *UI (Datacenter settings)*).

## Built-in catalog

`Jobs()` returns the catalog in deterministic order (`GetJob(id)` looks up one
job by id). Every job sets `supportsCheckMode: true`.

| ID | Name | Category | Risk | Parameters |
|---|---|---|---|---|
| `security-patching` | Security Patching | security | high | `manager`, `securityOnly` |
| `container-prune` | Container Prune | maintenance | medium | `runtime`, `olderThanHours` |
| `journal-vacuum` | Journal Vacuum | maintenance | medium | `retentionDays`, `maxSizeMB` |
| `ntp-sync` | NTP Sync | network | low | `service`, `checkOnly` |
| `firewall-audit` | Firewall Audit | security | low | `backend` |
| `disk-health-check` | Disk Health Check | storage | low | `device`, `test` |

## Parameter schemas

Each parameter has `name`, `type` (`string`, `int`, `bool` or `enum`),
`required`, `default`, optional `min`/`max`, `enum`, `pattern`, and
`description`.

| Job | Parameter | Type | Default | Constraints |
|---|---|---|---|---|
| `security-patching` | `manager` | enum | `apt` | `apt`, `dnf`, `apk` |
| `security-patching` | `securityOnly` | bool | `false` | `true` only with `manager: dnf` |
| `container-prune` | `runtime` | enum | `podman` | `podman`, `docker` |
| `container-prune` | `olderThanHours` | int | `24` | `1..8760` |
| `journal-vacuum` | `retentionDays` | int | `14` | `1..3650` |
| `journal-vacuum` | `maxSizeMB` | int | `500` | `1..1048576` |
| `ntp-sync` | `service` | enum | `chronyd` | `chronyd`, `systemd-timesyncd` |
| `ntp-sync` | `checkOnly` | bool | `false` | — |
| `firewall-audit` | `backend` | enum | `firewalld` | `firewalld`, `nftables`, `ufw`, `iptables` |
| `disk-health-check` | `device` | string | `/dev/sda` | optional, `/dev/...` allowlist pattern |
| `disk-health-check` | `test` | enum | `short` | `short`, `long` |

### Validation rules

`ValidateParams(job, params)` enforces:

- **Closed key allowlist:** any unknown key is rejected.
- **Exact types:** booleans require JSON booleans, integers require integral
  numbers (fractional floats, `NaN`, `±Inf`, oversized floats and numeric
  strings are rejected), enums/strings require strings.
- **Bounds and enums:** `min`/`max` and declared enum options are enforced.
- **Cross-parameter rules:** `security-patching` accepts `securityOnly: true`
  only when `manager` is `dnf`; `apt` and `apk` reject it with a non-echoing
  validation error because they cannot restrict themselves to security updates.
- **String safety:** empty strings, leading `@`, leading `-`, `..`, newlines,
  and control characters are rejected. The `device` parameter must match the
  `/dev/...` allowlist pattern.
- **Non-echoing errors:** validation errors never repeat the submitted value
  or unknown key.

## Deterministic renderer and dry-run mode

`Render(jobID, RenderRequest{TargetHost, CheckMode, Params})` returns
`RenderResult{ID, TargetHost, CheckMode, YAML}`.

- Target hostnames must be 1..253 bytes and match
  `^[A-Za-z0-9][A-Za-z0-9._-]*$`; globs, groups, whitespace and ranges are
  rejected.
- YAML is produced with `gopkg.in/yaml.v3` at 2-space indentation. The same
  job, target, check mode and parameters always render byte-identical output
  (no timestamp, no randomness, sorted map keys).
- **Dry-run / check mode:** when `CheckMode` is `true`, every rendered task
  carries `check_mode: true`. When `false`, the key is omitted.
- **Native modules and fixed argv only:** generated tasks use native modules
  (`ansible.builtin.apt`, `ansible.builtin.dnf`, `ansible.builtin.systemd`)
  or `ansible.builtin.command` with a fixed argv list. There is zero
  `ansible.builtin.shell` and no raw shell string interpolation anywhere.
- Every play sets `gather_facts: false`, `become: true`, and `hosts:` to the
  validated target.

### What each job renders

| Job | Tasks |
|---|---|
| `security-patching` | `apt` module (`upgrade: dist`), `dnf` module (`security: true` only when `securityOnly` is true), or fixed argv `apk upgrade --no-cache`; `securityOnly: true` is rejected for `apt`/`apk` |
| `container-prune` | fixed argv `<podman\|docker> system prune -f --filter until=<hours>h` |
| `journal-vacuum` | fixed argv `journalctl --vacuum-time=<days>d` and `journalctl --vacuum-size=<MB>M` |
| `ntp-sync` | `ansible.builtin.systemd` restart when not check-only; read-only `timedatectl show --property=NTPSynchronized` when `checkOnly` |
| `firewall-audit` | read-only fixed argv per backend: `firewall-cmd --list-all`, `nft list ruleset`, `ufw status verbose`, or `iptables -S` |
| `disk-health-check` | read-only fixed argv `smartctl -H <device>` and `smartctl -t <short\|long> <device>` |

Read-only steps set `changed_when: false` so Ansible does not report drift as a
change, but they intentionally do **not** set `failed_when: false`: a failing
disk, a missing `smartctl`/firewall binary, or an audit command error must
surface as a task failure.

## Staging-only launch contract

The library never executes a playbook itself. Launch goes through the
`QueueStager` interface:

```go
type QueueStager interface {
    StageTask(ctx context.Context, req StageRequest) (StageReceipt, error)
}
```

`StageRequest` carries the job id/name, validated target host, `checkMode`,
normalized parameters (defaults filled in) and the rendered YAML.
`StageReceipt` reports whether the task was staged, an optional task id, and
echoed job/target metadata. A `nil` stager fails closed with HTTP `503` on the
stage route; list, lookup and render remain available.

### Concrete `ansqueue` stager

`NewAnsQueueStager(store *ansqueue.Store)` implements the staging-only seam in
`backend-go/pkg/playbooklib/ansqueue_stager.go`:

- It validates the catalog job id and target host, parses the rendered YAML
  into `[]ansqueue.Step` (module, parameters, `changed_when`/`failed_when`,
  `check_mode`, and the other task-level metadata), and calls only
  `ansqueue.Store.Enqueue`. It never calls `ExecuteNextTask`, the runner, or
  any execution path.
- The queued task is `ansqueue.StatusStaged` with category `playbook-library`,
  `TargetNodeName`/`TargetHostRoute` set to the validated target host,
  `PrimaryModule` from the first rendered step, `Become: true`, and every
  rendered task reproduced as a step.
- `checkMode` is mapped to the additive `ansqueue.Step.CheckMode` field, which
  the playbook compiler emits as the Ansible task keyword `check_mode: true`
  (never as a module parameter). `false`/nil omits the keyword.
- Invalid job ids, targets, YAML, or step shapes fail closed with a
  non-echoing error; submitted parameters, YAML, and target values never
  appear in error text.

## HTTP API

`playbooklib.NewAPI(stager).Register(mux)` mounts:

| Method | Route | Behavior |
|---|---|---|
| `GET` | `/api/playbook-library` | List jobs (`jobs`, `count`); optional `?category=` filter |
| `GET` | `/api/playbook-library/{id}` | Return one job or `404` |
| `POST` | `/api/playbook-library/{id}/render` | Validate and return `{id, targetHost, checkMode, yaml}` |
| `POST` | `/api/playbook-library/{id}/stage` | Validate, render, call `QueueStager`; `503` if no stager |

Request bodies for `render` and `stage` are JSON:

```json
{
  "targetHost": "node-01",
  "checkMode": true,
  "params": {"manager": "dnf", "securityOnly": true}
}
```

Hardening and status codes:

- Bodies are capped at **16 KiB** with `http.MaxBytesReader` (`413` when
  exceeded).
- Decoding uses `DisallowUnknownFields()` and rejects trailing JSON or junk
  (`400`).
- Validation/catalog failures return `400`/`404` with non-echoing messages.
- Wrong methods return `405` with an `Allow` header.
- A nil stager returns `503` from `POST .../stage`.
- A stager error returns `500` without leaking the underlying error text.

## UI (Datacenter settings)

The **Playbook Library** page lives under *Datacenter Settings → Playbooks*
(`#/datacenter/settings/playbooks/playbook-library`, page id/slug
`playbook-library`) and is rendered by `src/components/PlaybookLibraryPage.tsx`.

- **Catalog:** on mount it calls `GET /api/playbook-library` and groups jobs by
  category with category filter chips, a risk badge (`low` / `medium` / `high`),
  check-mode support, and the job description, loading and retryable error
  states, plus an honest empty state.
- **Parameters:** selecting a job builds its parameter form from `params[]`
  with schema defaults prefilled. Inputs cover `string`, `int`, `bool` and
  `enum`; `src/utils/playbookLibrary.ts` coerces form input to the schema types
  (base-10 integers with `min`/`max`, enum membership, trimmed strings with
  pattern/string safety checks, booleans) and returns field-only validation
  errors without echoing submitted values. Target hostnames are validated
  against `^[A-Za-z0-9][A-Za-z0-9._-]*$` (1..253 characters).
- **Dry-run preview:** the `checkMode` toggle defaults to on; **Preview dry-run
  YAML** calls `POST /api/playbook-library/{id}/render` with
  `{targetHost, checkMode, params}` and shows the returned YAML in an escaped
  `<pre>` block (no `dangerouslySetInnerHTML`).
- **Staging:** **Stage task** calls `POST /api/playbook-library/{id}/stage`
  with the same payload. When `checkMode` is off an inline interruptive
  confirmation step is required before the request is sent. Success shows the
  stage receipt (including `taskId`), while errors are surfaced verbatim,
  including HTTP `404` (backend not wired) and HTTP `503` (stager unavailable).
  Actions are disabled while requests are in flight, stale responses are
  ignored, and the page never calls `/api/queue/execute` directly.

## Follow-ups

- Authentication/RBAC integration for the new routes, matching the rest of the
  daemon HTTP surface.

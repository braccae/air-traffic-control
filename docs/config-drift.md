# Config drift detection

The drift core (`backend-go/pkg/drift`) compares the state already cached for
each host in `data/hosts-cache.sqlite` against an `ansible-deploy` style
desired-state YAML baseline. It is strictly read-only: it never probes a host,
opens an SSH connection, or runs a command, and every result is a fresh
snapshot computed from the host cache.

Item 300 Increment 1 shipped the parser, evaluator and HTTP handler. Increment 2
wires the handler into `backend-go/main.go` inside the existing `store != nil`
block, so `GET /api/drift` and `POST /api/drift/evaluate` are served behind the
global auth/audit middleware. The UI view remains a follow-up.

## YAML baseline schema

```yaml
defaults:
  packages:
    git: present
    telnet: absent
  services:
    sshd:
      state: active        # active | inactive
      enabled: true        # optional boolean
  mounts:
    - target: /var/log
      fstype: xfs         # optional; compared case-insensitively
  sysctls:
    vm.swappiness: "10"
groups:
  web:
    packages:
      nginx: present
hosts:
  web-1:
    packages:
      - name: htop       # list form; "state" defaults to present
      - curl
    services:
      sshd:
        enabled: false
    sysctls:
      net.ipv4.ip_forward: "1"
```

Each rule set (`defaults`, each entry of `groups.<name>`, each entry of
`hosts.<name>`) accepts:

| Category | Shape | Notes |
| --- | --- | --- |
| `packages` | map `name: present\|absent` or list of `name` / `{name, state}` | duplicate names are rejected |
| `services` | map `unit: {state, enabled}` | `state` is `active` or `inactive`; at least one of `state`/`enabled` is required |
| `mounts` | list of `{target, fstype}` | `target` must be an absolute, cleanable path without `..`; no duplicate targets |
| `sysctls` | map `key: value` | keys and values are non-empty and free of control characters |

Parsing uses `gopkg.in/yaml.v3` with `KnownFields(true)`, so unknown fields at
any level are rejected. Errors never echo raw input strings; they only name the
validation class (`invalid drift baseline: unknown field`, `malformed YAML`, and
so on).

### Limits

| Limit | Value |
| --- | --- |
| YAML input | 256 KiB (`MaxYAMLBytes`) |
| Hosts / groups | 200 each (`MaxHosts`) |
| Rules per host | 500 after merging (`MaxRulesPerHost`) |

## Merge order

Rules are merged in increasing precedence:

1. `defaults`
2. `groups.<group>` matching the cached host's `group`
3. `hosts.<name>` matching the host's `name`, then `id`, then `shortName`
   (case-insensitive fallback when an exact key is absent)

Within a rule set, packages, services, mounts and sysctls override by key
(mounts by normalized target). Partial service overrides preserve the other
field: a host `state` override keeps the inherited `enabled` value and vice
versa. The merged rule count is checked against the 500-rule cap again, since
a group plus a host can combine to exceed the per-entry limit.

## Cached section sources

The evaluator reads `host_section_cache` through `CacheReader` (satisfied by
`*hostcache.Store`). Sections are decoded tolerantly: bare arrays/objects, a
`{"<section>": ...}` wrapper, or a `{"data": ...}` envelope are accepted.

| Rule category | Section | Accepted payload |
| --- | --- | --- |
| `packages` | `packages` | `installed`/`packages` lists of strings or `{name}`, plus partial `updates`/`layeredPackages`/`requested-packages` from `nodeapi`/package plugins; entries are complete-inventory or partial as appropriate |
| `services` | `service` | `system/service` payload `{"services":[{unit,name,active,state,enabled,unitFileState,scope}]}`; `system` scope wins over user scope for duplicate unit names |
| `mounts` | `disks` | `readonlyapi`/`disk/smart` payload `{"disks":[...]}` (or `blockdevices`/`mounts`), including nested `children`, `mountpoint`, `mountpoints`; `fstype` comes from the matching entry |
| `sysctls` | `kernel` | `system/kernel` payload, plus `sysctls` as a map or list of `{name,key,value}`; the kernel `tainted` integer is exposed as `kernel.tainted` |

Missing, empty or malformed sections never fail the whole report: the affected
category produces a per-host warning and every affected item gets
`status: "unknown"`. A package section that only carries `updates` is treated
as a partial inventory: packages listed there are confirmed present, while
unlisted packages remain `unknown` instead of being guessed absent.

## Report shape

`Report` contains `generatedAt`, `readOnly: true`, `summary`, `hosts` and
flattened `warnings`. Each `HostDrift` includes `hostId`, `hostname`, `group`,
`status` (`in_sync`, `drifted`, `unknown`), `driftedCount`, `matchedCount`,
`unknownCount`, `items` and `warnings`. Each item has `kind`, `name`, `desired`,
`actual`, `status` (`matched`, `drifted`, `unknown`) and an optional `detail`.
`Summary` carries host counts (`hosts`, `inSync`, `drifted`, `unknown`) and item
counts (`matchedItems`, `driftedItems`, `unknownItems`).

Ordering is deterministic: hosts sort by `hostname` then `hostId`; items sort
by `kind` then `name`; warnings are deduplicated and sorted. A host with no
resolved rules is skipped.

## HTTP endpoints

`NewAPI(Options).Register(mux)` mounts the two routes below, and `main.go` calls
`drift.NewAPI(drift.Options{Store: store}).Register(mux)` next to the other
read-only API mounts when a host cache store is available (it is never mounted
when the store is nil, so those requests fall through to the JSON 404
catch-all).

A configured baseline is absent in `main.go` today, so `GET /api/drift` returns
an empty report until one is supplied. To configure one later without changing
the handlers, pass `Options.BaselineYAML` (inline bytes) or
`Options.LoadBaseline` (a `func(context.Context) ([]byte, error)`, for example
reading a baseline file or environment variable on each request); loading
errors surface as `500`.

- `GET /api/drift`
  - Evaluates the configured baseline (`Options.BaselineYAML`, or
    `Options.LoadBaseline(ctx)` when provided).
  - When no baseline is configured yet, returns `200` with an empty report.
  - Invalid configured baseline returns `500`; a baseline loader error returns
    `500`; a nil store returns `503`.
  - Other methods return `405`.

- `POST /api/drift/evaluate`
  - Evaluates a baseline supplied in the request (the request is read-only
    against the host cache; nothing is mutated).
  - Accepts raw YAML with `application/x-yaml`, `text/yaml`, `text/plain` (or
    no `Content-Type`), or JSON `{"yaml":"..."}` with `application/json`
    (`DisallowUnknownFields`).
  - The request body is capped at 256 KiB via `http.MaxBytesReader`; oversized
    payloads return `413`.
  - Invalid content type, malformed/unknown-field JSON, empty YAML, invalid
    YAML/rule validation errors, and merged-rule overflows return `400`.
    Store/evaluation failures return `500`; a nil store returns `503`; other
    methods return `405`.

Every store read is bounded by a 5 second request context
(`requestTimeout`), checked before and after each call.

## Zero-probing invariant

`backend-go/pkg/drift` imports no `os/exec`, `net`, or SSH package. The test
`TestDriftNeverProbesHosts` parses every non-test file in the package with
`go/parser` and fails if any forbidden import appears, so drift detection can
never execute commands or connect to hosts.

## Follow-ups

- Supply a configured baseline file/loader to `drift.Options` when one is
  desired.
- Add a frontend drift view consuming `GET /api/drift` and
  `POST /api/drift/evaluate` (the UI remains a follow-up).
- Extend cached section readers if additional desired-state categories are
  added.
